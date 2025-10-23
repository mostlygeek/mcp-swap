package plug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mostlygeek/mcp-swap/internal/config"
	"golang.org/x/sync/errgroup"
)

// JSON-RPC 2.0 message structures for gateway functionality

// jsonRPCRequest represents a JSON-RPC 2.0 request
type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// jsonRPCResponse represents a JSON-RPC 2.0 response
type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

// jsonRPCError represents a JSON-RPC 2.0 error object
type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// RouteInfo stores routing information for gateway requests.
// The key in routing maps is always the prefixed name (e.g., "ddg:search").
// OriginalName is the name the plug registered (without prefix).
type RouteInfo struct {
	PlugID       string
	OriginalName string // Name the plug registered (without prefix)
}

// Manager manages multiple Plug instances for a single user.
// It implements http.Handler to route requests to the appropriate Plug,
// automatically starting plugs on demand.
// It also handles unified gateway requests at /mcp endpoint.
type Manager struct {
	config *config.Config
	plugs  map[string]*Plug // plugId -> Plug instance (never removed, minimal resources)
	mu     sync.RWMutex
	user   *User // Tailscale user information

	// Gateway functionality - routing maps
	// Map prefixed name/uri -> RouteInfo
	// The key is the name presented to users (always prefixed: "plugID:name")
	// The value contains the plugID and original name to send to plug
	toolRoutes     map[string]RouteInfo // "plugID:name" -> route info
	resourceRoutes map[string]RouteInfo // "plugID:uri" -> route info
	promptRoutes   map[string]RouteInfo // "plugID:name" -> route info

	// Cache for aggregated lists
	toolsCache     []json.RawMessage
	resourcesCache []json.RawMessage
	promptsCache   []json.RawMessage
	cacheMu        sync.RWMutex

	// Initialization tracking
	initOnce sync.Once // Guarantees single initialization
	initErr  error     // Stores initialization error if any
}

// NewManager creates a new Manager for the given user.
func NewManager(cfg *config.Config, user *User) *Manager {
	return &Manager{
		config:         cfg,
		plugs:          make(map[string]*Plug),
		user:           user,
		toolRoutes:     make(map[string]RouteInfo),
		resourceRoutes: make(map[string]RouteInfo),
		promptRoutes:   make(map[string]RouteInfo),
	}
}

// ServeHTTP implements http.Handler.
// Handles BOTH individual plug requests (/m/{plugId}) and gateway requests (/mcp).
// Determines mode by parsing r.URL.Path.
// NOTE: Accept header validation is performed in Server.handleProxy
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// Gateway mode: /mcp
	if path == "/mcp" {
		m.handleGatewayRequest(w, r)
		return
	}

	// Individual plug mode: /m/{plugId}
	if strings.HasPrefix(path, "/m/") {
		plugID := strings.TrimPrefix(path, "/m/")
		plugID = strings.TrimSuffix(plugID, "/")

		if plugID == "" {
			http.Error(w, "plug ID required", http.StatusBadRequest)
			return
		}

		slog.Debug("Manager received request", "user", m.user.ID, "plug", plugID, "method", r.Method)

		// Get or start plug
		plug, err := m.getOrStart(r.Context(), plugID)
		if err != nil {
			slog.Error("Failed to get or start plug", "user", m.user.ID, "plug", plugID, "error", err)
			http.Error(w, fmt.Sprintf("failed to start plug: %v", err), http.StatusServiceUnavailable)
			return
		}

		// Delegate to plug
		plug.ServeHTTP(w, r)
		return
	}

	// Unknown path
	http.Error(w, "Invalid path", http.StatusNotFound)
}

// createPlugWithUserEnv creates a new Plug instance with TAILSCALE_* environment variables injected.
// This should be used whenever creating a new Plug to ensure user info is available.
func (m *Manager) createPlugWithUserEnv(plugConfig *config.PlugConfig) (*Plug, error) {
	// Create a copy of the config and inject the user info into the environment variables
	cfgCopy := plugConfig.Clone()

	cfgCopy.Env = append(cfgCopy.Env,
		fmt.Sprintf("TAILSCALE_LOGIN_NAME=%s", m.user.LoginName),
		fmt.Sprintf("TAILSCALE_USER_NAME=%s", m.user.Name),
		fmt.Sprintf("TAILSCALE_USER_PROFILE_PIC=%s", m.user.ProfilePic),
	)

	return New(cfgCopy)
}

// getOrStart gets an existing ready plug or starts a new one.
// Thread-safe with mutex.
func (m *Manager) getOrStart(ctx context.Context, plugID string) (*Plug, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if plug exists in map
	plug, exists := m.plugs[plugID]
	if exists {
		// Plug exists, check if it's ready
		if plug.IsReady() {
			slog.Debug("Using existing ready plug", "user", m.user.ID, "plug", plugID)
			return plug, nil
		}

		// If plug is stopped, restart it
		if plug.State() == PlugStateStopped {
			slog.Info("Restarting stopped plug", "user", m.user.ID, "plug", plugID)
			if err := plug.Connect(context.Background()); err != nil {
				slog.Error("Failed to restart plug", "user", m.user.ID, "plug", plugID, "error", err)
				return nil, fmt.Errorf("failed to restart plug %q: %w", plugID, err)
			}
			slog.Info("Plug restarted successfully", "user", m.user.ID, "plug", plugID)
			return plug, nil
		}

		// Plug exists but not ready (Starting/Stopping)
		slog.Warn("Plug exists but not ready", "user", m.user.ID, "plug", plugID, "state", plug.State())
		return nil, fmt.Errorf("plug %q is not ready (state: %s)", plugID, plug.State())
	}

	// Plug doesn't exist, create and start it
	slog.Info("Starting new plug", "user", m.user.ID, "plug", plugID)

	// Look up PlugConfig by plugId
	plugConfig, ok := m.config.Plugs[plugID]
	if !ok {
		slog.Error("Plug not found in configuration", "user", m.user.ID, "plug", plugID)
		return nil, fmt.Errorf("plug %q not found in configuration", plugID)
	}

	// Create new Plug with user environment variables
	plug, err := m.createPlugWithUserEnv(plugConfig)
	if err != nil {
		slog.Error("Failed to create plug", "user", m.user.ID, "plug", plugID, "error", err)
		return nil, fmt.Errorf("failed to create plug %q: %w", plugID, err)
	}

	// Store in map (never removed, minimal resources)
	m.plugs[plugID] = plug

	// Connect the plug with a background context (not tied to the HTTP request)
	// The plug process should live longer than the individual HTTP request
	if err := plug.Connect(context.Background()); err != nil {
		slog.Error("Failed to connect plug", "user", m.user.ID, "plug", plugID, "error", err)
		return nil, fmt.Errorf("failed to connect plug %q: %w", plugID, err)
	}

	slog.Info("Plug started successfully", "user", m.user.ID, "plug", plugID)
	return plug, nil
}

// Stop stops the specified plug.
// The plug remains in the map but transitions to stopped state.
// Gateway cache is invalidated after stopping.
func (m *Manager) Stop(plugID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	slog.Info("Stopping plug", "user", m.user.ID, "plug", plugID)

	plug, exists := m.plugs[plugID]
	if !exists {
		slog.Error("Plug not found for stop", "user", m.user.ID, "plug", plugID)
		return fmt.Errorf("plug %q not found", plugID)
	}

	plug.Close()
	slog.Info("Plug stopped", "user", m.user.ID, "plug", plugID)

	// Invalidate gateway cache after successful stop
	m.invalidateGatewayCache()

	return nil
}

// StopAll stops all plugs managed by this Manager.
// Plugs remain in the map but transition to stopped state.
// Uses errgroup to stop plugs in parallel and collect errors.
func (m *Manager) StopAll() error {
	m.mu.RLock()
	// Collect all plugs to stop
	plugsToStop := make([]*Plug, 0, len(m.plugs))
	for _, plug := range m.plugs {
		plugsToStop = append(plugsToStop, plug)
	}
	m.mu.RUnlock()

	// Stop all plugs in parallel
	g := new(errgroup.Group)
	for _, plug := range plugsToStop {
		plug := plug // capture loop variable
		g.Go(func() error {
			plug.Close()
			return nil
		})
	}

	return g.Wait()
}

// List returns a slice of all Plug instances from the configuration.
// For each plugId in config:
//   - If plug exists in map, include it
//   - If plug doesn't exist yet, create Plug instance (in Stopped state) and add to map
//
// This ensures all configured plugs have instances available for display.
// Thread-safe with mutex for creating new plugs.
func (m *Manager) List() []*Plug {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Create list in config order
	result := make([]*Plug, 0, len(m.config.Plugs))

	for plugID, plugConfig := range m.config.Plugs {
		plug, exists := m.plugs[plugID]
		if !exists {
			// Create Plug instance in Stopped state with user environment variables
			var err error
			plug, err = m.createPlugWithUserEnv(plugConfig)
			if err != nil {
				// Log error but continue - this shouldn't happen
				// since config was already validated
				slog.Error("Failed to create plug in List", "user", m.user.ID, "plug", plugID, "error", err)
				continue
			}
			m.plugs[plugID] = plug
		}
		result = append(result, plug)
	}

	return result
}

// GetPlug returns the Plug instance for the given plugID if it exists.
// Returns an error if the plug doesn't exist in the configuration or hasn't been created yet.
func (m *Manager) GetPlug(plugID string) (*Plug, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	plug, exists := m.plugs[plugID]
	if !exists {
		// Check if plug exists in config
		if _, ok := m.config.Plugs[plugID]; !ok {
			return nil, fmt.Errorf("plug %q not found in configuration", plugID)
		}
		return nil, errors.New("plug not started yet")
	}

	return plug, nil
}

// writeJSONRPCError writes a JSON-RPC 2.0 error response
func writeJSONRPCError(w http.ResponseWriter, id any, code int, message string, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK) // JSON-RPC errors use 200 OK with error in body

	resp := jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &jsonRPCError{
			Code:    code,
			Message: message,
			Data:    data,
		},
	}

	json.NewEncoder(w).Encode(resp)
}

// writeJSONRPCResponse writes a JSON-RPC 2.0 success response
func writeJSONRPCResponse(w http.ResponseWriter, id any, result any) error {
	w.Header().Set("Content-Type", "application/json")

	// Marshal result to RawMessage
	resultBytes, err := json.Marshal(result)
	if err != nil {
		return err
	}

	resp := jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  resultBytes,
	}

	return json.NewEncoder(w).Encode(resp)
}

// invalidateGatewayCache clears all cached gateway data.
// Called when plugs are stopped or fail.
func (m *Manager) invalidateGatewayCache() {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()

	// Clear all caches and routing maps
	m.toolsCache = nil
	m.resourcesCache = nil
	m.promptsCache = nil
	m.toolRoutes = make(map[string]RouteInfo)
	m.resourceRoutes = make(map[string]RouteInfo)
	m.promptRoutes = make(map[string]RouteInfo)

	// Reset sync.Once to allow re-initialization
	m.initOnce = sync.Once{}
	m.initErr = nil
}

// initializeGatewayCache discovers capabilities from all configured plugs.
// Starts all plugs in parallel and queries them for tools/resources/prompts.
// Called automatically on first /mcp request.
// FAIL-FAST: If ANY plug fails, entire initialization fails.
func (m *Manager) initializeGatewayCache(ctx context.Context) error {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()

	slog.Info("Initializing gateway cache", "user", m.user.ID, "plugCount", len(m.config.Plugs))

	type plugCapabilities struct {
		plugID    string
		tools     []json.RawMessage
		resources []json.RawMessage
		prompts   []json.RawMessage
		err       error
	}

	resultChan := make(chan plugCapabilities, len(m.config.Plugs))

	// Query all plugs in parallel
	for plugID := range m.config.Plugs {
		go func(id string) {
			result := plugCapabilities{plugID: id}

			// Get or start the plug
			plug, err := m.getOrStart(ctx, id)
			if err != nil {
				result.err = fmt.Errorf("failed to start: %w", err)
				resultChan <- result
				return
			}

			// Initialize plug for gateway caching
			// This performs the MCP handshake so we can query capabilities
			if err := plug.InitializeForGateway(ctx); err != nil {
				result.err = fmt.Errorf("failed to initialize: %w", err)
				resultChan <- result
				return
			}

			// Query capabilities with context timeout
			result.tools, result.err = m.queryPlugTools(ctx, plug)
			if result.err != nil {
				resultChan <- result
				return
			}

			result.resources, result.err = m.queryPlugResources(ctx, plug)
			if result.err != nil {
				resultChan <- result
				return
			}

			result.prompts, result.err = m.queryPlugPrompts(ctx, plug)
			resultChan <- result
		}(plugID)
	}

	// Collect results and build aggregated cache
	// FAIL-FAST: If ANY plug fails, entire initialization fails
	var failedPlugs []string
	allTools := make([]json.RawMessage, 0)
	allResources := make([]json.RawMessage, 0)
	allPrompts := make([]json.RawMessage, 0)

	for i := 0; i < len(m.config.Plugs); i++ {
		result := <-resultChan
		if result.err != nil {
			failedPlugs = append(failedPlugs, fmt.Sprintf("%s: %v", result.plugID, result.err))
			continue
		}

		// Apply name prefixing and build routing maps for successful plugs
		for _, toolRaw := range result.tools {
			prefixedTool, routeInfo, err := m.prefixTool(result.plugID, toolRaw)
			if err != nil {
				failedPlugs = append(failedPlugs, fmt.Sprintf("%s: failed to prefix tool: %v", result.plugID, err))
				continue
			}
			allTools = append(allTools, prefixedTool)
			prefixedName := fmt.Sprintf("%s:%s", result.plugID, routeInfo.OriginalName)
			m.toolRoutes[prefixedName] = routeInfo
		}

		for _, resourceRaw := range result.resources {
			prefixedResource, routeInfo, err := m.prefixResource(result.plugID, resourceRaw)
			if err != nil {
				failedPlugs = append(failedPlugs, fmt.Sprintf("%s: failed to prefix resource: %v", result.plugID, err))
				continue
			}
			allResources = append(allResources, prefixedResource)
			prefixedURI := fmt.Sprintf("%s:%s", result.plugID, routeInfo.OriginalName)
			m.resourceRoutes[prefixedURI] = routeInfo
		}

		for _, promptRaw := range result.prompts {
			prefixedPrompt, routeInfo, err := m.prefixPrompt(result.plugID, promptRaw)
			if err != nil {
				failedPlugs = append(failedPlugs, fmt.Sprintf("%s: failed to prefix prompt: %v", result.plugID, err))
				continue
			}
			allPrompts = append(allPrompts, prefixedPrompt)
			prefixedName := fmt.Sprintf("%s:%s", result.plugID, routeInfo.OriginalName)
			m.promptRoutes[prefixedName] = routeInfo
		}
	}

	if len(failedPlugs) > 0 {
		// Join all failed plug messages
		var allErrors string
		for i, msg := range failedPlugs {
			if i > 0 {
				allErrors += "; "
			}
			allErrors += msg
		}
		return fmt.Errorf("gateway initialization failed - one or more plugs failed to start: %s", allErrors)
	}

	// Store caches
	m.toolsCache = allTools
	m.resourcesCache = allResources
	m.promptsCache = allPrompts

	slog.Info("Gateway cache initialized successfully",
		"user", m.user.ID,
		"tools", len(allTools),
		"resources", len(allResources),
		"prompts", len(allPrompts))

	return nil
}

// queryPlugTools queries a plug for its tools list
func (m *Manager) queryPlugTools(ctx context.Context, plug *Plug) ([]json.RawMessage, error) {
	req := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "tools/list",
	}

	respBody, err := plug.sendJSONRPCRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to query tools: %w", err)
	}

	var resp struct {
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}

	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse tools response: %w", err)
	}

	return resp.Result.Tools, nil
}

// queryPlugResources queries a plug for its resources list
func (m *Manager) queryPlugResources(ctx context.Context, plug *Plug) ([]json.RawMessage, error) {
	req := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      2,
		Method:  "resources/list",
	}

	respBody, err := plug.sendJSONRPCRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to query resources: %w", err)
	}

	var resp struct {
		Result struct {
			Resources []json.RawMessage `json:"resources"`
		} `json:"result"`
	}

	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse resources response: %w", err)
	}

	return resp.Result.Resources, nil
}

// queryPlugPrompts queries a plug for its prompts list
func (m *Manager) queryPlugPrompts(ctx context.Context, plug *Plug) ([]json.RawMessage, error) {
	req := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      3,
		Method:  "prompts/list",
	}

	respBody, err := plug.sendJSONRPCRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to query prompts: %w", err)
	}

	var resp struct {
		Result struct {
			Prompts []json.RawMessage `json:"prompts"`
		} `json:"result"`
	}

	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse prompts response: %w", err)
	}

	return resp.Result.Prompts, nil
}

// prefixTool adds plugID prefix to a tool's name
func (m *Manager) prefixTool(plugID string, toolRaw json.RawMessage) (json.RawMessage, RouteInfo, error) {
	var tool map[string]any
	if err := json.Unmarshal(toolRaw, &tool); err != nil {
		return nil, RouteInfo{}, err
	}

	originalName, ok := tool["name"].(string)
	if !ok {
		return nil, RouteInfo{}, fmt.Errorf("tool missing name field")
	}

	// Prefix the name
	prefixedName := fmt.Sprintf("%s:%s", plugID, originalName)
	tool["name"] = prefixedName

	// Marshal back to JSON
	prefixedTool, err := json.Marshal(tool)
	if err != nil {
		return nil, RouteInfo{}, err
	}

	return prefixedTool, RouteInfo{PlugID: plugID, OriginalName: originalName}, nil
}

// prefixResource adds plugID prefix to a resource's URI
func (m *Manager) prefixResource(plugID string, resourceRaw json.RawMessage) (json.RawMessage, RouteInfo, error) {
	var resource map[string]any
	if err := json.Unmarshal(resourceRaw, &resource); err != nil {
		return nil, RouteInfo{}, err
	}

	originalURI, ok := resource["uri"].(string)
	if !ok {
		return nil, RouteInfo{}, fmt.Errorf("resource missing uri field")
	}

	// Prefix the URI
	prefixedURI := fmt.Sprintf("%s:%s", plugID, originalURI)
	resource["uri"] = prefixedURI

	// Marshal back to JSON
	prefixedResource, err := json.Marshal(resource)
	if err != nil {
		return nil, RouteInfo{}, err
	}

	return prefixedResource, RouteInfo{PlugID: plugID, OriginalName: originalURI}, nil
}

// prefixPrompt adds plugID prefix to a prompt's name
func (m *Manager) prefixPrompt(plugID string, promptRaw json.RawMessage) (json.RawMessage, RouteInfo, error) {
	var prompt map[string]any
	if err := json.Unmarshal(promptRaw, &prompt); err != nil {
		return nil, RouteInfo{}, err
	}

	originalName, ok := prompt["name"].(string)
	if !ok {
		return nil, RouteInfo{}, fmt.Errorf("prompt missing name field")
	}

	// Prefix the name
	prefixedName := fmt.Sprintf("%s:%s", plugID, originalName)
	prompt["name"] = prefixedName

	// Marshal back to JSON
	prefixedPrompt, err := json.Marshal(prompt)
	if err != nil {
		return nil, RouteInfo{}, err
	}

	return prefixedPrompt, RouteInfo{PlugID: plugID, OriginalName: originalName}, nil
}

// handleGatewayRequest handles unified /mcp requests
func (m *Manager) handleGatewayRequest(w http.ResponseWriter, r *http.Request) {
	// Verify Content-Type for JSON-RPC
	contentType := r.Header.Get("Content-Type")
	if !strings.Contains(contentType, "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusBadRequest)
		return
	}

	// Lazy initialize cache on first request using sync.Once
	// This guarantees single initialization even under concurrent requests
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	m.initOnce.Do(func() {
		m.initErr = m.initializeGatewayCache(ctx)
	})

	// Check if initialization failed
	if m.initErr != nil {
		writeJSONRPCError(w, nil, -32603, "Gateway initialization failed", m.initErr.Error())
		return
	}

	// Parse JSON-RPC request
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var req jsonRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONRPCError(w, nil, -32700, "Parse error", "Invalid JSON")
		return
	}

	// Route based on method
	switch req.Method {
	case "initialize":
		m.handleInitialize(w, req)
	case "notifications/initialized":
		m.handleInitializedNotification(w, req)
	case "tools/list":
		m.handleToolsList(w, req)
	case "tools/call":
		m.handleToolsCall(w, r, req)
	case "resources/list":
		m.handleResourcesList(w, req)
	case "resources/read":
		m.handleResourcesRead(w, r, req)
	case "prompts/list":
		m.handlePromptsList(w, req)
	case "prompts/get":
		m.handlePromptsGet(w, r, req)
	default:
		writeJSONRPCError(w, req.ID, -32601, "Method not found", fmt.Sprintf("Unknown method: %s", req.Method))
	}
}

// handleInitialize handles the MCP initialize request for the gateway.
// Returns the gateway's capabilities which aggregate all plugs.
func (m *Manager) handleInitialize(w http.ResponseWriter, req jsonRPCRequest) {
	// Return gateway capabilities
	result := map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
			"resources": map[string]any{
				"subscribe":   false,
				"listChanged": false,
			},
			"prompts": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    "mcp-swap-gateway",
			"version": "1.0.0",
		},
	}

	if err := writeJSONRPCResponse(w, req.ID, result); err != nil {
		slog.Error("Failed to write initialize response", "error", err)
	}
}

// handleInitializedNotification handles the initialized notification from the client.
// This is sent after the client receives the initialize response.
// For the gateway, this is a no-op but we need to accept it.
func (m *Manager) handleInitializedNotification(w http.ResponseWriter, req jsonRPCRequest) {
	// Notifications don't require a response
	w.WriteHeader(http.StatusNoContent)
}

// handleToolsList returns the cached aggregated tools list
func (m *Manager) handleToolsList(w http.ResponseWriter, req jsonRPCRequest) {
	m.cacheMu.RLock()
	tools := m.toolsCache
	m.cacheMu.RUnlock()

	result := map[string]any{
		"tools": tools,
	}

	if err := writeJSONRPCResponse(w, req.ID, result); err != nil {
		slog.Error("Failed to write tools/list response", "error", err)
	}
}

// handleToolsCall routes tool call to the appropriate plug
func (m *Manager) handleToolsCall(w http.ResponseWriter, r *http.Request, req jsonRPCRequest) {
	// Parse params to extract tool name
	var params struct {
		Name      string `json:"name"`
		Arguments any    `json:"arguments"`
	}

	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSONRPCError(w, req.ID, -32602, "Invalid params", "Failed to parse tool call params")
		return
	}

	// Look up routing info
	m.cacheMu.RLock()
	routeInfo, found := m.toolRoutes[params.Name]
	m.cacheMu.RUnlock()

	if !found {
		writeJSONRPCError(w, req.ID, -32602, "Unknown tool", params.Name)
		return
	}

	// Rewrite request with original name
	params.Name = routeInfo.OriginalName
	newParams, err := json.Marshal(params)
	if err != nil {
		writeJSONRPCError(w, req.ID, -32603, "Internal error", "Failed to rewrite params")
		return
	}

	req.Params = newParams

	// Forward to plug
	m.forwardRequestToPlug(w, r, routeInfo.PlugID, req)
}

// handleResourcesList returns the cached aggregated resources list
func (m *Manager) handleResourcesList(w http.ResponseWriter, req jsonRPCRequest) {
	m.cacheMu.RLock()
	resources := m.resourcesCache
	m.cacheMu.RUnlock()

	result := map[string]any{
		"resources": resources,
	}

	if err := writeJSONRPCResponse(w, req.ID, result); err != nil {
		slog.Error("Failed to write resources/list response", "error", err)
	}
}

// handleResourcesRead routes resource read to the appropriate plug
func (m *Manager) handleResourcesRead(w http.ResponseWriter, r *http.Request, req jsonRPCRequest) {
	// Parse params to extract URI
	var params struct {
		URI string `json:"uri"`
	}

	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSONRPCError(w, req.ID, -32602, "Invalid params", "Failed to parse resource read params")
		return
	}

	// Look up routing info
	m.cacheMu.RLock()
	routeInfo, found := m.resourceRoutes[params.URI]
	m.cacheMu.RUnlock()

	if !found {
		writeJSONRPCError(w, req.ID, -32002, "Resource not found", params.URI)
		return
	}

	// Rewrite request with original URI
	params.URI = routeInfo.OriginalName
	newParams, err := json.Marshal(params)
	if err != nil {
		writeJSONRPCError(w, req.ID, -32603, "Internal error", "Failed to rewrite params")
		return
	}

	req.Params = newParams

	// Forward to plug
	m.forwardRequestToPlug(w, r, routeInfo.PlugID, req)
}

// handlePromptsList returns the cached aggregated prompts list
func (m *Manager) handlePromptsList(w http.ResponseWriter, req jsonRPCRequest) {
	m.cacheMu.RLock()
	prompts := m.promptsCache
	m.cacheMu.RUnlock()

	result := map[string]any{
		"prompts": prompts,
	}

	if err := writeJSONRPCResponse(w, req.ID, result); err != nil {
		slog.Error("Failed to write prompts/list response", "error", err)
	}
}

// handlePromptsGet routes prompt get to the appropriate plug
func (m *Manager) handlePromptsGet(w http.ResponseWriter, r *http.Request, req jsonRPCRequest) {
	// Parse params to extract prompt name
	var params struct {
		Name      string `json:"name"`
		Arguments any    `json:"arguments,omitempty"`
	}

	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSONRPCError(w, req.ID, -32602, "Invalid params", "Failed to parse prompt get params")
		return
	}

	// Look up routing info
	m.cacheMu.RLock()
	routeInfo, found := m.promptRoutes[params.Name]
	m.cacheMu.RUnlock()

	if !found {
		writeJSONRPCError(w, req.ID, -32602, "Unknown prompt", params.Name)
		return
	}

	// Rewrite request with original name
	params.Name = routeInfo.OriginalName
	newParams, err := json.Marshal(params)
	if err != nil {
		writeJSONRPCError(w, req.ID, -32603, "Internal error", "Failed to rewrite params")
		return
	}

	req.Params = newParams

	// Forward to plug
	m.forwardRequestToPlug(w, r, routeInfo.PlugID, req)
}

// forwardRequestToPlug forwards a rewritten JSON-RPC request to a specific plug
func (m *Manager) forwardRequestToPlug(w http.ResponseWriter, r *http.Request, plugID string, req jsonRPCRequest) {
	// Get or start the plug
	plug, err := m.getOrStart(r.Context(), plugID)
	if err != nil {
		slog.Error("Failed to get or start plug for gateway request", "user", m.user.ID, "plug", plugID, "error", err)
		writeJSONRPCError(w, req.ID, -32603, "Internal error", fmt.Sprintf("Failed to start plug: %v", err))
		return
	}

	// Marshal the rewritten request
	reqBody, err := json.Marshal(req)
	if err != nil {
		writeJSONRPCError(w, req.ID, -32603, "Internal error", "Failed to marshal request")
		return
	}

	// Create a new request with the rewritten body
	newReq := r.Clone(r.Context())
	newReq.Body = io.NopCloser(bytes.NewReader(reqBody))
	newReq.ContentLength = int64(len(reqBody))

	// Forward to plug
	plug.ServeHTTP(w, newReq)
}

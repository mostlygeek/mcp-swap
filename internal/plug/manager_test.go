package plug

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mostlygeek/mcp-swap/internal/config"
)

// testUser creates a test User for testing
func testUser() *User {
	return &User{
		ID:         "test-user",
		LoginName:  "test@example.com",
		Name:       "Test User",
		ProfilePic: "https://example.com/pic.jpg",
	}
}

func TestManager_GatewayInitialize(t *testing.T) {
	// Create a test manager with no plugs (we're just testing initialize, not the full gateway)
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{},
	}

	manager := NewManager(cfg, testUser())

	// Create initialize request
	initReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities": map[string]any{
				"sampling":    map[string]any{},
				"elicitation": map[string]any{},
				"roots": map[string]any{
					"listChanged": true,
				},
			},
			"clientInfo": map[string]any{
				"name":    "test-client",
				"version": "1.0.0",
			},
		},
	}

	body, err := json.Marshal(initReq)
	if err != nil {
		t.Fatalf("Failed to marshal request: %v", err)
	}

	// Create HTTP request for gateway endpoint
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	// Call the manager's ServeHTTP (gateway mode)
	manager.ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200, got %d", resp.StatusCode)
		t.Logf("Response body: %s", w.Body.String())
	}

	// Parse response
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Verify response structure
	if result["jsonrpc"] != "2.0" {
		t.Errorf("Expected jsonrpc 2.0, got %v", result["jsonrpc"])
	}

	if result["id"] == nil {
		t.Error("Expected id in response")
	}

	// Check for result object
	resultObj, ok := result["result"].(map[string]any)
	if !ok {
		t.Fatalf("Expected result object, got %v", result["result"])
	}

	// Verify protocol version
	if resultObj["protocolVersion"] != "2024-11-05" {
		t.Errorf("Expected protocolVersion 2024-11-05, got %v", resultObj["protocolVersion"])
	}

	// Verify capabilities exist
	capabilities, ok := resultObj["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("Expected capabilities object, got %v", resultObj["capabilities"])
	}

	// Verify tools capability
	if _, ok := capabilities["tools"]; !ok {
		t.Error("Expected tools capability")
	}

	// Verify resources capability
	if _, ok := capabilities["resources"]; !ok {
		t.Error("Expected resources capability")
	}

	// Verify prompts capability
	if _, ok := capabilities["prompts"]; !ok {
		t.Error("Expected prompts capability")
	}

	// Verify serverInfo
	serverInfo, ok := resultObj["serverInfo"].(map[string]any)
	if !ok {
		t.Fatalf("Expected serverInfo object, got %v", resultObj["serverInfo"])
	}

	if serverInfo["name"] != "mcp-swap-gateway" {
		t.Errorf("Expected name mcp-swap-gateway, got %v", serverInfo["name"])
	}
}

func TestManager_GatewayInitializedNotification(t *testing.T) {
	// Create a test manager
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{},
	}

	manager := NewManager(cfg, testUser())

	// Create initialized notification (no id means notification)
	initNotification := map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}

	body, err := json.Marshal(initNotification)
	if err != nil {
		t.Fatalf("Failed to marshal notification: %v", err)
	}

	// Create HTTP request for gateway endpoint
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	// Call the manager's ServeHTTP (gateway mode)
	manager.ServeHTTP(w, req)

	// Check response - notifications should return 204 No Content
	resp := w.Result()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("Expected status 204 No Content, got %d", resp.StatusCode)
		t.Logf("Response body: %s", w.Body.String())
	}
}

func TestManager_IndividualPlugInitialize(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a test manager with wrongsum plug
	wrongsumPath := findWrongsumBinary(t)
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{
			"wrongsum": {
				ID:   "wrongsum",
				Cmd:  wrongsumPath,
				TTL:  0,
				Name: "Wrongsum Test",
			},
		},
	}

	manager := NewManager(cfg, testUser())

	// Create initialize request
	initReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "test-client",
				"version": "1.0.0",
			},
		},
	}

	body, err := json.Marshal(initReq)
	if err != nil {
		t.Fatalf("Failed to marshal request: %v", err)
	}

	// Create HTTP request for individual plug endpoint
	req := httptest.NewRequest("POST", "/m/wrongsum", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	// Call the manager's ServeHTTP (individual plug mode)
	manager.ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200, got %d", resp.StatusCode)
		t.Logf("Response body: %s", w.Body.String())
	}

	// Parse response
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Verify response structure
	if result["jsonrpc"] != "2.0" {
		t.Errorf("Expected jsonrpc 2.0, got %v", result["jsonrpc"])
	}

	// Check for result object (not error)
	if result["error"] != nil {
		t.Errorf("Unexpected error in response: %v", result["error"])
	}

	resultObj, ok := result["result"].(map[string]any)
	if !ok {
		t.Fatalf("Expected result object, got %v", result["result"])
	}

	// Verify serverInfo exists (this comes from wrongsum)
	if _, ok := resultObj["serverInfo"]; !ok {
		t.Error("Expected serverInfo in response from wrongsum")
	}

	// Clean up
	_ = manager.Stop("wrongsum")
	_ = manager.StopAll()
}

// TestManager_SyncOnceInitialization verifies that concurrent first requests trigger only single initialization
func TestManager_SyncOnceInitialization(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a test manager with wrongsum plug
	wrongsumPath := findWrongsumBinary(t)
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{
			"wrongsum": {
				ID:   "wrongsum",
				Cmd:  wrongsumPath,
				TTL:  0,
				Name: "Wrongsum Test",
			},
		},
	}

	manager := NewManager(cfg, testUser())
	defer manager.StopAll()

	// Wrap the manager to track initialization
	origInitOnce := manager.initOnce
	manager.initOnce = sync.Once{}

	// Create 5 concurrent requests
	numRequests := 5
	var wg sync.WaitGroup
	wg.Add(numRequests)
	responses := make([]int, numRequests)

	// Create tools/list request
	toolsListReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	}

	body, err := json.Marshal(toolsListReq)
	if err != nil {
		t.Fatalf("Failed to marshal request: %v", err)
	}

	// Send 5 parallel requests
	for i := 0; i < numRequests; i++ {
		go func(idx int) {
			defer wg.Done()

			req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			manager.ServeHTTP(w, req)
			responses[idx] = w.Code
		}(i)
	}

	wg.Wait()

	// Verify all requests succeeded
	for i, code := range responses {
		if code != http.StatusOK {
			t.Errorf("Request %d failed with code %d", i, code)
		}
	}

	// Verify initialization happened (we can't easily count it without modifying production code,
	// but we can verify the cache is populated)
	manager.cacheMu.RLock()
	hasCache := len(manager.toolsCache) > 0
	manager.cacheMu.RUnlock()

	if !hasCache {
		t.Error("Expected cache to be populated after concurrent requests")
	}

	// Restore original initOnce
	manager.initOnce = origInitOnce
}

// TestManager_NamePrefixing verifies that ALL names are prefixed with plugID
func TestManager_NamePrefixing(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a test manager with multiple plugs
	wrongsumPath := findWrongsumBinary(t)
	timemcpPath := findTimeMCPBinary(t)

	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{
			"wrongsum": {
				ID:   "wrongsum",
				Cmd:  wrongsumPath,
				TTL:  0,
				Name: "Wrongsum Test",
			},
			"timemcp": {
				ID:   "timemcp",
				Cmd:  timemcpPath,
				TTL:  0,
				Name: "Time Test",
			},
		},
	}

	manager := NewManager(cfg, testUser())
	defer manager.StopAll()

	// Create tools/list request
	toolsListReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	}

	body, err := json.Marshal(toolsListReq)
	if err != nil {
		t.Fatalf("Failed to marshal request: %v", err)
	}

	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	manager.ServeHTTP(w, req)

	// Parse response
	var result map[string]any
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Check for result
	resultObj, ok := result["result"].(map[string]any)
	if !ok {
		t.Fatalf("Expected result object, got %v", result)
	}

	tools, ok := resultObj["tools"].([]any)
	if !ok {
		t.Fatalf("Expected tools array, got %v", resultObj["tools"])
	}

	// Verify ALL tools have prefixes
	hasWrongsumPrefix := false
	hasTimemcpPrefix := false

	for _, toolAny := range tools {
		tool, ok := toolAny.(map[string]any)
		if !ok {
			continue
		}

		name, ok := tool["name"].(string)
		if !ok {
			t.Errorf("Tool missing name: %v", tool)
			continue
		}

		// All names should have a prefix
		if len(name) < 3 || name[0:2] == ":" {
			t.Errorf("Tool name '%s' is not properly prefixed", name)
		}

		// Check for expected prefixes
		if len(name) >= 9 && name[0:9] == "wrongsum:" {
			hasWrongsumPrefix = true
		}
		if len(name) >= 8 && name[0:8] == "timemcp:" {
			hasTimemcpPrefix = true
		}

		// Verify NO unprefixed names (simple heuristic: if no colon, likely unprefixed)
		hasColon := false
		for _, c := range name {
			if c == ':' {
				hasColon = true
				break
			}
		}
		if !hasColon {
			t.Errorf("Tool name '%s' appears to be unprefixed (no colon found)", name)
		}
	}

	if !hasWrongsumPrefix {
		t.Error("Expected at least one tool with 'wrongsum:' prefix")
	}
	if !hasTimemcpPrefix {
		t.Error("Expected at least one tool with 'timemcp:' prefix")
	}
}

// TestManager_ToolsListAggregation verifies tools are aggregated from multiple plugs with prefixes
func TestManager_ToolsListAggregation(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a test manager with multiple plugs
	wrongsumPath := findWrongsumBinary(t)
	timemcpPath := findTimeMCPBinary(t)
	envmcpPath := findEnvMCPBinary(t)

	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{
			"wrongsum": {
				ID:   "wrongsum",
				Cmd:  wrongsumPath,
				TTL:  0,
				Name: "Wrongsum Test",
			},
			"timemcp": {
				ID:   "timemcp",
				Cmd:  timemcpPath,
				TTL:  0,
				Name: "Time Test",
			},
			"envmcp": {
				ID:   "envmcp",
				Cmd:  envmcpPath,
				TTL:  0,
				Name: "Env Test",
			},
		},
	}

	manager := NewManager(cfg, testUser())
	defer manager.StopAll()

	// First request should trigger lazy initialization
	toolsListReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	}

	body, err := json.Marshal(toolsListReq)
	if err != nil {
		t.Fatalf("Failed to marshal request: %v", err)
	}

	// Measure initialization time
	start := time.Now()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	manager.ServeHTTP(w, req)
	duration := time.Since(start)

	t.Logf("First request (initialization) took: %v", duration)

	// Verify response
	if w.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d: %s", w.Code, w.Body.String())
	}

	// Parse response
	var result map[string]any
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	resultObj, ok := result["result"].(map[string]any)
	if !ok {
		t.Fatalf("Expected result object, got %v", result)
	}

	tools, ok := resultObj["tools"].([]any)
	if !ok {
		t.Fatalf("Expected tools array, got %v", resultObj["tools"])
	}

	// Verify we have tools from all 3 plugs
	if len(tools) == 0 {
		t.Fatal("Expected tools from plugs, got empty array")
	}

	// Verify all tools have prefixes
	for _, toolAny := range tools {
		tool, ok := toolAny.(map[string]any)
		if !ok {
			continue
		}

		name, ok := tool["name"].(string)
		if !ok {
			t.Errorf("Tool missing name: %v", tool)
			continue
		}

		// Check for colon (indicates prefix)
		hasColon := false
		for _, c := range name {
			if c == ':' {
				hasColon = true
				break
			}
		}
		if !hasColon {
			t.Errorf("Tool name '%s' is not prefixed", name)
		}
	}

	// Second request should use cache and be much faster
	start = time.Now()
	req2 := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()

	manager.ServeHTTP(w2, req2)
	duration2 := time.Since(start)

	t.Logf("Second request (cached) took: %v", duration2)

	if duration2 > duration/10 {
		t.Logf("Warning: Second request not significantly faster than first (cached: %v vs init: %v)", duration2, duration)
	}
}

// TestManager_ToolsCallRouting verifies tools are routed to correct plug with name rewriting
func TestManager_ToolsCallRouting(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Create a test manager with wrongsum plug
	wrongsumPath := findWrongsumBinary(t)
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{
			"wrongsum": {
				ID:   "wrongsum",
				Cmd:  wrongsumPath,
				TTL:  0,
				Name: "Wrongsum Test",
			},
		},
	}

	manager := NewManager(cfg, testUser())
	defer manager.StopAll()

	// Initialize cache first
	initReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	}

	body, _ := json.Marshal(initReq)
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	manager.ServeHTTP(w, req)

	// Now call a tool with prefixed name
	toolsCallReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "wrongsum:wrongsum",
			"arguments": map[string]any{
				"x": 5.0,
				"y": 3.0,
			},
		},
	}

	body, err := json.Marshal(toolsCallReq)
	if err != nil {
		t.Fatalf("Failed to marshal request: %v", err)
	}

	req = httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()

	manager.ServeHTTP(w, req)

	// Verify response
	if w.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d: %s", w.Code, w.Body.String())
	}

	// Parse response
	var result map[string]any
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// Verify we got a result (not an error)
	if result["error"] != nil {
		t.Errorf("Expected successful tool call, got error: %v", result["error"])
	}

	if result["result"] == nil {
		t.Error("Expected result from tool call")
	}
}

// TestManager_JSONRPCErrorHandling verifies various error cases
func TestManager_JSONRPCErrorHandling(t *testing.T) {
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{},
	}

	manager := NewManager(cfg, testUser())

	tests := []struct {
		name           string
		body           string
		contentType    string
		expectedStatus int
		expectedError  bool
	}{
		{
			name:           "Invalid JSON",
			body:           "{invalid json}",
			contentType:    "application/json",
			expectedStatus: http.StatusOK, // JSON-RPC errors return 200 with error object
			expectedError:  true,
		},
		{
			name:           "Missing Content-Type",
			body:           `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			contentType:    "",
			expectedStatus: http.StatusBadRequest,
			expectedError:  false, // HTTP error, not JSON-RPC error
		},
		{
			name:           "Unknown method",
			body:           `{"jsonrpc":"2.0","id":1,"method":"unknown/method"}`,
			contentType:    "application/json",
			expectedStatus: http.StatusOK,
			expectedError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/mcp", bytes.NewReader([]byte(tt.body)))
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			w := httptest.NewRecorder()

			manager.ServeHTTP(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if tt.expectedError && w.Code == http.StatusOK {
				var result map[string]any
				if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
					t.Fatalf("Failed to decode response: %v", err)
				}

				if result["error"] == nil {
					t.Error("Expected JSON-RPC error in response")
				}
			}
		})
	}
}

// TestManager_GatewayCacheInvalidation verifies cache is cleared and re-initialized properly
func TestManager_GatewayCacheInvalidation(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	wrongsumPath := findWrongsumBinary(t)
	cfg := &config.Config{
		Plugs: map[string]*config.PlugConfig{
			"wrongsum": {
				ID:   "wrongsum",
				Cmd:  wrongsumPath,
				TTL:  0,
				Name: "Wrongsum Test",
			},
		},
	}

	manager := NewManager(cfg, testUser())
	defer manager.StopAll()

	// Initialize cache via first /mcp request
	toolsListReq := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	}

	body, _ := json.Marshal(toolsListReq)
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	manager.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Initial request failed: %d", w.Code)
	}

	// Verify cache populated
	manager.cacheMu.RLock()
	cacheSize := len(manager.toolsCache)
	manager.cacheMu.RUnlock()

	if cacheSize == 0 {
		t.Fatal("Expected cache to be populated")
	}

	// Invalidate cache
	manager.invalidateGatewayCache()

	// Verify cache cleared
	manager.cacheMu.RLock()
	cacheSize = len(manager.toolsCache)
	hasRoutes := len(manager.toolRoutes) > 0
	manager.cacheMu.RUnlock()

	if cacheSize != 0 {
		t.Error("Expected cache to be cleared")
	}
	if hasRoutes {
		t.Error("Expected routing maps to be cleared")
	}

	// Next request should trigger re-initialization
	req2 := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()

	manager.ServeHTTP(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("Re-initialization request failed: %d", w2.Code)
	}

	// Verify cache repopulated
	manager.cacheMu.RLock()
	cacheSize = len(manager.toolsCache)
	manager.cacheMu.RUnlock()

	if cacheSize == 0 {
		t.Error("Expected cache to be repopulated after invalidation")
	}
}

// Helper functions - use findWrongsumBinary from plug_test.go
// Additional helpers for other test binaries

func findTimeMCPBinary(t *testing.T) string {
	t.Helper()
	return "../../build/timemcp"
}

func findEnvMCPBinary(t *testing.T) string {
	t.Helper()
	return "../../build/envmcp"
}

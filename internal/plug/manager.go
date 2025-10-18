package plug

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"github.com/mostlygeek/mcp-swap/internal/config"
	"golang.org/x/sync/errgroup"
)

// contextKey is used for storing plug ID in request context.
type contextKey struct{}

var plugIDContextKey = contextKey{}

// ContextWithPlugID adds a plug ID to the request context.
func ContextWithPlugID(ctx context.Context, plugID string) context.Context {
	return context.WithValue(ctx, plugIDContextKey, plugID)
}

// PlugIDFromContext extracts the plug ID from the request context.
func PlugIDFromContext(ctx context.Context) (string, bool) {
	plugID, ok := ctx.Value(plugIDContextKey).(string)
	return plugID, ok
}

// Manager manages multiple Plug instances for a single user.
// It implements http.Handler to route requests to the appropriate Plug,
// automatically starting plugs on demand.
type Manager struct {
	config *config.Config
	plugs  map[string]*Plug // plugId -> Plug instance (never removed, minimal resources)
	mu     sync.RWMutex
	userID string // Tailscale user ID
}

// NewManager creates a new Manager for the given user.
func NewManager(cfg *config.Config, userID string) *Manager {
	return &Manager{
		config: cfg,
		plugs:  make(map[string]*Plug),
		userID: userID,
	}
}

// ServeHTTP implements http.Handler.
// It extracts the plugId from the request context, gets or starts the plug,
// and delegates the request to the plug's ServeHTTP.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Extract plugId from context (Server adds it before calling Manager)
	plugID, ok := PlugIDFromContext(r.Context())
	if !ok || plugID == "" {
		slog.Error("Plug ID not found in request context", "user", m.userID)
		http.Error(w, "plug ID not found in request context", http.StatusBadRequest)
		return
	}

	slog.Debug("Manager received request", "user", m.userID, "plug", plugID, "method", r.Method)

	// Get or start the plug
	plug, err := m.getOrStart(r.Context(), plugID)
	if err != nil {
		slog.Error("Failed to get or start plug", "user", m.userID, "plug", plugID, "error", err)
		http.Error(w, fmt.Sprintf("failed to start plug: %v", err), http.StatusServiceUnavailable)
		return
	}

	// Delegate to plug's ServeHTTP (Plug handles JSON-RPC and TTL reset)
	plug.ServeHTTP(w, r)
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
			slog.Debug("Using existing ready plug", "user", m.userID, "plug", plugID)
			return plug, nil
		}

		// If plug is stopped, restart it
		if plug.State() == PlugStateStopped {
			slog.Info("Restarting stopped plug", "user", m.userID, "plug", plugID)
			if err := plug.Connect(context.Background()); err != nil {
				slog.Error("Failed to restart plug", "user", m.userID, "plug", plugID, "error", err)
				return nil, fmt.Errorf("failed to restart plug %q: %w", plugID, err)
			}
			slog.Info("Plug restarted successfully", "user", m.userID, "plug", plugID)
			return plug, nil
		}

		// Plug exists but not ready (Starting/Stopping)
		slog.Warn("Plug exists but not ready", "user", m.userID, "plug", plugID, "state", plug.State())
		return nil, fmt.Errorf("plug %q is not ready (state: %s)", plugID, plug.State())
	}

	// Plug doesn't exist, create and start it
	slog.Info("Starting new plug", "user", m.userID, "plug", plugID)

	// Look up PlugConfig by plugId
	plugConfig, ok := m.config.Plugs[plugID]
	if !ok {
		slog.Error("Plug not found in configuration", "user", m.userID, "plug", plugID)
		return nil, fmt.Errorf("plug %q not found in configuration", plugID)
	}

	// Create new Plug
	plug, err := New(plugConfig)
	if err != nil {
		slog.Error("Failed to create plug", "user", m.userID, "plug", plugID, "error", err)
		return nil, fmt.Errorf("failed to create plug %q: %w", plugID, err)
	}

	// Store in map (never removed, minimal resources)
	m.plugs[plugID] = plug

	// Connect the plug with a background context (not tied to the HTTP request)
	// The plug process should live longer than the individual HTTP request
	if err := plug.Connect(context.Background()); err != nil {
		slog.Error("Failed to connect plug", "user", m.userID, "plug", plugID, "error", err)
		return nil, fmt.Errorf("failed to connect plug %q: %w", plugID, err)
	}

	slog.Info("Plug started successfully", "user", m.userID, "plug", plugID)
	return plug, nil
}

// Stop stops the specified plug.
// The plug remains in the map but transitions to stopped state.
func (m *Manager) Stop(plugID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	slog.Info("Stopping plug", "user", m.userID, "plug", plugID)

	plug, exists := m.plugs[plugID]
	if !exists {
		slog.Error("Plug not found for stop", "user", m.userID, "plug", plugID)
		return fmt.Errorf("plug %q not found", plugID)
	}

	plug.Close()
	slog.Info("Plug stopped", "user", m.userID, "plug", plugID)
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
			// Create Plug instance in Stopped state
			var err error
			plug, err = New(plugConfig)
			if err != nil {
				// Log error but continue - this shouldn't happen
				// since config was already validated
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

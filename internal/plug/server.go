package plug

import (
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/mostlygeek/mcp-swap/internal/config"
	"golang.org/x/sync/errgroup"
)

// User represents a Tailscale user.
type User struct {
	ID   string // Tailscale user ID (unique identifier)
	Name string // Display name (optional)
}

// contextKey for storing User in context.
type userContextKey struct{}

var userCtxKey = userContextKey{}

// ContextWithUser adds a User to the request context.
func ContextWithUser(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, userCtxKey, user)
}

// UserFromContext extracts the User from the request context.
func UserFromContext(ctx context.Context) (*User, bool) {
	user, ok := ctx.Value(userCtxKey).(*User)
	return user, ok
}

// Server manages multiple Manager instances (one per user) and handles HTTP routing.
// It implements http.Handler.
type Server struct {
	config   *config.Config
	managers map[string]*Manager // User.ID -> Manager
	mu       sync.RWMutex
}

// NewServer creates a new Server with the given configuration.
func NewServer(cfg *config.Config) *Server {
	return &Server{
		config:   cfg,
		managers: make(map[string]*Manager),
	}
}

// ServeHTTP implements http.Handler.
// It routes requests based on path and method:
//   - GET / -> handleList
//   - POST /m/{plugId} -> handleProxy
//   - DELETE /m/{plugId} -> handleStop
//   - GET /m/{plugId} -> 405 Method Not Allowed
//   - Everything else -> 404 Not Found
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Extract User from context (injected by auth middleware outside Server)
	_, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized: user not found in context", http.StatusForbidden)
		return
	}

	// Route based on path and method
	path := r.URL.Path

	// GET /
	if path == "/" && r.Method == http.MethodGet {
		s.handleList(w, r)
		return
	}

	// Routes under /m/{plugId}
	if strings.HasPrefix(path, "/m/") {
		plugID := strings.TrimPrefix(path, "/m/")
		plugID = strings.TrimSuffix(plugID, "/")

		if plugID == "" {
			http.Error(w, "plug ID required", http.StatusBadRequest)
			return
		}

		switch r.Method {
		case http.MethodPost:
			s.handleProxy(plugID, w, r)
			return
		case http.MethodDelete:
			s.handleStop(plugID, w, r)
			return
		case http.MethodGet:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
	}

	// Everything else: 404
	http.Error(w, "Not found", http.StatusNotFound)
}

// getOrCreateManager gets or creates a Manager for the user.
// Thread-safe with mutex.
func (s *Server) getOrCreateManager(r *http.Request) *Manager {
	user, _ := UserFromContext(r.Context())

	s.mu.Lock()
	defer s.mu.Unlock()

	manager, exists := s.managers[user.ID]
	if !exists {
		manager = NewManager(s.config, user.ID)
		s.managers[user.ID] = manager
	}

	return manager
}

// handleList renders an HTML page showing all available plugs for the user.
func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	manager := s.getOrCreateManager(r)
	plugs := manager.List()

	// Prepare data for template
	type plugData struct {
		Name        string
		ID          string
		Description string
		Status      string
	}

	data := struct {
		Plugs []plugData
	}{
		Plugs: make([]plugData, 0, len(plugs)),
	}

	for _, plug := range plugs {
		name := plug.Name
		if name == "" {
			name = plug.ID
		}

		status := "Stopped"
		if plug.IsReady() {
			status = "Running"
		}

		data.Plugs = append(data.Plugs, plugData{
			Name:        name,
			ID:          plug.ID,
			Description: plug.Description,
			Status:      status,
		})
	}

	// Render template
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := htmlTemplate.Execute(w, data); err != nil {
		slog.Error("Failed to execute template", "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// handleProxy delegates the request to the Manager, which will route to the appropriate Plug.
func (s *Server) handleProxy(plugID string, w http.ResponseWriter, r *http.Request) {
	acceptHdr := r.Header.Get("Accept")

	// MCP requests for Streamable HTTP require both of these content types to be present
	if !strings.Contains(acceptHdr, "application/json") || !strings.Contains(acceptHdr, "text/event-stream") {
		http.Error(w, "Invalid Accept header: MCP Streamable HTTP requires 'application/json' and 'text/event-stream'", http.StatusBadRequest)
		return
	}

	manager := s.getOrCreateManager(r)

	// Add plugId to request context
	ctx := ContextWithPlugID(r.Context(), plugID)

	// Delegate to manager.ServeHTTP (Manager extracts plugId from context)
	manager.ServeHTTP(w, r.WithContext(ctx))
}

// handleStop stops the specified plug for the user.
func (s *Server) handleStop(plugID string, w http.ResponseWriter, r *http.Request) {
	user, _ := UserFromContext(r.Context())

	s.mu.RLock()
	manager, exists := s.managers[user.ID]
	s.mu.RUnlock()

	if !exists {
		// No manager means no plugs running
		http.Error(w, "plug not found", http.StatusNotFound)
		return
	}

	if err := manager.Stop(plugID); err != nil {
		http.Error(w, fmt.Sprintf("failed to stop plug: %v", err), http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// Shutdown gracefully shuts down all managers and their plugs.
// Respects context timeout.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.RLock()
	// Collect all managers
	managers := make([]*Manager, 0, len(s.managers))
	for _, manager := range s.managers {
		managers = append(managers, manager)
	}
	s.mu.RUnlock()

	// Stop all managers in parallel
	g, _ := errgroup.WithContext(ctx)
	for _, manager := range managers {
		manager := manager // capture loop variable
		g.Go(func() error {
			if err := manager.StopAll(); err != nil {
				slog.Error("Error stopping manager", "error", err)
			}
			return nil // Don't block shutdown on errors
		})
	}

	// Wait for all managers to stop or context timeout
	if err := g.Wait(); err != nil {
		return err
	}

	return nil
}

// htmlTemplate is the HTML template for the plug list page.
var htmlTemplate = template.Must(template.New("list").Parse(`<!DOCTYPE html>
<html>
<head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>MCP Swap - Available Plugs</title>
    <style>
        body {
            font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
            max-width: 800px;
            margin: 40px auto;
            padding: 0 20px;
            line-height: 1.6;
            color: #333;
        }
        h1 {
            color: #2c3e50;
            border-bottom: 2px solid #3498db;
            padding-bottom: 10px;
        }
        ul {
            list-style: none;
            padding: 0;
        }
        li {
            background: #f8f9fa;
            border-left: 4px solid #3498db;
            margin: 15px 0;
            padding: 15px;
            border-radius: 4px;
        }
        .plug-header {
            display: flex;
            justify-content: space-between;
            align-items: center;
            margin-bottom: 8px;
        }
        .plug-name {
            font-weight: 600;
            font-size: 1.1em;
            color: #2c3e50;
        }
        .plug-status {
            font-size: 0.9em;
            padding: 4px 12px;
            border-radius: 12px;
            font-weight: 500;
        }
        .status-running {
            background: #d4edda;
            color: #155724;
        }
        .status-stopped {
            background: #e2e3e5;
            color: #6c757d;
        }
        .plug-description {
            color: #666;
            font-size: 0.95em;
            margin-top: 8px;
        }
        .plug-id {
            color: #999;
            font-size: 0.85em;
            font-family: monospace;
        }
    </style>
</head>
<body>
    <h1>Available MCP Servers</h1>
    {{if .Plugs}}
    <ul>
        {{range .Plugs}}
        <li>
            <div class="plug-header">
                <div>
                    <div class="plug-name">{{.Name}}</div>
                    <div class="plug-id">{{.ID}}</div>
                </div>
                <span class="plug-status {{if eq .Status "Running"}}status-running{{else}}status-stopped{{end}}">
                    {{.Status}}
                </span>
            </div>
            {{if .Description}}
            <div class="plug-description">{{.Description}}</div>
            {{end}}
        </li>
        {{end}}
    </ul>
    {{else}}
    <p>No MCP servers configured.</p>
    {{end}}
</body>
</html>
`))

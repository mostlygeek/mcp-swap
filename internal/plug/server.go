package plug

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/mostlygeek/mcp-swap/internal/config"
	"golang.org/x/sync/errgroup"
)

//go:embed templates/*.html
var templatesFS embed.FS

// User represents a Tailscale user.
type User struct {
	ID         string // Tailscale user ID (unique identifier)
	LoginName  string // Tailscale LoginName
	Name       string // Display name (optional)
	ProfilePic string // Profile picture URL (optional)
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
//   - POST /mcp -> handleProxy (gateway mode)
//   - POST /m/{plugId} -> handleProxy (individual plug mode)
//   - DELETE /m/{plugId} -> handleStop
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

	// POST /mcp - gateway mode (aggregates all plugs)
	if path == "/mcp" && r.Method == http.MethodPost {
		s.handleProxy(w, r)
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
			s.handleProxy(w, r)
			return
		case http.MethodDelete:
			s.handleStop(plugID, w, r)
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
	user, _ := UserFromContext(r.Context())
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
		User  *User
		Plugs []plugData
	}{
		User:  user,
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

	// Sort plugs alphabetically by Name
	sort.Slice(data.Plugs, func(i, j int) bool {
		return data.Plugs[i].Name < data.Plugs[j].Name
	})

	// Render template
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := htmlTemplate.Execute(w, data); err != nil {
		slog.Error("Failed to execute template", "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// handleProxy delegates ALL POST requests to Manager.ServeHTTP.
// Manager extracts plugID from r.URL.Path to determine mode:
//   - /mcp -> gateway mode (aggregate all plugs)
//   - /m/{plugId} -> individual plug mode (route to specific plug)
//
// IMPORTANT: Validates Accept header for MCP Streamable HTTP.
// This identifies a valid Streamable HTTP MCP request.
// MCP Streamable HTTP requires BOTH content types to be present in Accept header.
// This check applies to BOTH /mcp and /m/{plugId} endpoints.
func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request) {
	acceptHdr := r.Header.Get("Accept")

	// MCP requests for Streamable HTTP require both of these content types to be present
	if !strings.Contains(acceptHdr, "application/json") || !strings.Contains(acceptHdr, "text/event-stream") {
		http.Error(w, "Invalid Accept header: MCP Streamable HTTP requires 'application/json' and 'text/event-stream'", http.StatusBadRequest)
		return
	}

	manager := s.getOrCreateManager(r)

	// Simply delegate - Manager handles path parsing
	manager.ServeHTTP(w, r)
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
var htmlTemplate = template.Must(template.ParseFS(templatesFS, "templates/list.html"))

package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/mostlygeek/mcp-swap/internal/config"
	"github.com/mostlygeek/mcp-swap/internal/plug"
	"tailscale.com/tsnet"
)

var (
	flagConfigPath = flag.String("config", "./config.yaml", "Path to config file")

	// set as flags as they are more convenient for debugging
	flagDebugAllRequests = flag.Bool("debug-all-requests", false, "capture and print all HTTP requests and responses")
	flagDebugTSNet       = flag.Bool("debug-tsnet", false, "enable tsnet.Server logging")
)

func main() {
	flag.Parse()

	// Load configuration
	cfg, err := config.LoadFromPath(*flagConfigPath)
	if err != nil {
		slog.Error("Failed to load configuration", "error", err, "path", *flagConfigPath)
		os.Exit(1)
	}

	// Set up logging based on config
	switch cfg.Log {
	case "debug":
		slog.SetLogLoggerLevel(slog.LevelDebug)
	case "info":
		slog.SetLogLoggerLevel(slog.LevelInfo)
	case "warn":
		slog.SetLogLoggerLevel(slog.LevelWarn)
	case "error":
		slog.SetLogLoggerLevel(slog.LevelError)
	default:
		slog.Warn("unknown log level, using info", "level", cfg.Log)
		slog.SetLogLoggerLevel(slog.LevelInfo)
	}

	slog.Info("Starting mcp-swap", "hostname", cfg.Hostname, "dir", cfg.Dir, "log", cfg.Log)

	// Create plug.Server
	plugServer := plug.NewServer(cfg)

	// Create tsnet.Server
	ts := &tsnet.Server{
		Hostname: cfg.Hostname,
		Dir:      cfg.Dir,
	}

	// Configure debug logging for tsnet if enabled
	if *flagDebugTSNet {
		ts.Logf = func(format string, args ...any) {
			cur := slog.SetLogLoggerLevel(slog.LevelDebug) // force debug if this option is on
			slog.Debug(fmt.Sprintf(format, args...))
			slog.SetLogLoggerLevel(cur)
		}
	}

	// Start tsnet
	st, err := ts.Up(context.Background())
	if err != nil {
		slog.Error("Failed to start tsnet server", "error", err)
		os.Exit(1)
	}

	// Listen on TLS :443
	tl, err := ts.ListenTLS("tcp", ":443")
	if err != nil {
		slog.Error("Failed to listen on tailnet", "error", err)
		os.Exit(1)
	}

	slog.Info("Listening on tailnet", "url", fmt.Sprintf("https://%s", strings.TrimSuffix(st.Self.DNSName, ".")))

	// Create CORS middleware (permissive)
	corsMiddleware := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Set permissive CORS headers
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "*")
			w.Header().Set("Access-Control-Expose-Headers", "*")
			w.Header().Set("Access-Control-Max-Age", "86400")

			// Handle preflight OPTIONS request
			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusNoContent)
				return
			}

			// Call next handler
			next.ServeHTTP(w, r)
		})
	}

	// Create authentication middleware
	authMiddleware := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Get LocalClient from tsnet
			lc, err := ts.LocalClient()
			if err != nil {
				slog.Error("Failed to get LocalClient", "error", err)
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}

			// Call WhoIs on request RemoteAddr
			whois, err := lc.WhoIs(r.Context(), r.RemoteAddr)
			if err != nil {
				slog.Warn("WhoIs failed", "error", err, "remoteAddr", r.RemoteAddr)
				http.Error(w, "Unauthorized", http.StatusForbidden)
				return
			}

			// Extract userID from UserProfile
			user := &plug.User{
				ID:         whois.UserProfile.ID.String(),
				LoginName:  whois.UserProfile.LoginName,
				Name:       whois.UserProfile.DisplayName,
				ProfilePic: whois.UserProfile.ProfilePicURL,
			}

			// Add user to request context
			ctx := plug.ContextWithUser(r.Context(), user)

			// Call next handler
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	// Create the final handler (optionally wrapped with debug middleware)
	// Handler chain (innermost to outermost):
	// plugServer -> authMiddleware -> corsMiddleware -> debugPrintRequest
	// This ensures CORS headers are added to all responses including auth failures
	var handler http.Handler = plugServer
	handler = authMiddleware(handler)
	handler = corsMiddleware(handler)

	if *flagDebugAllRequests {
		handler = debugPrintRequest(handler)
	}

	// Start HTTP server
	httpServer := &http.Server{
		Handler: handler,
	}

	go func() {
		if err := httpServer.Serve(tl); err != nil && err != http.ErrServerClosed {
			slog.Error("HTTP server error", "error", err)
		}
	}()

	// Signal handling for graceful shutdown
	exitChan := make(chan os.Signal, 1)
	signal.Notify(exitChan, os.Interrupt)
	<-exitChan

	slog.Info("Shutting down...")

	// Create context with timeout for shutdown
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Shutdown HTTP server
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Error("Error shutting down HTTP server", "error", err)
	}

	// Shutdown plug server (stops all plugs)
	if err := plugServer.Shutdown(shutdownCtx); err != nil {
		slog.Error("Error shutting down plug server", "error", err)
	}

	slog.Info("Shutdown complete")
}

// debugPrintRequest wraps an HTTP handler to print request and response details.
func debugPrintRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read and store the request body
		var requestBody []byte
		if r.Body != nil {
			requestBody, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewBuffer(requestBody)) // Restore body for downstream handlers
		}

		// Print request details
		fmt.Printf("[DEBUG REQUEST] %s %s %s\n", r.Method, r.URL.Path, r.Proto)
		fmt.Printf("[DEBUG REQUEST] Host: %s\n", r.Host)
		fmt.Printf("[DEBUG REQUEST] RemoteAddr: %s\n", r.RemoteAddr)
		fmt.Printf("[DEBUG REQUEST] User-Agent: %s\n", r.UserAgent())

		// Print query parameters
		if len(r.URL.Query()) > 0 {
			fmt.Printf("[DEBUG REQUEST] Query Parameters:\n")
			for name, values := range r.URL.Query() {
				for _, value := range values {
					fmt.Printf("[DEBUG REQUEST]   %s: %s\n", name, value)
				}
			}
		}

		// Print request headers
		fmt.Printf("[DEBUG REQUEST] Headers:\n")
		for name, values := range r.Header {
			for _, value := range values {
				fmt.Printf("[DEBUG REQUEST]   %s: %s\n", name, value)
			}
		}

		// Print request body if present
		if len(requestBody) > 0 {
			fmt.Printf("[DEBUG REQUEST] Body:\n%s\n", string(requestBody))
		} else {
			fmt.Printf("[DEBUG REQUEST] Body: (empty)\n")
		}

		fmt.Println("[DEBUG REQUEST] ---")

		// Create a custom ResponseWriter to capture status code and body
		rw := &responseWrapper{
			ResponseWriter: w,
			statusCode:     200, // Default status code
			body:           &bytes.Buffer{},
		}

		// Call the next handler
		next.ServeHTTP(rw, r)

		// Print response status code
		fmt.Printf("[DEBUG RESPONSE] Status: %d %s\n", rw.statusCode, http.StatusText(rw.statusCode))

		// Print response headers (captured from the original ResponseWriter)
		fmt.Printf("[DEBUG RESPONSE] Headers:\n")
		for name, values := range w.Header() {
			for _, value := range values {
				fmt.Printf("[DEBUG RESPONSE]   %s: %s\n", name, value)
			}
		}

		// Print response body
		responseBody := rw.body.Bytes()
		if len(responseBody) > 0 {
			fmt.Printf("[DEBUG RESPONSE] Body:\n%s\n", string(responseBody))
		} else {
			fmt.Printf("[DEBUG RESPONSE] Body: (empty)\n")
		}

		fmt.Println("[DEBUG RESPONSE] ---")
	})
}

type responseWrapper struct {
	http.ResponseWriter
	statusCode int
	body       *bytes.Buffer
}

func (rw *responseWrapper) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWrapper) Write(b []byte) (int, error) {
	// Capture the response body
	if rw.body != nil {
		rw.body.Write(b)
	}

	// Write to the original response writer
	return rw.ResponseWriter.Write(b)
}

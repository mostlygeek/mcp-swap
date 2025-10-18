package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"

	"github.com/mostlygeek/mcp-swap/internal/config"
	"github.com/mostlygeek/mcp-swap/internal/plug"
	"tailscale.com/tsnet"
)

var (
	flagHostname  = flag.String("hostname", "mcpplug", "Hostname on tailnet")
	flagDir       = flag.String("dir", "data", "Directory to store Tailscale state")
	flagLogLevel  = flag.String("log", "info", "Log level (debug | info | warn | error)")
	flagLocalPort = flag.Int("localport", -1, "use local port > 1024 to listen for requests on (for debugging)")

	flagDebugAllRequests = flag.Bool("debug-all-requests", false, "capture and print all HTTP requests and responses")
	flagDebugTSNet       = flag.Bool("debug-tsnet", false, "enable tsnet.Server logging")
)

func main() {

	flag.Parse()

	// Everything after "--" goes into cmd
	cmd := flag.Args()

	switch *flagLogLevel {
	case "debug":
		slog.SetLogLoggerLevel(slog.LevelDebug)
	case "info":
		slog.SetLogLoggerLevel(slog.LevelInfo)
	case "warn":
		slog.SetLogLoggerLevel(slog.LevelWarn)
	case "error":
		slog.SetLogLoggerLevel(slog.LevelError)
	default:
		slog.Error("unknown log level", slog.String("level", *flagLogLevel))
		os.Exit(1)
	}

	if len(cmd) == 0 {
		slog.Error("no command specified")
		os.Exit(1)
	}

	slog.Debug("command to execute", slog.Any("cmd", cmd))

	// Create a plug config from command line args
	plugCfg := &config.PlugConfig{
		ID:          "mcp-plug",
		Name:        "MCP Plug Example",
		Description: "Example MCP server running via mcp-plug",
		Cmd:         strings.Join(cmd, " "),
	}

	// Connect the plug
	mcpPlug, err := plug.New(plugCfg)
	if err != nil {
		slog.Error("error creating plug", slog.Any("error", err))
		os.Exit(1)
	}

	if err := mcpPlug.Connect(context.Background()); err != nil {
		slog.Error("error connecting to plug", slog.Any("error", err))
		os.Exit(1)
	} else {
		slog.Info("connected to plug", slog.Any("cmd", cmd))
	}
	defer mcpPlug.Close()

	// Add Listeners for HTTP and TLS
	var lns []net.Listener
	ts := &tsnet.Server{
		Hostname: *flagHostname,
		Dir:      *flagDir,
	}

	if *flagDebugTSNet {
		ts.Logf = func(format string, args ...any) {
			cur := slog.SetLogLoggerLevel(slog.LevelDebug) // force debug if this option is on
			slog.Debug(fmt.Sprintf(format, args...))
			slog.SetLogLoggerLevel(cur)
		}
	}

	st, err := ts.Up(context.Background())
	if err != nil {
		slog.Error("error starting tsnet server", slog.Any("error", err))
		os.Exit(1)
	}
	tl, err := ts.ListenTLS("tcp", ":443")
	if err != nil {
		slog.Error("error tailnet listening", slog.Any("error", err))
		os.Exit(1)
	} else {
		slog.Info(fmt.Sprintf("listening at: https://%s", strings.TrimSuffix(st.Self.DNSName, ".")))
		lns = append(lns, tl)
	}

	var simpleSrv http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Headers", "*")
		h.Set("Access-Control-Allow-Method", "GET, POST, OPTIONS")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		acceptHdr := r.Header.Get("Accept")

		// mcp requests for Streamable HTTP require both of these content types to be present
		if strings.Contains(acceptHdr, "application/json") && strings.Contains(acceptHdr, "text/event-stream") {
			mcpPlug.ServeHTTP(w, r)
			return
		}

		// handle default web page
		handleIndex(w, r)
	})

	if *flagDebugAllRequests {
		simpleSrv = debugPrintRequest(simpleSrv) // Wrap the server with debug
	}

	if *flagLocalPort > 1024 {
		ln, err := net.Listen("tcp", fmt.Sprintf("localhost:%d", *flagLocalPort))
		if err != nil {
			slog.Error("failed to listen on loopback", slog.Any("error", err))
			os.Exit(1)
		}
		slog.Info(fmt.Sprintf("listening on http://localhost:%d", *flagLocalPort))
		lns = append(lns, ln)
	}

	for _, ln := range lns {
		go func(l net.Listener) {
			httpServer := &http.Server{
				Handler: simpleSrv,
			}
			httpServer.Serve(l)
		}(ln)
	}

	// wait for exit signal
	exitChan := make(chan os.Signal, 1)
	signal.Notify(exitChan, os.Interrupt)
	<-exitChan

}

func handleIndex(w http.ResponseWriter, _ *http.Request) {
	// handle default web page
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "hello")
}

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

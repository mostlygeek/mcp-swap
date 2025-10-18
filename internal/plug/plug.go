package plug

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/billziss-gh/golib/shlex"
	"github.com/mostlygeek/mcp-swap/internal/config"
)

// PlugState represents the current state of a Plug.
type PlugState int

const (
	// PlugStateStopped indicates the plug is not running (initial state).
	PlugStateStopped PlugState = iota
	// PlugStateStarting indicates Connect() has been called and the process is starting.
	PlugStateStarting
	// PlugStateReady indicates the process is running and ready to handle requests.
	PlugStateReady
	// PlugStateStopping indicates Close() has been called and the plug is shutting down.
	PlugStateStopping
)

// String returns the string representation of PlugState.
func (s PlugState) String() string {
	switch s {
	case PlugStateStopped:
		return "stopped"
	case PlugStateStarting:
		return "starting"
	case PlugStateReady:
		return "ready"
	case PlugStateStopping:
		return "stopping"
	default:
		return "unknown"
	}
}

// Plug represents an MCP server process and handles JSON-RPC communication over stdio.
type Plug struct {
	l     sync.RWMutex // protects all fields
	state PlugState

	// Config metadata (immutable after creation)
	ID          string
	Name        string
	Description string

	cmdArgs []string
	env     []string

	cmd *exec.Cmd

	stdin  io.WriteCloser
	stdout io.ReadCloser

	stopContext context.CancelFunc

	// Message routing for JSON-RPC
	pendingRequests map[any]chan []byte
	requestsMu      sync.Mutex

	// TTL management
	ttlDuration time.Duration // from cfg.TTL (resolved at config load time)
	ttlTimer    *time.Timer   // nil when no TTL active
}

type jsonRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// SanitizeCommand parses a command string into arguments using shell-like parsing.
// It strips comment lines (starting with #) and handles line continuations with backslash.
// Returns an error if the command is empty after parsing.
func SanitizeCommand(cmdStr string) ([]string, error) {
	var cleanedLines []string
	for _, line := range strings.Split(cmdStr, "\n") {
		trimmed := strings.TrimSpace(line)
		// Skip comment lines
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Handle trailing backslashes by replacing with space
		if strings.HasSuffix(trimmed, "\\") {
			cleanedLines = append(cleanedLines, strings.TrimSuffix(trimmed, "\\")+" ")
		} else {
			cleanedLines = append(cleanedLines, trimmed)
		}
	}

	// put it back together
	cmdStr = strings.Join(cleanedLines, " ")

	// Split the command into arguments
	var args []string
	if runtime.GOOS == "windows" {
		args = shlex.Windows.Split(cmdStr)
	} else {
		args = shlex.Posix.Split(cmdStr)
	}

	// Ensure the command is not empty
	if len(args) == 0 {
		return nil, fmt.Errorf("empty command")
	}

	return args, nil
}

// New creates a new Plug instance from the given configuration.
// The Plug is initially in PlugStateStopped state.
func New(cfg *config.PlugConfig) (*Plug, error) {
	// Parse command into args
	cmdArgs, err := SanitizeCommand(cfg.Cmd)
	if err != nil {
		return nil, fmt.Errorf("failed to parse command for plug %q: %w", cfg.ID, err)
	}

	ttlDuration := time.Duration(0)
	if cfg.TTL > 0 {
		ttlDuration = time.Duration(cfg.TTL) * time.Second
	}

	return &Plug{
		state:           PlugStateStopped,
		ID:              cfg.ID,
		Name:            cfg.Name,
		Description:     cfg.Description,
		cmdArgs:         cmdArgs,
		env:             []string{},
		pendingRequests: make(map[interface{}]chan []byte),
		ttlDuration:     ttlDuration,
	}, nil
}

// State returns the current state of the plug.
func (p *Plug) State() PlugState {
	p.l.RLock()
	defer p.l.RUnlock()
	return p.state
}

// IsReady returns true if the plug is in the ready state.
func (p *Plug) IsReady() bool {
	return p.State() == PlugStateReady
}

// Connect starts the MCP server process and initializes communication pipes.
// It is NOT safe to call concurrently - caller must serialize calls.
func (p *Plug) Connect(ctx context.Context) error {
	p.l.Lock()
	defer p.l.Unlock()

	// Check current state
	switch p.state {
	case PlugStateReady:
		// Already connected, idempotent
		return nil
	case PlugStateStarting:
		return errors.New("plug is already starting")
	case PlugStateStopping:
		return errors.New("plug is stopping")
	}

	// Transition: Stopped -> Starting
	p.state = PlugStateStarting

	cmdContext, stopContext := context.WithCancel(ctx)
	p.stopContext = stopContext

	p.cmd = exec.CommandContext(cmdContext, p.cmdArgs[0], p.cmdArgs[1:]...)
	p.cmd.Env = append(p.cmd.Env, p.env...)
	p.cmd.WaitDelay = time.Second * 3

	// Set up pipes for stdin and stdout
	stdin, err := p.cmd.StdinPipe()
	if err != nil {
		p.state = PlugStateStopped
		return err
	}
	p.stdin = stdin

	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		p.state = PlugStateStopped
		return err
	}
	p.stdout = stdout

	// Set up stderr pipe and log to slog
	stderr, err := p.cmd.StderrPipe()
	if err != nil {
		p.state = PlugStateStopped
		return err
	}

	// Start goroutine to read stderr and log it
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			slog.Info(fmt.Sprintf("mcp[%s]: %s", p.ID, scanner.Text()))
		}
	}()

	if err := p.cmd.Start(); err != nil {
		p.state = PlugStateStopped
		return err
	}

	// Transition: Starting -> Ready
	p.state = PlugStateReady

	// Start message router for JSON-RPC responses
	go p.routeMessages()

	// Start TTL timer if configured
	if p.ttlDuration > 0 {
		p.ttlTimer = time.AfterFunc(p.ttlDuration, func() {
			slog.Info("TTL expired, stopping plug", "id", p.ID)
			p.Close()
		})
	}

	return nil
}

// ResetTTL resets the TTL timer to extend the idle timeout.
// Only resets if the plug is in the Ready state and TTL is configured.
func (p *Plug) ResetTTL() {
	p.l.Lock()
	defer p.l.Unlock()

	if p.state != PlugStateReady || p.ttlDuration == 0 {
		return
	}

	// Cancel old timer and create new one
	if p.ttlTimer != nil {
		p.ttlTimer.Stop()
	}

	p.ttlTimer = time.AfterFunc(p.ttlDuration, func() {
		slog.Info("TTL expired, stopping plug", "id", p.ID)
		p.Close()
	})
}

// routeMessages reads from stdout and routes JSON-RPC responses to waiting requests.
func (p *Plug) routeMessages() {
	scanner := bufio.NewScanner(p.stdout)
	for scanner.Scan() {
		line := scanner.Bytes()
		slog.Debug("MCP response", "body", line)

		// Parse the JSON-RPC message to get the ID
		var msg jsonRPCMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			slog.Error("Failed to parse JSON-RPC message", "error", err, "line", string(line))
			continue
		}

		// If this is a response (has an ID), route it to the waiting request
		if msg.ID != nil {
			p.requestsMu.Lock()
			ch, exists := p.pendingRequests[msg.ID]
			if exists {
				delete(p.pendingRequests, msg.ID)
				p.requestsMu.Unlock()

				// Send the full line to the waiting request
				select {
				case ch <- line:
				default:
					slog.Error("Failed to send response to waiting request", "id", msg.ID)
				}
			} else {
				p.requestsMu.Unlock()
				slog.Warn("Received response for unknown request ID", "id", msg.ID)
			}
		} else {
			// This is a notification (no ID) - log it
			slog.Debug("Received JSON-RPC notification", "method", msg.Method)
		}
	}

	if err := scanner.Err(); err != nil {
		slog.Error("Error reading from MCP server stdout", "error", err)
	}
}

// ServeHTTP handles HTTP requests by proxying them as JSON-RPC messages to the MCP server.
func (p *Plug) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Check state before processing
	if !p.IsReady() {
		http.Error(w, "MCP server not ready", http.StatusServiceUnavailable)
		return
	}

	p.l.RLock()
	if p.stdin == nil {
		p.l.RUnlock()
		http.Error(w, "MCP server pipes not available", http.StatusInternalServerError)
		return
	}
	p.l.RUnlock()

	// Read the request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	slog.Debug("MCP request", "body", string(body))

	// Parse the request to extract the JSON-RPC ID
	var reqMsg jsonRPCMessage
	if err := json.Unmarshal(body, &reqMsg); err != nil {
		http.Error(w, "Invalid JSON-RPC request", http.StatusBadRequest)
		return
	}

	// Check if this is a notification (no ID) - notifications don't expect responses
	isNotification := reqMsg.ID == nil

	var responseCh chan []byte
	if !isNotification {
		// Create a response channel for this request
		responseCh = make(chan []byte, 1)

		// Register this request ID with our router
		p.requestsMu.Lock()
		p.pendingRequests[reqMsg.ID] = responseCh
		p.requestsMu.Unlock()

		// Clean up if we don't get a response
		defer func() {
			p.requestsMu.Lock()
			delete(p.pendingRequests, reqMsg.ID)
			p.requestsMu.Unlock()
		}()
	}

	// Write the request to the MCP server's stdin
	// MCP protocol uses JSON-RPC 2.0 over stdio with newline-delimited messages
	p.l.RLock()
	_, err = p.stdin.Write(body)
	if err != nil {
		p.l.RUnlock()
		http.Error(w, "Failed to write to MCP server", http.StatusInternalServerError)
		return
	}

	// Ensure message ends with newline for MCP protocol
	if len(body) == 0 || body[len(body)-1] != '\n' {
		_, err = p.stdin.Write([]byte("\n"))
		if err != nil {
			p.l.RUnlock()
			http.Error(w, "Failed to write newline to MCP server", http.StatusInternalServerError)
			return
		}
	}
	p.l.RUnlock()

	// Notifications don't get responses - return success immediately
	if isNotification {
		w.WriteHeader(http.StatusNoContent)
		// Reset TTL after successful request
		p.ResetTTL()
		return
	}

	// Wait for response with 5 second timeout
	select {
	case response := <-responseCh:
		w.Header().Set("Content-Type", "application/json")
		w.Write(response)
		// Reset TTL after successful request
		p.ResetTTL()
	case <-time.After(5 * time.Second):
		slog.Error("Timeout reading from MCP server", "id", reqMsg.ID)
		http.Error(w, "MCP server response timeout", http.StatusGatewayTimeout)
		return
	}
}

// Close stops the MCP server process and cleans up resources.
// It is idempotent and thread-safe.
func (p *Plug) Close() {
	p.l.Lock()
	defer p.l.Unlock()

	// Check current state
	switch p.state {
	case PlugStateStopped:
		// Already stopped, idempotent
		return
	case PlugStateStopping:
		// Already stopping, idempotent
		return
	}

	// Transition to Stopping
	p.state = PlugStateStopping

	// Cancel TTL timer if active
	if p.ttlTimer != nil {
		p.ttlTimer.Stop()
		p.ttlTimer = nil
	}

	// Stop the process
	if p.stopContext != nil {
		p.stopContext()
	}

	// Transition to Stopped
	p.state = PlugStateStopped
}

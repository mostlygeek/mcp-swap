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

	// Synchronous request/response handling for stdio MCP servers
	// stdio MCP servers process one request at a time: write to stdin, read from stdout
	reqRespMu sync.Mutex // serializes the entire request/response cycle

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
		state:       PlugStateStopped,
		ID:          cfg.ID,
		Name:        cfg.Name,
		Description: cfg.Description,
		cmdArgs:     cmdArgs,
		env:         []string{},
		ttlDuration: ttlDuration,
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

	slog.Debug("Connect called", "plug", p.ID, "state", p.state)

	// Check current state
	switch p.state {
	case PlugStateReady:
		// Already connected, idempotent
		slog.Debug("Plug already connected", "plug", p.ID)
		return nil
	case PlugStateStarting:
		return errors.New("plug is already starting")
	case PlugStateStopping:
		return errors.New("plug is stopping")
	}

	// Transition: Stopped -> Starting
	p.state = PlugStateStarting
	slog.Info("Starting plug process", "plug", p.ID, "cmd", p.cmdArgs)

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

	// Monitor process exit in background
	go func() {
		err := p.cmd.Wait()
		p.l.Lock()
		defer p.l.Unlock()

		if err != nil {
			slog.Error("MCP server process exited with error", "plug", p.ID, "error", err)
		} else {
			slog.Info("MCP server process exited cleanly", "plug", p.ID)
		}

		// Transition to stopped state
		p.state = PlugStateStopped

		// Clean up pipes
		if p.stdin != nil {
			p.stdin.Close()
			p.stdin = nil
		}
		if p.stdout != nil {
			p.stdout.Close()
			p.stdout = nil
		}

		// Cancel TTL timer if active
		if p.ttlTimer != nil {
			p.ttlTimer.Stop()
			p.ttlTimer = nil
		}
	}()

	// Transition: Starting -> Ready
	p.state = PlugStateReady
	slog.Info("Plug process ready", "plug", p.ID)

	// Start TTL timer if configured
	if p.ttlDuration > 0 {
		slog.Debug("Starting TTL timer", "plug", p.ID, "duration", p.ttlDuration)
		p.ttlTimer = time.AfterFunc(p.ttlDuration, func() {
			slog.Info("TTL expired, stopping plug", "plug", p.ID)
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

	slog.Debug("Resetting TTL timer", "plug", p.ID, "duration", p.ttlDuration)

	// Cancel old timer and create new one
	if p.ttlTimer != nil {
		p.ttlTimer.Stop()
	}

	p.ttlTimer = time.AfterFunc(p.ttlDuration, func() {
		slog.Info("TTL expired, stopping plug", "plug", p.ID)
		p.Close()
	})
}

// readResponse reads a single JSON-RPC response from stdout synchronously.
// This must be called while holding reqRespMu.
func (p *Plug) readResponse() ([]byte, error) {
	scanner := bufio.NewScanner(p.stdout)
	if scanner.Scan() {
		line := scanner.Bytes()
		slog.Debug("MCP response", "body", string(line))
		// Make a copy since scanner.Bytes() buffer will be reused
		result := make([]byte, len(line))
		copy(result, line)
		return result, nil
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading from MCP server stdout: %w", err)
	}

	return nil, io.EOF
}

// ServeHTTP handles HTTP requests by proxying them as JSON-RPC messages to the MCP server.
// Stdio MCP servers are synchronous: one request written to stdin, one response read from stdout.
func (p *Plug) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Check state before processing
	if !p.IsReady() {
		slog.Warn("Request received but plug not ready", "plug", p.ID, "state", p.State())
		http.Error(w, "MCP server not ready", http.StatusServiceUnavailable)
		return
	}

	// Read the request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		slog.Error("Failed to read request body", "plug", p.ID, "error", err)
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	slog.Debug("MCP request", "body", string(body))

	// Parse the request to extract the JSON-RPC ID
	var reqMsg jsonRPCMessage
	if err := json.Unmarshal(body, &reqMsg); err != nil {
		slog.Error("Invalid JSON-RPC request", "plug", p.ID, "error", err)
		http.Error(w, "Invalid JSON-RPC request", http.StatusBadRequest)
		return
	}

	// Check if this is a notification (no ID) - notifications don't expect responses
	isNotification := reqMsg.ID == nil

	if isNotification {
		slog.Debug("Handling JSON-RPC notification", "plug", p.ID, "method", reqMsg.Method)
	} else {
		slog.Debug("Handling JSON-RPC request", "plug", p.ID, "method", reqMsg.Method, "id", reqMsg.ID)
	}

	// Serialize the entire request/response cycle
	// This ensures stdio MCP servers only handle one request at a time
	p.reqRespMu.Lock()
	defer p.reqRespMu.Unlock()

	// Verify stdin is still available after acquiring lock
	p.l.RLock()
	if p.stdin == nil || p.stdout == nil {
		p.l.RUnlock()
		slog.Error("MCP server pipes not available", "plug", p.ID)
		http.Error(w, "MCP server pipes not available", http.StatusInternalServerError)
		return
	}
	stdin := p.stdin
	p.l.RUnlock()

	// Write the request to the MCP server's stdin
	// MCP protocol uses JSON-RPC 2.0 over stdio with newline-delimited messages
	_, err = stdin.Write(body)
	if err != nil {
		slog.Error("Error writing to MCP server stdin", "plug", p.ID, "error", err)
		http.Error(w, "Failed to write to MCP server", http.StatusInternalServerError)
		return
	}

	// Ensure message ends with newline for MCP protocol
	if len(body) == 0 || body[len(body)-1] != '\n' {
		_, err = stdin.Write([]byte("\n"))
		if err != nil {
			slog.Error("Failed to write newline to MCP server", "plug", p.ID, "error", err)
			http.Error(w, "Failed to write newline to MCP server", http.StatusInternalServerError)
			return
		}
	}

	slog.Debug("Request written to MCP server stdin", "plug", p.ID)

	// Notifications don't get responses - return success immediately
	if isNotification {
		slog.Debug("Notification sent successfully", "plug", p.ID, "method", reqMsg.Method)
		w.WriteHeader(http.StatusNoContent)
		// Reset TTL after successful request
		p.ResetTTL()
		return
	}

	// Read the synchronous response with timeout
	type result struct {
		data []byte
		err  error
	}
	resultCh := make(chan result, 1)

	go func() {
		data, err := p.readResponse()
		resultCh <- result{data: data, err: err}
	}()

	select {
	case res := <-resultCh:
		if res.err != nil {
			slog.Error("Error reading from MCP server", "plug", p.ID, "error", res.err, "id", reqMsg.ID)
			http.Error(w, "Failed to read MCP server response", http.StatusInternalServerError)
			return
		}
		slog.Debug("Response received from MCP server", "plug", p.ID, "id", reqMsg.ID)
		w.Header().Set("Content-Type", "application/json")
		w.Write(res.data)
		// Reset TTL after successful request
		p.ResetTTL()
	case <-time.After(5 * time.Second):
		slog.Error("Timeout reading from MCP server", "plug", p.ID, "id", reqMsg.ID)
		http.Error(w, "MCP server response timeout", http.StatusGatewayTimeout)
		return
	}
}

// Close stops the MCP server process and cleans up resources.
// It is idempotent and thread-safe.
func (p *Plug) Close() {
	p.l.Lock()
	defer p.l.Unlock()

	slog.Debug("Close() called", "plug", p.ID, "state", p.state)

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
		slog.Debug("Cancelling context to stop process", "plug", p.ID)
		p.stopContext()
	}

	// Transition to Stopped
	p.state = PlugStateStopped
}

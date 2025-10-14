package plug

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"sync"
	"time"
)

type Plug struct {
	l sync.Mutex

	cmdArgs []string
	env     []string

	cmd *exec.Cmd

	stdin  io.WriteCloser
	stdout io.ReadCloser

	stderrLogger func(string)

	stopContext context.CancelFunc

	// Message routing for JSON-RPC
	pendingRequests map[any]chan []byte
	requestsMu      sync.Mutex
}

type jsonRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// New creates a new plug
func New(args []string, env []string, stderrLogger func(string)) *Plug {
	return &Plug{
		cmdArgs:         args,
		env:             env,
		stderrLogger:    stderrLogger,
		pendingRequests: make(map[interface{}]chan []byte),
	}
}

func (p *Plug) Connect(ctx context.Context) error {
	// no op
	if p.cmd != nil {
		return nil
	}

	cmdContext, stopContext := context.WithCancel(ctx)
	p.stopContext = stopContext

	p.cmd = exec.CommandContext(cmdContext, p.cmdArgs[0], p.cmdArgs[1:]...)
	p.cmd.Env = append(p.cmd.Env, p.env...)
	//p.cmd.Cancel = func() error { return nil } /* TODO: implement cancellation handler */
	p.cmd.WaitDelay = time.Second * 3

	// Set up pipes for stdin and stdout
	stdin, err := p.cmd.StdinPipe()
	if err != nil {
		return err
	}
	p.stdin = stdin

	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		return err
	}
	p.stdout = stdout

	// Set up stderr pipe if logger is provided
	if p.stderrLogger != nil {
		stderr, err := p.cmd.StderrPipe()
		if err != nil {
			return err
		}

		// Start goroutine to read stderr and log it
		go func() {
			scanner := bufio.NewScanner(stderr)
			for scanner.Scan() {
				p.stderrLogger(scanner.Text())
			}
		}()
	}

	if err := p.cmd.Start(); err != nil {
		return err
	}

	// Start message router for JSON-RPC responses
	go p.routeMessages()

	return nil
}

// routeMessages reads from stdout and routes JSON-RPC responses to waiting requests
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

func (p *Plug) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.cmd == nil || p.cmd.Process == nil {
		http.Error(w, "MCP server not connected", http.StatusServiceUnavailable)
		return
	}

	if p.stdin == nil {
		http.Error(w, "MCP server pipes not available", http.StatusInternalServerError)
		return
	}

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
	p.l.Lock()
	_, err = p.stdin.Write(body)
	if err != nil {
		p.l.Unlock()
		http.Error(w, "Failed to write to MCP server", http.StatusInternalServerError)
		return
	}

	// Ensure message ends with newline for MCP protocol
	if len(body) == 0 || body[len(body)-1] != '\n' {
		_, err = p.stdin.Write([]byte("\n"))
		if err != nil {
			p.l.Unlock()
			http.Error(w, "Failed to write newline to MCP server", http.StatusInternalServerError)
			return
		}
	}
	p.l.Unlock()

	// Notifications don't get responses - return success immediately
	if isNotification {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Wait for response with 5 second timeout
	select {
	case response := <-responseCh:
		w.Header().Set("Content-Type", "application/json")
		w.Write(response)
	case <-time.After(5 * time.Second):
		slog.Error("Timeout reading from MCP server", "id", reqMsg.ID)
		http.Error(w, "MCP server response timeout", http.StatusGatewayTimeout)
		return
	}
}

func (p *Plug) Close() {
	if p.stopContext != nil {
		p.stopContext()
	}
}

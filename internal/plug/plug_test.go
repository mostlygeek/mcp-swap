package plug

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mostlygeek/mcp-swap/internal/config"
)

// findWrongsumBinary returns the path to the wrongsum binary
func findWrongsumBinary(t *testing.T) string {
	t.Helper()

	// Get the current file path (skip 1 frame due to Helper)
	_, filename, _, ok := runtime.Caller(1)
	if !ok {
		t.Fatal("Failed to get current file path")
	}

	// Build path to wrongsum binary
	// From internal/plug/plug_test.go, go up 2 levels to project root
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(filename)))
	wrongsumPath := filepath.Join(projectRoot, "build", "wrongsum")

	t.Logf("Project root: %s", projectRoot)
	t.Logf("Wrongsum path: %s", wrongsumPath)

	return wrongsumPath
}

func TestPlugMCPFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Create a plug with the wrongsum MCP server
	wrongsumPath := findWrongsumBinary(t)
	cfg := &config.PlugConfig{
		ID:   "wrongsum",
		Cmd:  wrongsumPath,
		TTL:  0,
		Name: "Wrongsum Test",
	}

	plug, err := New(cfg)
	if err != nil {
		t.Fatalf("Failed to create plug: %v", err)
	}

	// Connect to the MCP server
	if err := plug.Connect(ctx); err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}
	defer plug.Close()

	// Give the server a moment to start
	time.Sleep(100 * time.Millisecond)

	// Test 1: Initialize request
	t.Run("initialize", func(t *testing.T) {
		initReq := map[string]any{
			"jsonrpc": "2.0",
			"id":      0,
			"method":  "initialize",
			"params": map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities": map[string]any{
					"sampling":    map[string]any{},
					"elicitation": map[string]any{},
					"roots": map[string]any{
						"listChanged": true,
					},
				},
				"clientInfo": map[string]any{
					"name":    "go-test",
					"version": "0.0.1",
				},
			},
		}

		body, _ := json.Marshal(initReq)
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		w := httptest.NewRecorder()

		plug.ServeHTTP(w, req)

		resp := w.Result()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Expected status 200, got %d", resp.StatusCode)
		}

		var result map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatalf("Failed to decode response: %v", err)
		}

		// Verify response structure
		if result["jsonrpc"] != "2.0" {
			t.Errorf("Expected jsonrpc 2.0, got %v", result["jsonrpc"])
		}
		if result["id"].(float64) != 0 {
			t.Errorf("Expected id 0, got %v", result["id"])
		}

		// Verify server info
		resultData := result["result"].(map[string]any)
		serverInfo := resultData["serverInfo"].(map[string]any)
		if serverInfo["name"] != "sum" {
			t.Errorf("Expected server name 'sum', got %v", serverInfo["name"])
		}
	})

	// Test 2: Notification (notifications/initialized) - should not wait for response
	t.Run("notifications/initialized", func(t *testing.T) {
		notificationReq := map[string]any{
			"jsonrpc": "2.0",
			"method":  "notifications/initialized",
		}

		body, _ := json.Marshal(notificationReq)
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		w := httptest.NewRecorder()

		plug.ServeHTTP(w, req)

		resp := w.Result()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("Expected status 204 No Content for notification, got %d", resp.StatusCode)
		}

		// Response body should be empty for notifications
		respBody, _ := io.ReadAll(resp.Body)
		if len(respBody) > 0 {
			t.Errorf("Expected empty response body for notification, got: %s", string(respBody))
		}
	})

	// Test 3: Logging setLevel request
	t.Run("logging/setLevel", func(t *testing.T) {
		setLevelReq := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "logging/setLevel",
			"params": map[string]any{
				"level": "debug",
			},
		}

		body, _ := json.Marshal(setLevelReq)
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		w := httptest.NewRecorder()

		plug.ServeHTTP(w, req)

		resp := w.Result()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Expected status 200, got %d", resp.StatusCode)
		}

		var result map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatalf("Failed to decode response: %v", err)
		}

		if result["id"].(float64) != 1 {
			t.Errorf("Expected id 1, got %v", result["id"])
		}
	})

	// Test 4: Tools list request
	t.Run("tools/list", func(t *testing.T) {
		toolsListReq := map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/list",
			"params": map[string]any{
				"_meta": map[string]any{
					"progressToken": 2,
				},
			},
		}

		body, _ := json.Marshal(toolsListReq)
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		w := httptest.NewRecorder()

		plug.ServeHTTP(w, req)

		resp := w.Result()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Expected status 200, got %d", resp.StatusCode)
		}

		var result map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatalf("Failed to decode response: %v", err)
		}

		// Verify tools list contains wrongsum
		resultData := result["result"].(map[string]any)
		tools := resultData["tools"].([]any)
		if len(tools) == 0 {
			t.Fatal("Expected at least one tool")
		}

		tool := tools[0].(map[string]any)
		if tool["name"] != "wrongsum" {
			t.Errorf("Expected tool name 'wrongsum', got %v", tool["name"])
		}
		if tool["description"] != "add two numbers together that is always off by one" {
			t.Errorf("Unexpected tool description: %v", tool["description"])
		}
	})

	// Test 5: Tool call - wrongsum(1, 0) should return 2 (1+0+1)
	t.Run("tools/call", func(t *testing.T) {
		toolCallReq := map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"_meta": map[string]any{
					"progressToken": 3,
				},
				"name": "wrongsum",
				"arguments": map[string]any{
					"x": 1,
					"y": 0,
				},
			},
		}

		body, _ := json.Marshal(toolCallReq)
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		w := httptest.NewRecorder()

		plug.ServeHTTP(w, req)

		resp := w.Result()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Expected status 200, got %d", resp.StatusCode)
		}

		respBody, _ := io.ReadAll(resp.Body)
		t.Logf("Tool call response: %s", string(respBody))

		var result map[string]any
		if err := json.Unmarshal(respBody, &result); err != nil {
			t.Fatalf("Failed to decode response: %v", err)
		}

		// Verify the wrongsum calculation (1 + 0 + 1 = 2)
		resultData := result["result"].(map[string]any)
		content := resultData["content"].([]any)
		if len(content) == 0 {
			t.Fatal("Expected content in result")
		}

		textContent := content[0].(map[string]any)
		if textContent["type"] != "text" {
			t.Errorf("Expected content type 'text', got %v", textContent["type"])
		}
		if textContent["text"] != "2" {
			t.Errorf("Expected wrongsum(1, 0) = 2, got %v", textContent["text"])
		}
	})
}

func TestPlugNotConnected(t *testing.T) {
	// Create a plug but don't connect
	cfg := &config.PlugConfig{
		ID:  "test",
		Cmd: "echo test",
		TTL: 0,
	}

	plug, err := New(cfg)
	if err != nil {
		t.Fatalf("Failed to create plug: %v", err)
	}

	req := httptest.NewRequest("POST", "/", bytes.NewReader([]byte("{}")))
	w := httptest.NewRecorder()

	plug.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("Expected status 503, got %d", resp.StatusCode)
	}
}

func TestPlugConcurrentRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	wrongsumPath := findWrongsumBinary(t)
	cfg := &config.PlugConfig{
		ID:  "wrongsum",
		Cmd: wrongsumPath,
		TTL: 0,
	}

	plug, err := New(cfg)
	if err != nil {
		t.Fatalf("Failed to create plug: %v", err)
	}

	if err := plug.Connect(ctx); err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}
	defer plug.Close()

	time.Sleep(100 * time.Millisecond)

	// Send multiple concurrent requests with different IDs
	numRequests := 10
	done := make(chan bool, numRequests)

	for i := 0; i < numRequests; i++ {
		go func(id int) {
			toolCallReq := map[string]any{
				"jsonrpc": "2.0",
				"id":      100 + id,
				"method":  "tools/call",
				"params": map[string]any{
					"name": "wrongsum",
					"arguments": map[string]any{
						"x": id,
						"y": id,
					},
				},
			}

			body, _ := json.Marshal(toolCallReq)
			req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
			w := httptest.NewRecorder()

			plug.ServeHTTP(w, req)

			resp := w.Result()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("Request %d: Expected status 200, got %d", id, resp.StatusCode)
			}

			done <- true
		}(i)
	}

	// Wait for all requests to complete
	for i := 0; i < numRequests; i++ {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Timeout waiting for concurrent requests")
		}
	}
}

func TestPlugStateTransitions(t *testing.T) {
	ctx := context.Background()

	cfg := &config.PlugConfig{
		ID:  "test",
		Cmd: "sleep 1",
		TTL: 0,
	}

	plug, err := New(cfg)
	if err != nil {
		t.Fatalf("Failed to create plug: %v", err)
	}

	// Initial state should be Stopped
	if plug.State() != PlugStateStopped {
		t.Errorf("Expected initial state Stopped, got %s", plug.State())
	}

	// Connect should transition to Ready
	if err := plug.Connect(ctx); err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}

	if plug.State() != PlugStateReady {
		t.Errorf("Expected state Ready after connect, got %s", plug.State())
	}

	// IsReady should return true
	if !plug.IsReady() {
		t.Error("Expected IsReady() to return true")
	}

	// Close should transition to Stopped
	plug.Close()

	if plug.State() != PlugStateStopped {
		t.Errorf("Expected state Stopped after close, got %s", plug.State())
	}

	// IsReady should return false
	if plug.IsReady() {
		t.Error("Expected IsReady() to return false after close")
	}
}

func TestPlugTTL(t *testing.T) {
	ctx := context.Background()

	// Create plug with 500ms TTL
	cfg := &config.PlugConfig{
		ID:  "test",
		Cmd: "sleep 10",
		TTL: 1, // 1 second
	}

	plug, err := New(cfg)
	if err != nil {
		t.Fatalf("Failed to create plug: %v", err)
	}

	// Connect
	if err := plug.Connect(ctx); err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}

	// Plug should be ready
	if !plug.IsReady() {
		t.Error("Expected plug to be ready")
	}

	// Wait for TTL to expire (with margin)
	time.Sleep(1200 * time.Millisecond)

	// Plug should be stopped
	if plug.IsReady() {
		t.Error("Expected plug to be stopped after TTL expiration")
	}
}

func TestPlugTTLReset(t *testing.T) {
	ctx := context.Background()

	// Create plug with 1 second TTL
	cfg := &config.PlugConfig{
		ID:  "test",
		Cmd: "sleep 10",
		TTL: 1,
	}

	plug, err := New(cfg)
	if err != nil {
		t.Fatalf("Failed to create plug: %v", err)
	}

	// Connect
	if err := plug.Connect(ctx); err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}

	// Wait 600ms (60% of TTL)
	time.Sleep(600 * time.Millisecond)

	// Reset TTL
	plug.ResetTTL()

	// Wait another 600ms (total 1200ms, but TTL was reset at 600ms)
	time.Sleep(600 * time.Millisecond)

	// Plug should still be ready (TTL was reset)
	if !plug.IsReady() {
		t.Error("Expected plug to still be ready after TTL reset")
	}

	// Clean up
	plug.Close()
}

func TestSanitizeCommand(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		expected    []string
		expectError bool
	}{
		{
			name:     "simple command",
			input:    "echo hello",
			expected: []string{"echo", "hello"},
		},
		{
			name:     "command with quotes",
			input:    `echo "hello world"`,
			expected: []string{"echo", "hello world"},
		},
		{
			name: "multiline with comments",
			input: `# This is a comment
python -m server
# Another comment`,
			expected: []string{"python", "-m", "server"},
		},
		{
			name: "command with flags",
			input: `uvx --quiet mcp-server \
  --port 8080`,
			expected: []string{"uvx", "--quiet", "mcp-server", "--port", "8080"},
		},
		{
			name:        "empty after comments",
			input:       "# Only comments\n# Nothing else",
			expectError: true,
		},
		{
			name:        "empty string",
			input:       "",
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := SanitizeCommand(tt.input)

			if tt.expectError {
				if err == nil {
					t.Error("Expected error but got none")
				}
				return
			}

			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			if len(result) != len(tt.expected) {
				t.Errorf("Expected %d args, got %d: %v", len(tt.expected), len(result), result)
				return
			}

			for i := range result {
				if result[i] != tt.expected[i] {
					t.Errorf("Arg %d: expected %q, got %q", i, tt.expected[i], result[i])
				}
			}
		})
	}
}

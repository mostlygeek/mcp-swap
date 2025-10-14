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
)

// findWrongsumBinary returns the path to the wrongsum binary
func findWrongsumBinary(t *testing.T) string {
	t.Helper()

	// Get the current file path
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("Failed to get current file path")
	}

	// Build path to wrongsum binary
	projectRoot := filepath.Dir(filepath.Dir(filename))
	wrongsumPath := filepath.Join(projectRoot, "build", "wrongsum")

	return wrongsumPath
}

func TestPlugMCPFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Create a plug with the wrongsum MCP server
	wrongsumPath := findWrongsumBinary(t)
	plug := New([]string{wrongsumPath}, nil, func(msg string) {
		t.Logf("stderr: %s", msg)
	})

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
	plug := New([]string{"echo"}, nil, nil)

	req := httptest.NewRequest("POST", "/", bytes.NewReader([]byte("{}")))
	w := httptest.NewRecorder()

	plug.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("Expected status 503, got %d", resp.StatusCode)
	}
}

func TestPlugTimeout(t *testing.T) {
	t.Skip("Skipping timeout test - requires a non-responsive MCP server to test properly")
	// Note: The MCP server responds even to unknown methods with an error response,
	// so we can't easily trigger a timeout without a specially crafted test server.
	// This test would be better suited as an integration test with a mock server
	// that doesn't respond.
}

func TestPlugConcurrentRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	wrongsumPath := findWrongsumBinary(t)
	plug := New([]string{wrongsumPath}, nil, nil)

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

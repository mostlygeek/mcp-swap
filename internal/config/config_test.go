package config

import (
	"strings"
	"testing"
)

func TestLoadFromReader_ValidConfig(t *testing.T) {
	yaml := `
hostname: testhost
dir: testdir
log: debug
ttl: 300
plugs:
  test1:
    cmd: echo test
    name: Test Server
    description: A test server
    ttl: 600
  test2:
    cmd: |
      # This is a comment
      cat file.txt # inline comment
    ttl: -1
`

	cfg, err := LoadFromReader(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("LoadFromReader failed: %v", err)
	}

	if cfg.Hostname != "testhost" {
		t.Errorf("Expected hostname 'testhost', got %q", cfg.Hostname)
	}
	if cfg.Dir != "testdir" {
		t.Errorf("Expected dir 'testdir', got %q", cfg.Dir)
	}
	if cfg.Log != "debug" {
		t.Errorf("Expected log 'debug', got %q", cfg.Log)
	}
	if cfg.TTL != 300 {
		t.Errorf("Expected TTL 300, got %d", cfg.TTL)
	}

	if len(cfg.Plugs) != 2 {
		t.Fatalf("Expected 2 plugs, got %d", len(cfg.Plugs))
	}

	plug1 := cfg.Plugs["test1"]
	if plug1 == nil {
		t.Fatal("Expected plug 'test1' to exist")
	}
	if plug1.ID != "test1" {
		t.Errorf("Expected ID 'test1', got %q", plug1.ID)
	}
	if plug1.Cmd != "echo test" {
		t.Errorf("Expected cmd 'echo test', got %q", plug1.Cmd)
	}
	if plug1.Name != "Test Server" {
		t.Errorf("Expected name 'Test Server', got %q", plug1.Name)
	}
	if plug1.Description != "A test server" {
		t.Errorf("Expected description 'A test server', got %q", plug1.Description)
	}
	if plug1.TTL != 600 {
		t.Errorf("Expected TTL 600, got %d", plug1.TTL)
	}

	plug2 := cfg.Plugs["test2"]
	if plug2 == nil {
		t.Fatal("Expected plug 'test2' to exist")
	}
	if plug2.ID != "test2" {
		t.Errorf("Expected ID 'test2', got %q", plug2.ID)
	}
}

func TestLoadFromReader_DefaultValues(t *testing.T) {
	yaml := `
plugs:
  test:
    cmd: echo test
`

	cfg, err := LoadFromReader(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("LoadFromReader failed: %v", err)
	}

	if cfg.Hostname != "mcpswap" {
		t.Errorf("Expected default hostname 'mcpswap', got %q", cfg.Hostname)
	}
	if cfg.Dir != "data/mcp-swap" {
		t.Errorf("Expected default dir 'data/mcp-swap', got %q", cfg.Dir)
	}
	if cfg.Log != "info" {
		t.Errorf("Expected default log 'info', got %q", cfg.Log)
	}
	if cfg.TTL != 0 {
		t.Errorf("Expected default TTL 0, got %d", cfg.TTL)
	}
}

func TestLoadFromReader_CmdCommentStripping(t *testing.T) {
	tests := []struct {
		name     string
		yaml     string
		expected string
	}{
		{
			name: "no comments",
			yaml: `
plugs:
  test:
    cmd: echo hello`,
			expected: "echo hello",
		},
		{
			name: "inline comment",
			yaml: `
plugs:
  test:
    cmd: "echo hello # this is a comment"`,
			expected: "echo hello",
		},
		{
			name: "multiline with pipe",
			yaml: `
plugs:
  test:
    cmd: |
      # Start comment
      uvx duckduckgo-mcp-server # inline comment
      # End comment`,
			expected: "uvx duckduckgo-mcp-server",
		},
		{
			name: "complex multiline",
			yaml: `
plugs:
  test:
    cmd: |
      # This is a test
      python -m server \
        --port 8080 # Port number
      # End`,
			expected: "python -m server \\ --port 8080",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadFromReader(strings.NewReader(tt.yaml))
			if err != nil {
				t.Fatalf("LoadFromReader failed: %v", err)
			}

			plug := cfg.Plugs["test"]
			if plug.Cmd != tt.expected {
				t.Errorf("Expected cmd %q, got %q", tt.expected, plug.Cmd)
			}
		})
	}
}

func TestLoadFromReader_TTLResolution(t *testing.T) {
	yaml := `
ttl: 100
plugs:
  explicit:
    cmd: echo test
    ttl: 200
  implicit:
    cmd: echo test
    ttl: -1
  unset:
    cmd: echo test
`

	cfg, err := LoadFromReader(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("LoadFromReader failed: %v", err)
	}

	// Explicit TTL should be preserved
	if cfg.Plugs["explicit"].TTL != 200 {
		t.Errorf("Expected explicit TTL 200, got %d", cfg.Plugs["explicit"].TTL)
	}

	// Explicit -1 should use global TTL
	if cfg.Plugs["implicit"].TTL != 100 {
		t.Errorf("Expected implicit TTL 100 (from global), got %d", cfg.Plugs["implicit"].TTL)
	}

	// Unset (0 in YAML) should use global TTL
	if cfg.Plugs["unset"].TTL != 100 {
		t.Errorf("Expected unset TTL 100 (from global), got %d", cfg.Plugs["unset"].TTL)
	}
}

func TestLoadFromReader_MissingRequired(t *testing.T) {
	yaml := `
plugs:
  test:
    name: Test Server
`

	_, err := LoadFromReader(strings.NewReader(yaml))
	if err == nil {
		t.Fatal("Expected error for missing required field 'cmd'")
	}

	if !strings.Contains(err.Error(), "cmd is required") {
		t.Errorf("Expected error about missing 'cmd', got: %v", err)
	}
}

func TestLoadFromReader_InvalidYAML(t *testing.T) {
	yaml := `
plugs:
  test:
    cmd: echo test
	invalid indentation
`

	_, err := LoadFromReader(strings.NewReader(yaml))
	if err == nil {
		t.Fatal("Expected error for invalid YAML")
	}
}

func TestLoadFromPath_FileNotFound(t *testing.T) {
	_, err := LoadFromPath("/nonexistent/file.yaml")
	if err == nil {
		t.Fatal("Expected error for nonexistent file")
	}
}

func TestLoadFromPath_ValidFile(t *testing.T) {
	// Test with the example config file
	cfg, err := LoadFromPath("../../config.example.yaml")
	if err != nil {
		t.Fatalf("LoadFromPath failed: %v", err)
	}

	if cfg.Hostname != "mcpswap" {
		t.Errorf("Expected hostname 'mcpswap', got %q", cfg.Hostname)
	}

	if len(cfg.Plugs) == 0 {
		t.Error("Expected at least one plug in config.example.yaml")
	}

	// Check that wrongsum plug exists and has correct properties
	wrongsum := cfg.Plugs["wrongsum"]
	if wrongsum == nil {
		t.Fatal("Expected 'wrongsum' plug in config.example.yaml")
	}

	if wrongsum.ID != "wrongsum" {
		t.Errorf("Expected ID 'wrongsum', got %q", wrongsum.ID)
	}

	if wrongsum.Cmd == "" {
		t.Error("Expected cmd to be set")
	}
}

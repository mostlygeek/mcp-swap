package config

import (
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config represents the mcp-swap configuration.
type Config struct {
	Hostname string                 `yaml:"hostname"` // default: "mcpswap"
	Dir      string                 `yaml:"dir"`      // default: "data/mcp-swap"
	Log      string                 `yaml:"log"`      // default: "info"
	TTL      int                    `yaml:"ttl"`      // default: 0 (no timeout)
	Plugs    map[string]*PlugConfig `yaml:"plugs"`    // map with string keys
}

// PlugConfig represents the configuration for a single MCP server plug.
type PlugConfig struct {
	ID          string   `yaml:"-"`           // populated from map key
	Cmd         string   `yaml:"cmd"`         // required
	TTL         int      `yaml:"ttl"`         // default: -1 (use global)
	Name        string   `yaml:"name"`        // optional
	Description string   `yaml:"description"` // optional
	Env         []string `yaml:"env"`         // optional environment variables
}

// Clone creates a deep copy of the PlugConfig.
func (p *PlugConfig) Clone() *PlugConfig {
	if p == nil {
		return nil
	}
	clone := *p
	clone.Env = append([]string(nil), p.Env...)
	return &clone
}

// LoadFromPath loads configuration from a YAML file at the given path.
func LoadFromPath(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open config file: %w", err)
	}
	defer f.Close()

	return LoadFromReader(f)
}

// LoadFromReader loads configuration from an io.Reader containing YAML data.
func LoadFromReader(r io.Reader) (*Config, error) {
	var cfg Config

	decoder := yaml.NewDecoder(r)
	if err := decoder.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("failed to parse YAML: %w", err)
	}

	// Apply default values
	if cfg.Hostname == "" {
		cfg.Hostname = "mcpswap"
	}
	if cfg.Dir == "" {
		cfg.Dir = "data/mcp-swap"
	}
	if cfg.Log == "" {
		cfg.Log = "info"
	}
	// TTL defaults to 0 (no timeout) if not set

	// Process plugs
	for id, plug := range cfg.Plugs {
		// Populate ID from map key
		plug.ID = id

		// Validate required fields
		if plug.Cmd == "" {
			return nil, fmt.Errorf("plug %q: cmd is required", id)
		}

		// Strip comments from Cmd
		plug.Cmd = stripComments(plug.Cmd)

		// Resolve TTL: if unset (-1 or 0 in YAML), use global TTL
		// Note: YAML defaults int to 0, so we need to distinguish unset from 0
		// For now, we treat 0 as "unset" and use -1 as explicit "use global"
		if plug.TTL == 0 {
			plug.TTL = -1 // Mark as "use global"
		}
		if plug.TTL == -1 {
			plug.TTL = cfg.TTL
		}
	}

	return &cfg, nil
}

// stripComments removes comment lines and inline comments from multi-line commands.
// Preserves the executable command.
func stripComments(cmd string) string {
	lines := strings.Split(cmd, "\n")
	var result []string

	for _, line := range lines {
		line = strings.TrimSpace(line)
		// Skip empty lines and comment lines
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Remove inline comments (everything after #)
		if idx := strings.Index(line, "#"); idx != -1 {
			line = strings.TrimSpace(line[:idx])
		}
		if line != "" {
			result = append(result, line)
		}
	}

	return strings.Join(result, " ")
}

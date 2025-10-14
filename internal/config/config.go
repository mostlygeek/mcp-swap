package config

import "io"

type Config struct {
	Plugs []*PlugConfig `yaml:"plugs"`
}

type PlugConfig struct {
	ID          string `yaml:"-"`
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Cmd         string `yaml:"cmd"`
}

func LoadFromPath(path string) (*Config, error) {
	// Implementation here
	return nil, nil
}

func LoadFromReader(r io.Reader) (*Config, error) {
	// Implementation here
	return nil, nil
}

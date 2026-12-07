package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Config holds application configuration.
type Config struct {
	Port   int    `json:"port"`
	Host   string `json:"host"`
	DBUrl  string `json:"db_url"`
	APIKey string `json:"api_key"`
}

// Load reads a JSON config file and returns a Config.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var cfg Config
	if err := json.NewDecoder(f).Decode(&cfg); err != nil {
		return nil, err
	}
	if err := Validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate reports every problem with cfg.
func Validate(cfg *Config) error {
	var errs []string
	if cfg.Port < 1 || cfg.Port > 65535 {
		errs = append(errs, "port must be between 1 and 65535")
	}
	if cfg.Host == "" {
		errs = append(errs, "host must not be empty")
	}
	if cfg.DBUrl == "" {
		errs = append(errs, "db_url must not be empty")
	}
	if cfg.APIKey == "" {
		errs = append(errs, "api_key must not be empty")
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid config: %s", strings.Join(errs, "; "))
	}
	return nil
}

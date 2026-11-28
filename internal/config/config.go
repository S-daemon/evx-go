// Package config holds evx's on-disk state: the config directory and the
// stable per-machine node id the server sees in chat.stream bodies.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// Dir is ~/.config/evx (EVX_CONFIG_DIR overrides it, like the Python client).
func Dir() string {
	if d := os.Getenv("EVX_CONFIG_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".config/evx"
	}
	return filepath.Join(home, ".config", "evx")
}

// DefaultCookieFile is where export-cookies writes and login reads.
func DefaultCookieFile() string {
	return filepath.Join(Dir(), "cookies.txt")
}

// NodeID returns the stable device id for this machine, saving a fresh
// random one on first use. EVX_NODE_ID overrides it without saving.
// It is an identifier, not a secret.
func NodeID() string {
	if id := os.Getenv("EVX_NODE_ID"); id != "" {
		return id
	}
	path := filepath.Join(Dir(), "config.json")
	cfg := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	if id, _ := cfg["node_id"].(string); id != "" {
		return id
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "evx-fallback"
	}
	id := hex.EncodeToString(b)
	cfg["node_id"] = id
	if err := os.MkdirAll(Dir(), 0o700); err == nil {
		raw, _ := json.MarshalIndent(cfg, "", "  ")
		_ = os.WriteFile(path, raw, 0o600)
	}
	return id
}

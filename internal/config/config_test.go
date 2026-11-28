package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNodeIDStableAndSaved(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("EVX_CONFIG_DIR", dir)
	id1 := NodeID()
	id2 := NodeID()
	if id1 == "" || id1 != id2 {
		t.Fatalf("node ids differ: %q vs %q", id1, id2)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty config.json")
	}
}

func TestNodeIDEnvOverride(t *testing.T) {
	t.Setenv("EVX_NODE_ID", "fixed-id")
	if got := NodeID(); got != "fixed-id" {
		t.Fatalf("got %q", got)
	}
}

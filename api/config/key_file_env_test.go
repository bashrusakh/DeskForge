package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestPublicKeyFileEnvironment(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("rustdesk:\n  key-file: /data/id_ed25519.pub\n"), 0600); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "custom.pub")
	key := "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg="
	if err := os.WriteFile(keyPath, []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_RUSTDESK_KEY_FILE", keyPath)
	t.Setenv("RUSTDESK_API_RUSTDESK_KEY", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.Rustdesk.KeyFile != keyPath || cfg.Rustdesk.Key != key {
		t.Fatal("configured public-key file was not loaded")
	}
}

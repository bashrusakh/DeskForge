package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

const testPublicKey = "5Qbwsde3unUcJBtrx9ZkvUmwFNoExHzpryHuPUdqlWM="
const otherPublicKey = "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg="

func writeRetiredConfig(t *testing.T, dir, content string) string {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	for _, name := range []string{
		"RUSTDESK_API_RUSTDESK_KEY",
		"RUSTDESK_API_RUSTDESK_KEY_FILE",
		"RUSTDESK_API_LDAP_TLS_VERIFY",
		"RUSTDESK_API_LDAP_TLS_SKIP_VERIFY",
	} {
		t.Setenv(name, "")
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func initRetiredConfig(path string) (cfg Config, failure any) {
	defer func() { failure = recover() }()
	Init(&cfg, path)
	return
}

func TestRetiredPublicKeyStartup(t *testing.T) {
	for _, tc := range []struct {
		name, legacyYAML, legacyEnv, file string
		envFile, fail bool
	}{
		{name: "fresh file", file: testPublicKey},
		{name: "existing YAML identity", legacyYAML: testPublicKey, file: testPublicKey},
		{name: "existing environment identity", legacyEnv: testPublicKey, file: testPublicKey, envFile: true},
		{name: "environment takes precedence", legacyYAML: otherPublicKey, legacyEnv: testPublicKey, file: testPublicKey},
		{name: "different YAML identity", legacyYAML: otherPublicKey, file: testPublicKey, fail: true},
		{name: "different environment identity", legacyEnv: otherPublicKey, file: testPublicKey, fail: true},
		{name: "invalid legacy identity", legacyEnv: "invalid-key", file: testPublicKey, fail: true},
		{name: "missing file", legacyYAML: testPublicKey, fail: true},
		{name: "invalid file", legacyYAML: testPublicKey, file: "invalid-key", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			keyPath := filepath.Join(dir, "id_ed25519.pub")
			yaml := "rustdesk:\n"
			if tc.envFile && tc.legacyYAML == "" {
				yaml = "rustdesk: {}\n"
			}
			if !tc.envFile {
				yaml += fmt.Sprintf("  key-file: %q\n", keyPath)
			}
			if tc.legacyYAML != "" {
				yaml += fmt.Sprintf("  key: %q\n", tc.legacyYAML)
			}
			path := writeRetiredConfig(t, dir, yaml)
			t.Setenv("RUSTDESK_API_RUSTDESK_KEY", tc.legacyEnv)
			if tc.envFile {
				t.Setenv("RUSTDESK_API_RUSTDESK_KEY_FILE", keyPath)
			}
			if tc.file != "" {
				if err := os.WriteFile(keyPath, []byte(tc.file+"\r\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, failure := initRetiredConfig(path)
			if tc.fail {
				msg := fmt.Sprint(failure)
				if failure == nil || !strings.Contains(msg, "retired rustdesk.key") {
					t.Fatalf("expected actionable migration failure, got %v", failure)
				}
				if strings.Contains(msg, testPublicKey) || strings.Contains(msg, otherPublicKey) || strings.Contains(msg, "invalid-key") {
					t.Fatal("key material included in diagnostics")
				}
			} else if failure != nil || cfg.Rustdesk.Key != testPublicKey {
				t.Fatalf("valid key file not used: %v", failure)
			}
			if tc.file != "" {
				b, err := os.ReadFile(keyPath)
				if err != nil || string(b) != tc.file+"\r\n" {
					t.Fatal("startup changed existing key material")
				}
			} else if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
				t.Fatal("startup created a key file")
			}
		})
	}
}

func TestKeyGenerationPreflight(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, env string
		fail bool
	}{
		{name: "fresh", yaml: "rustdesk: {}\n"},
		{name: "old empty placeholder", yaml: "rustdesk:\n  key: \"\"\n"},
		{name: "old YAML", yaml: "rustdesk:\n  key: "+testPublicKey+"\n", fail: true},
		{name: "old environment", yaml: "rustdesk: {}\n", env: testPublicKey, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeRetiredConfig(t, t.TempDir(), tc.yaml)
			t.Setenv("RUSTDESK_API_RUSTDESK_KEY", tc.env)
			if err := CheckKeyGeneration(path); (err != nil) != tc.fail {
				t.Fatalf("unexpected generation decision: %v", err)
			}
		})
	}
}

func TestRetiredLDAPTrustPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, legacyEnv, preferredEnv string
		skip, fail bool
	}{
		{name: "secure default", yaml: "ldap: {}\n"},
		{name: "legacy verifies", yaml: "ldap:\n  tls-verify: true\n"},
		{name: "legacy explicitly skips", yaml: "ldap:\n  tls-verify: false\n", skip: true},
		{name: "legacy environment overrides YAML", yaml: "ldap:\n  tls-verify: true\n", legacyEnv: "false", skip: true},
		{name: "legacy environment without YAML key", yaml: "ldap: {}\n", legacyEnv: "false", skip: true},
		{name: "preferred YAML wins over legacy environment", yaml: "ldap:\n  tls-skip-verify: false\n", legacyEnv: "false"},
		{name: "preferred environment wins", yaml: "ldap:\n  tls-verify: false\n  tls-skip-verify: true\n", preferredEnv: "false"},
		{name: "preferred environment without YAML key", yaml: "ldap: {}\n", preferredEnv: "true", skip: true},
		{name: "environment-only preferred must not downgrade legacy verification", yaml: "ldap:\n  tls-verify: true\n", preferredEnv: "true", fail: true},
		{name: "environment-only preferred can preserve legacy skip", yaml: "ldap:\n  tls-verify: false\n", preferredEnv: "true", skip: true},
		{name: "environment-only preferred can strengthen verification", yaml: "ldap:\n  tls-verify: false\n", preferredEnv: "false"},
		{name: "invalid legacy fails closed", yaml: "ldap:\n  tls-verify: not-a-bool\n", fail: true},
		{name: "invalid preferred fails closed", yaml: "ldap: {}\n", preferredEnv: "not-a-bool", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeRetiredConfig(t, t.TempDir(), tc.yaml)
			t.Setenv("RUSTDESK_API_LDAP_TLS_VERIFY", tc.legacyEnv)
			t.Setenv("RUSTDESK_API_LDAP_TLS_SKIP_VERIFY", tc.preferredEnv)
			cfg, failure := initRetiredConfig(path)
			if tc.fail {
				if failure == nil {
					t.Fatal("invalid TLS policy accepted")
				}
				return
			}
			if failure != nil || cfg.Ldap.SkipTLSVerification() != tc.skip {
				t.Fatalf("effective skip=%v, want %v; error: %v", cfg.Ldap.SkipTLSVerification(), tc.skip, failure)
			}
		})
	}
}

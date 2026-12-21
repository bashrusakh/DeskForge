package config

import (
	"fmt"
	"io"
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
		"RUSTDESK_API_APP_HEARTBEAT_RATE_PER_MINUTE",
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
		name, legacyYAML, legacyEnv, file, rawYAML string
		envFile, fail                              bool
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
		{name: "non-string YAML identity", rawYAML: "rustdesk:\n  key: 123\n", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			keyPath := filepath.Join(dir, "id_ed25519.pub")
			yaml := tc.rawYAML
			if yaml == "" {
				yaml = "rustdesk:\n"
				if tc.envFile && tc.legacyYAML == "" {
					yaml = "rustdesk: {}\n"
				}
				if !tc.envFile {
					yaml += fmt.Sprintf("  key-file: %q\n", keyPath)
				}
				if tc.legacyYAML != "" {
					yaml += fmt.Sprintf("  key: %q\n", tc.legacyYAML)
				}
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
				if tc.rawYAML != "" && strings.Contains(msg, "123") {
					t.Fatal("configured value included in diagnostics")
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
		fail            bool
	}{
		{name: "fresh", yaml: "rustdesk: {}\n"},
		{name: "old empty placeholder", yaml: "rustdesk:\n  key: \"\"\n"},
		{name: "old YAML", yaml: "rustdesk:\n  key: " + testPublicKey + "\n", fail: true},
		{name: "old environment", yaml: "rustdesk: {}\n", env: testPublicKey, fail: true},
		{name: "non-string old YAML", yaml: "rustdesk:\n  key: 123\n", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeRetiredConfig(t, t.TempDir(), tc.yaml)
			t.Setenv("RUSTDESK_API_RUSTDESK_KEY", tc.env)
			err := CheckKeyGeneration(path)
			if (err != nil) != tc.fail {
				t.Fatalf("unexpected generation decision: %v", err)
			}
			if err != nil {
				for _, value := range []string{testPublicKey, tc.env, "123"} {
					if value != "" && strings.Contains(err.Error(), value) {
						t.Fatal("key material included in diagnostics")
					}
				}
			}
		})
	}
}

// The retired per-IP HTTP heartbeat budget is ignored, but its presence in the
// config file or environment is named exactly once instead of silently.
func TestRetiredHeartbeatRateDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, env string
		want            bool
	}{
		{name: "absent", yaml: "app: {}\n"},
		{name: "config file", yaml: "app:\n  heartbeat-rate-per-minute: 1200\n", want: true},
		{name: "environment", yaml: "app: {}\n", env: "1200", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeRetiredConfig(t, t.TempDir(), tc.yaml)
			t.Setenv("RUSTDESK_API_APP_HEARTBEAT_RATE_PER_MINUTE", tc.env)
			var failure any
			output := captureStderr(t, func() {
				_, failure = initRetiredConfig(path)
			})
			if failure != nil {
				t.Fatalf("unexpected startup failure: %v", failure)
			}
			got := strings.Count(output, "heartbeat-rate-per-minute")
			if tc.want && got != 1 {
				t.Fatalf("diagnostics = %q, want one heartbeat-rate warning", output)
			}
			if !tc.want && got != 0 {
				t.Fatalf("diagnostics = %q, want no heartbeat-rate warning", output)
			}
		})
	}
}

func TestRetiredLDAPTrustPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, legacyEnv, preferredEnv string
		skip, fail                          bool
		errContains                         string
	}{
		{name: "secure default", yaml: "ldap: {}\n"},
		{name: "legacy verifies", yaml: "ldap:\n  tls-verify: true\n"},
		{name: "legacy explicitly skips", yaml: "ldap:\n  tls-verify: false\n", skip: true},
		{name: "legacy environment overrides YAML", yaml: "ldap:\n  tls-verify: true\n", legacyEnv: "false", skip: true},
		{name: "legacy environment without YAML key", yaml: "ldap: {}\n", legacyEnv: "false", skip: true},
		{name: "legacy environment verifies without YAML key", yaml: "ldap: {}\n", legacyEnv: "true"},
		{name: "preferred YAML wins over legacy environment", yaml: "ldap:\n  tls-skip-verify: false\n", legacyEnv: "false"},
		{name: "preferred environment wins", yaml: "ldap:\n  tls-verify: false\n  tls-skip-verify: true\n", preferredEnv: "false"},
		{name: "preferred environment without YAML key", yaml: "ldap: {}\n", preferredEnv: "true", skip: true},
		{name: "environment-only preferred must not downgrade legacy verification", yaml: "ldap:\n  tls-verify: true\n", preferredEnv: "true", fail: true},
		{name: "environment-only preferred conflicts with legacy verification", yaml: "ldap: {}\n", legacyEnv: "true", preferredEnv: "true", fail: true, errContains: "conflicting LDAP TLS settings"},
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
				if tc.errContains != "" && !strings.Contains(fmt.Sprint(failure), tc.errContains) {
					t.Fatalf("unexpected TLS policy failure: %v", failure)
				}
				return
			}
			if failure != nil || cfg.Ldap.SkipTLSVerification() != tc.skip {
				t.Fatalf("effective skip=%v, want %v; error: %v", cfg.Ldap.SkipTLSVerification(), tc.skip, failure)
			}
		})
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = f
	defer func() {
		os.Stderr = previous
		_ = f.Close()
	}()
	fn()
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestRetiredLDAPDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, want string
		forbid           []string
	}{
		{
			name:   "legacy only migrates",
			yaml:   "ldap:\n  tls-verify: true\n",
			want:   "Deprecated ldap.tls-verify / RUSTDESK_API_LDAP_TLS_VERIFY; migrate to ldap.tls-skip-verify (inverse of the old value).",
			forbid: []string{"takes precedence", "is ignored"},
		},
		{
			name:   "preferred present takes precedence",
			yaml:   "ldap:\n  tls-verify: true\n  tls-skip-verify: false\n",
			want:   "Deprecated ldap.tls-verify / RUSTDESK_API_LDAP_TLS_VERIFY is ignored because ldap.tls-skip-verify takes precedence; remove the legacy input.",
			forbid: []string{"migrate to"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeRetiredConfig(t, t.TempDir(), tc.yaml)
			var failure any
			output := captureStderr(t, func() {
				_, failure = initRetiredConfig(path)
			})
			if failure != nil {
				t.Fatalf("unexpected startup failure: %v", failure)
			}
			if !strings.Contains(output, tc.want) {
				t.Fatalf("diagnostics = %q, want %q", output, tc.want)
			}
			for _, forbidden := range tc.forbid {
				if strings.Contains(output, forbidden) {
					t.Fatalf("diagnostics = %q unexpectedly contains %q", output, forbidden)
				}
			}
		})
	}
}

package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestStorageResolve(t *testing.T) {
	cases := []struct {
		name       string
		settings   map[string]any
		wantType   string
		wantTTL    time.Duration
		wantRoot   string
		wantPrefix string
		wantSecure bool
		wantErr    bool
	}{
		{
			name:       "defaults to local",
			wantType:   StorageTypeLocal,
			wantTTL:    time.Hour,
			wantRoot:   DefaultStorageLocalRoot,
			wantSecure: true,
		},
		{
			name:       "explicit local ignores bucket",
			settings:   map[string]any{"storage.type": "local", "storage.s3.bucket": "artifacts"},
			wantType:   StorageTypeLocal,
			wantTTL:    time.Hour,
			wantRoot:   DefaultStorageLocalRoot,
			wantSecure: true,
		},
		{
			name: "bucket selects s3",
			settings: map[string]any{
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "http://minio:9000",
			},
			wantType:   StorageTypeS3,
			wantTTL:    time.Hour,
			wantRoot:   DefaultStorageLocalRoot,
			wantSecure: true,
		},
		{
			name: "explicit s3 wins over empty bucket default",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "https://s3.example.test",
				"storage.s3.secure":   false,
			},
			wantType:   StorageTypeS3,
			wantTTL:    time.Hour,
			wantRoot:   DefaultStorageLocalRoot,
			wantSecure: false,
		},
		{
			name:     "s3 requires bucket",
			settings: map[string]any{"storage.type": "s3", "storage.s3.endpoint": "http://minio:9000"},
			wantErr:  true,
		},
		{
			name:     "s3 requires endpoint",
			settings: map[string]any{"storage.type": "s3", "storage.s3.bucket": "artifacts"},
			wantErr:  true,
		},
		{
			name: "s3 rejects half a credential pair",
			settings: map[string]any{
				"storage.type":           "s3",
				"storage.s3.bucket":      "artifacts",
				"storage.s3.endpoint":    "http://minio:9000",
				"storage.s3.access-key":  "access",
				"storage.s3.secret-key":  "",
				"storage.signed-url-ttl": "1h",
			},
			wantErr: true,
		},
		{
			name: "s3 rejects malformed endpoint",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "ftp://minio:9000",
			},
			wantErr: true,
		},
		{
			name: "s3 rejects endpoint without host",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "http://",
			},
			wantErr: true,
		},
		{
			name: "s3 rejects malformed public endpoint",
			settings: map[string]any{
				"storage.type":               "s3",
				"storage.s3.bucket":          "artifacts",
				"storage.s3.endpoint":        "http://minio:9000",
				"storage.s3.public-endpoint": "ftp://cdn.example.test",
			},
			wantErr: true,
		},
		{
			name: "s3 accepts bare public endpoint",
			settings: map[string]any{
				"storage.type":               "s3",
				"storage.s3.bucket":          "artifacts",
				"storage.s3.endpoint":        "http://minio:9000",
				"storage.s3.public-endpoint": "cdn.example.test",
			},
			wantType:   StorageTypeS3,
			wantTTL:    time.Hour,
			wantRoot:   DefaultStorageLocalRoot,
			wantSecure: true,
		},
		{
			name:       "custom local root",
			settings:   map[string]any{"storage.local.root": "/srv/artifacts"},
			wantType:   StorageTypeLocal,
			wantTTL:    time.Hour,
			wantRoot:   "/srv/artifacts",
			wantSecure: true,
		},
		{
			name:       "equivalent local root forms normalize",
			settings:   map[string]any{"storage.local.root": "/srv//./artifacts/"},
			wantType:   StorageTypeLocal,
			wantTTL:    time.Hour,
			wantRoot:   "/srv/artifacts",
			wantSecure: true,
		},
		{
			name:     "rejects relative local root",
			settings: map[string]any{"storage.local.root": "artifacts"},
			wantErr:  true,
		},
		{
			name:     "rejects filesystem root",
			settings: map[string]any{"storage.local.root": "/"},
			wantErr:  true,
		},
		{
			name:     "rejects parent reference in local root",
			settings: map[string]any{"storage.local.root": "/srv/../artifacts"},
			wantErr:  true,
		},
		{
			name:     "unknown type",
			settings: map[string]any{"storage.type": "ftp"},
			wantErr:  true,
		},
		{
			name:     "ttl zero",
			settings: map[string]any{"storage.signed-url-ttl": "0s"},
			wantErr:  true,
		},
		{
			name:     "ttl negative",
			settings: map[string]any{"storage.signed-url-ttl": "-1h"},
			wantErr:  true,
		},
		{
			name:     "ttl above seven days",
			settings: map[string]any{"storage.signed-url-ttl": "169h"},
			wantErr:  true,
		},
		{
			name:       "ttl at seven days",
			settings:   map[string]any{"storage.signed-url-ttl": "168h"},
			wantType:   StorageTypeLocal,
			wantTTL:    MaxSignedURLTTL,
			wantRoot:   DefaultStorageLocalRoot,
			wantSecure: true,
		},
		{
			name: "s3 rejects traversal prefix",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "http://minio:9000",
				"storage.s3.prefix":   "../x",
			},
			wantErr: true,
		},
		{
			name: "s3 rejects empty prefix segment",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "http://minio:9000",
				"storage.s3.prefix":   "a//b",
			},
			wantErr: true,
		},
		{
			name: "s3 rejects reserved staging prefix",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "http://minio:9000",
				"storage.s3.prefix":   ".staging",
			},
			wantErr: true,
		},
		{
			name: "s3 normalizes prefix slashes",
			settings: map[string]any{
				"storage.type":        "s3",
				"storage.s3.bucket":   "artifacts",
				"storage.s3.endpoint": "http://minio:9000",
				"storage.s3.prefix":   "builds/",
			},
			wantType:   StorageTypeS3,
			wantTTL:    time.Hour,
			wantRoot:   DefaultStorageLocalRoot,
			wantPrefix: "builds",
			wantSecure: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := viper.New()
			for key, value := range tc.settings {
				v.Set(key, value)
			}
			var storage Storage
			err := storage.Resolve(v)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Resolve() = nil, want error (storage %+v)", storage)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(): %v", err)
			}
			if storage.Type != tc.wantType {
				t.Fatalf("type = %q, want %q", storage.Type, tc.wantType)
			}
			if storage.SignedURLTTL != tc.wantTTL {
				t.Fatalf("ttl = %v, want %v", storage.SignedURLTTL, tc.wantTTL)
			}
			if storage.Local.Root != tc.wantRoot {
				t.Fatalf("root = %q, want %q", storage.Local.Root, tc.wantRoot)
			}
			if storage.S3.Prefix != tc.wantPrefix {
				t.Fatalf("prefix = %q, want %q", storage.S3.Prefix, tc.wantPrefix)
			}
			if storage.S3.Secure != tc.wantSecure {
				t.Fatalf("secure = %t, want %t", storage.S3.Secure, tc.wantSecure)
			}
		})
	}
}

func TestNormalizeLocalArtifactRoot(t *testing.T) {
	cases := []struct {
		name      string
		root      string
		want      string
		wantError string
	}{
		{"default", DefaultStorageLocalRoot, DefaultStorageLocalRoot, ""},
		{"custom", "/srv/artifacts", "/srv/artifacts", ""},
		{"trailing slash", "/srv/artifacts/", "/srv/artifacts", ""},
		{"double slash", "/srv//artifacts", "/srv/artifacts", ""},
		{"dot segment", "/srv/./artifacts", "/srv/artifacts", ""},
		{"empty", "", "", "empty"},
		{"relative", "artifacts", "", "absolute"},
		{"filesystem root", "/", "", "filesystem root"},
		{"parent reference", "/srv/../artifacts", "", "parent traversal"},
		{"nul", "/srv/artifacts\x00", "", "NUL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeLocalArtifactRoot(tc.root)
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("NormalizeLocalArtifactRoot(%q) = %v", tc.root, err)
				}
				if got != tc.want {
					t.Fatalf("NormalizeLocalArtifactRoot(%q) = %q, want %q", tc.root, got, tc.want)
				}
				if err := ValidateLocalArtifactRoot(tc.root); err != nil {
					t.Fatalf("ValidateLocalArtifactRoot(%q) = %v", tc.root, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("NormalizeLocalArtifactRoot(%q) = %q, %v; want error containing %q", tc.root, got, err, tc.wantError)
			}
			if err := ValidateLocalArtifactRoot(tc.root); err == nil {
				t.Fatalf("ValidateLocalArtifactRoot(%q) accepted an invalid root", tc.root)
			}
		})
	}
}

func TestStorageFromYAML(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := `storage:
  type: s3
  s3:
    endpoint: https://s3.example.test
    region: eu-west-1
    bucket: artifacts
    prefix: builds
    path-style: true
  signed-url-ttl: 2h
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	var cfg Config
	Init(&cfg, path)
	got := cfg.Storage
	if got.Type != StorageTypeS3 || got.S3.Bucket != "artifacts" || got.S3.Region != "eu-west-1" ||
		got.S3.Prefix != "builds" || !got.S3.PathStyle || got.SignedURLTTL != 2*time.Hour {
		t.Fatalf("storage = %+v, want the YAML values", got)
	}
	if got.Local.Root != DefaultStorageLocalRoot {
		t.Fatalf("root = %q, want default %q", got.Local.Root, DefaultStorageLocalRoot)
	}
}

func TestStorageEnvOverridesOlderConfig(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("lang: en\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_STORAGE_S3_BUCKET", "artifacts")
	t.Setenv("RUSTDESK_API_STORAGE_S3_ENDPOINT", "http://minio:9000")
	t.Setenv("RUSTDESK_API_STORAGE_S3_SECURE", "false")
	t.Setenv("RUSTDESK_API_STORAGE_SIGNED_URL_TTL", "30m")

	var cfg Config
	Init(&cfg, path)
	if cfg.Storage.Type != StorageTypeS3 {
		t.Fatalf("type = %q, want %q from an env-only bucket", cfg.Storage.Type, StorageTypeS3)
	}
	if cfg.Storage.S3.Secure {
		t.Fatal("secure = true, want the explicit env false")
	}
	if cfg.Storage.SignedURLTTL != 30*time.Minute {
		t.Fatalf("ttl = %v, want 30m from env", cfg.Storage.SignedURLTTL)
	}
}

func TestStorageConfigErrorDoesNotLeakSecrets(t *testing.T) {
	const access = "AKIATESTACCESS"
	const secret = "super-secret-value"
	v := viper.New()
	v.Set("storage.type", "s3")
	v.Set("storage.s3.bucket", "artifacts")
	// A missing endpoint makes Resolve fail.
	v.Set("storage.s3.access-key", access)
	v.Set("storage.s3.secret-key", secret)

	var storage Storage
	err := storage.Resolve(v)
	if err == nil {
		t.Fatal("Resolve() = nil, want an error for the missing endpoint")
	}
	for _, value := range []string{access, secret} {
		if strings.Contains(err.Error(), value) {
			t.Fatalf("error %q leaks %q", err, value)
		}
		if strings.Contains(storage.S3.String(), value) {
			t.Fatalf("String() %q leaks %q", storage.S3.String(), value)
		}
	}
}

func TestStorageS3JSONRedactsSecrets(t *testing.T) {
	const access = "AKIATESTACCESS"
	const secret = "super-secret-value"
	s3 := StorageS3{
		Endpoint:  "https://s3.example.test",
		Bucket:    "artifacts",
		AccessKey: access,
		SecretKey: secret,
	}
	encoded, err := json.Marshal(s3)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, value := range []string{access, secret} {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("JSON %s leaks %q", encoded, value)
		}
		if printed := fmt.Sprintf("%#v", s3); strings.Contains(printed, value) {
			t.Fatalf("%%#v %s leaks %q", printed, value)
		}
	}
}

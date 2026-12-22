package artifactstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestValidateKey(t *testing.T) {
	cases := []struct {
		name string
		key  string
		ok   bool
	}{
		{"nested", "builds/42/client.zip", true},
		{"single segment", "artifact.bin", true},
		{"empty", "", false},
		{"traversal", "../etc/passwd", false},
		{"nested traversal", "builds/../../etc/passwd", false},
		{"absolute", "/etc/passwd", false},
		{"empty segment", "builds//client.zip", false},
		{"trailing slash", "builds/", false},
		{"dot segment", "builds/./client.zip", false},
		{"backslash", `builds\42\client.zip`, false},
		{"NUL", "builds/42\x00client.zip", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateKey(tc.key)
			if tc.ok && err != nil {
				t.Fatalf("validateKey(%q) = %v, want nil", tc.key, err)
			}
			if !tc.ok && !errors.Is(err, errInvalidKey) {
				t.Fatalf("validateKey(%q) = %v, want invalid key", tc.key, err)
			}
		})
	}
}

func TestLocalRejectsUnsafeDeletePrefix(t *testing.T) {
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{
		"", " ", "/", "../outside", "builds/../../outside", `builds\42`,
		"/a/b", " a/b ", "a/b//",
	} {
		if err := store.DeletePrefix(context.Background(), prefix); err == nil {
			t.Fatalf("DeletePrefix(%q) succeeded, want error", prefix)
		}
	}
}

func TestSignedURLUnsupported(t *testing.T) {
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	url, err := store.SignedURL(context.Background(), "builds/42/client.zip", time.Hour)
	if !errors.Is(err, ErrSignedURLUnsupported) {
		t.Fatalf("SignedURL error = %v, want ErrSignedURLUnsupported", err)
	}
	if url != "" {
		t.Fatalf("SignedURL = %q, want empty", url)
	}
}

func TestS3PresignURL(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	cases := []struct {
		name       string
		endpoint   string
		public     string
		secure     bool
		wantHost   string
		wantScheme string
	}{
		{
			name:       "sdk endpoint",
			endpoint:   "s3.example.test:9000",
			secure:     false,
			wantHost:   "s3.example.test:9000",
			wantScheme: "http",
		},
		{
			name:       "secure default scheme",
			endpoint:   "s3.example.test",
			secure:     true,
			wantHost:   "s3.example.test",
			wantScheme: "https",
		},
		{
			name:       "public endpoint for presigning",
			endpoint:   "internal.example.test:9000",
			public:     "https://cdn.example.test",
			secure:     false,
			wantHost:   "cdn.example.test",
			wantScheme: "https",
		},
		{
			name:       "bare public endpoint inherits internal https",
			endpoint:   "https://internal.example.test:9000",
			public:     "cdn.example.test",
			secure:     false,
			wantHost:   "cdn.example.test",
			wantScheme: "https",
		},
		{
			name:       "bare public endpoint inherits internal http",
			endpoint:   "http://internal.example.test:9000",
			public:     "cdn.example.test",
			secure:     true,
			wantHost:   "cdn.example.test",
			wantScheme: "http",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewS3(context.Background(), S3Config{
				Endpoint:       tc.endpoint,
				Region:         "us-east-1",
				Bucket:         "artifacts",
				Prefix:         "deskforge",
				AccessKey:      "AKIATESTACCESS",
				SecretKey:      "test-secret-key",
				Secure:         tc.secure,
				PathStyle:      true,
				PublicEndpoint: tc.public,
			})
			if err != nil {
				t.Fatalf("NewS3: %v", err)
			}
			ttl := 2 * time.Hour
			raw, err := store.SignedURL(context.Background(), "builds/42/client.zip", ttl)
			if err != nil {
				t.Fatalf("SignedURL: %v", err)
			}
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("parse %q: %v", raw, err)
			}
			if parsed.Scheme != tc.wantScheme || parsed.Host != tc.wantHost {
				t.Fatalf("presigned URL = %s://%s, want %s://%s",
					parsed.Scheme, parsed.Host, tc.wantScheme, tc.wantHost)
			}
			wantPath := "/artifacts/deskforge/builds/42/client.zip"
			if parsed.Path != wantPath {
				t.Fatalf("path = %q, want %q", parsed.Path, wantPath)
			}
			if got := parsed.Query().Get("X-Amz-Expires"); got != "7200" {
				t.Fatalf("X-Amz-Expires = %q, want 7200", got)
			}
			if parsed.Query().Get("X-Amz-Signature") == "" {
				t.Fatal("presigned URL has no signature")
			}
			if got := parsed.Query().Get("response-content-type"); got != "application/zip" {
				t.Fatalf("response-content-type = %q, want application/zip", got)
			}
			if got := parsed.Query().Get("response-content-disposition"); got != `attachment; filename="client.zip"` {
				t.Fatalf("response-content-disposition = %q", got)
			}
		})
	}
}

func TestS3ConfigStringRedactsCredentials(t *testing.T) {
	cfg := S3Config{AccessKey: "AKIATESTACCESS", SecretKey: "test-secret-key"}
	printed := cfg.String()
	for _, secret := range []string{"AKIATESTACCESS", "test-secret-key"} {
		if strings.Contains(printed, secret) {
			t.Fatalf("String() = %q contains %q", printed, secret)
		}
	}
}

func TestS3ConfigJSONRedactsCredentials(t *testing.T) {
	const access = "AKIATESTACCESS"
	const secret = "test-secret-key"
	cfg := S3Config{
		Endpoint:  "http://minio:9000",
		Region:    "us-east-1",
		Bucket:    "artifacts",
		AccessKey: access,
		SecretKey: secret,
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, value := range []string{access, secret} {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("JSON %s leaks %q", encoded, value)
		}
		if printed := fmt.Sprintf("%#v", cfg); strings.Contains(printed, value) {
			t.Fatalf("%%#v %s leaks %q", printed, value)
		}
	}
}

func TestS3SignedURLRejectsOutOfRangeTTL(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	store, err := NewS3(context.Background(), S3Config{
		Endpoint:  "s3.example.test:9000",
		Bucket:    "artifacts",
		AccessKey: "AKIATESTACCESS",
		SecretKey: "test-secret-key",
		PathStyle: true,
	})
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	ctx := context.Background()
	key := "builds/42/client.zip"
	for _, ttl := range []time.Duration{0, -time.Hour, 7*24*time.Hour + time.Second} {
		if _, err := store.SignedURL(ctx, key, ttl); err == nil {
			t.Fatalf("SignedURL(ttl=%v) succeeded, want error", ttl)
		}
	}
	for _, ttl := range []time.Duration{time.Hour, 7 * 24 * time.Hour} {
		if _, err := store.SignedURL(ctx, key, ttl); err != nil {
			t.Fatalf("SignedURL(ttl=%v): %v", ttl, err)
		}
	}
}

func TestS3RegionFallback(t *testing.T) {
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "eu-west-1")
	ctx := context.Background()
	newStore := func(region string) *S3 {
		store, err := NewS3(ctx, S3Config{
			Endpoint:  "s3.example.test:9000",
			Region:    region,
			Bucket:    "artifacts",
			AccessKey: "AKIATESTACCESS",
			SecretKey: "test-secret-key",
		})
		if err != nil {
			t.Fatalf("NewS3: %v", err)
		}
		return store
	}
	if got := newStore("").client.Options().Region; got != "eu-west-1" {
		t.Fatalf("region = %q, want the AWS_REGION value eu-west-1", got)
	}
	if got := newStore("ap-south-1").client.Options().Region; got != "ap-south-1" {
		t.Fatalf("region = %q, want the explicit ap-south-1", got)
	}
}

// plainReader hides the Seek method of the wrapped reader.
type plainReader struct{ io.Reader }

func TestPrepareUploadBodySeekableKeepsOffset(t *testing.T) {
	source := bytes.NewReader([]byte("XXpayload"))
	if _, err := source.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	body, size, digest, cleanup, err := prepareUploadBody(context.Background(), source, int64(len("payload")))
	if err != nil {
		t.Fatalf("prepareUploadBody: %v", err)
	}
	defer cleanup()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	want := sha256.Sum256([]byte("payload"))
	if string(got) != "payload" || size != int64(len("payload")) || digest != hex.EncodeToString(want[:]) {
		t.Fatalf("body = (%q, %d, %q), want payload hashed from the original offset", got, size, digest)
	}
}

func TestPrepareUploadBodySpoolsNonSeekable(t *testing.T) {
	body, size, digest, cleanup, err := prepareUploadBody(
		context.Background(), plainReader{strings.NewReader("payload")}, int64(len("payload")),
	)
	if err != nil {
		t.Fatalf("prepareUploadBody: %v", err)
	}
	defer cleanup()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	want := sha256.Sum256([]byte("payload"))
	if string(got) != "payload" || size != int64(len("payload")) || digest != hex.EncodeToString(want[:]) {
		t.Fatalf("body = (%q, %d, %q), want the spooled payload", got, size, digest)
	}

	if _, _, _, cleanup, err := prepareUploadBody(
		context.Background(), plainReader{strings.NewReader("payload")}, 10,
	); err == nil {
		cleanup()
		t.Fatal("prepareUploadBody with a mismatched size succeeded")
	}
}

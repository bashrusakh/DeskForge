package artifactstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// TestS3CompatibleIntegration exercises the S3 backend against a real
// S3-compatible service (MinIO, Ceph or AWS). It skips unless all four
// DESKFORGE_TEST_S3_* variables are configured, so ordinary CI never claims
// live S3 coverage.
func TestS3CompatibleIntegration(t *testing.T) {
	endpoint := os.Getenv("DESKFORGE_TEST_S3_ENDPOINT")
	bucket := os.Getenv("DESKFORGE_TEST_S3_BUCKET")
	access := os.Getenv("DESKFORGE_TEST_S3_ACCESS_KEY")
	secret := os.Getenv("DESKFORGE_TEST_S3_SECRET_KEY")
	if endpoint == "" || bucket == "" || access == "" || secret == "" {
		t.Skip("real S3-compatible service not configured")
	}
	ctx := context.Background()
	prefix := fmt.Sprintf("deskforge-integration-%d", time.Now().UnixNano())
	store, err := NewS3(ctx, S3Config{
		Endpoint:  endpoint,
		Bucket:    bucket,
		Prefix:    prefix,
		AccessKey: access,
		SecretKey: secret,
		Secure:    strings.HasPrefix(endpoint, "https://"),
		PathStyle: true,
	})
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}

	key := "it/artifact.bin"
	contents := []byte("artifact integration payload")
	if _, err := store.Put(ctx, key, bytes.NewReader(contents), int64(len(contents))); err != nil {
		t.Fatalf("Put: %v", err)
	}
	objects, err := store.List(ctx, "it")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objects) != 1 || objects[0].Name != key || objects[0].Size != int64(len(contents)) {
		t.Fatalf("List = %#v, want one %s", objects, key)
	}

	reader, size, err := store.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read = %v, close = %v", readErr, closeErr)
	}
	if !bytes.Equal(got, contents) || size != int64(len(contents)) {
		t.Fatalf("Open = (%q, %d), want (%q, %d)", got, size, contents, len(contents))
	}

	signed, err := store.SignedURL(ctx, key, time.Hour)
	if err != nil {
		t.Fatalf("SignedURL: %v", err)
	}
	if !strings.Contains(signed, "X-Amz-Signature") || !strings.Contains(signed, "response-content-disposition") {
		t.Fatalf("SignedURL = %q, want a signed GET with response overrides", signed)
	}

	if err := store.DeletePrefix(ctx, "it"); err != nil {
		t.Fatalf("DeletePrefix: %v", err)
	}
	objects, err = store.List(ctx, "it")
	if err != nil {
		t.Fatalf("List after delete: %v", err)
	}
	if len(objects) != 0 {
		t.Fatalf("objects remain after delete: %#v", objects)
	}
}

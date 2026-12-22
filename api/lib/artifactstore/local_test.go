package artifactstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLocalRoundTrip(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := NewLocal(root)
	if err != nil {
		t.Fatal(err)
	}

	content := []byte("client artifact payload")
	key := "builds/42/client.zip"
	digest, err := store.Put(ctx, key, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	want := sha256.Sum256(content)
	if digest != hex.EncodeToString(want[:]) {
		t.Fatalf("Put digest = %q, want %x", digest, want)
	}

	objects, err := store.List(ctx, "builds/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objects) != 1 || objects[0].Name != key || objects[0].Size != int64(len(content)) {
		t.Fatalf("List = %+v, want one %s of size %d", objects, key, len(content))
	}

	reader, size, err := store.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(reader)
	if closeErr := reader.Close(); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if size != int64(len(content)) || !bytes.Equal(got, content) {
		t.Fatalf("Open = (%q, %d), want (%q, %d)", got, size, content, len(content))
	}

	// A sibling outside the deleted prefix must survive.
	if _, err := store.Put(ctx, "builds/43/other.zip", strings.NewReader("other"), 5); err != nil {
		t.Fatalf("Put sibling: %v", err)
	}
	if err := store.DeletePrefix(ctx, "builds/42"); err != nil {
		t.Fatalf("DeletePrefix: %v", err)
	}
	if _, _, err := store.Open(ctx, key); err == nil {
		t.Fatal("Open after DeletePrefix succeeded")
	}
	objects, err = store.List(ctx, "builds/")
	if err != nil {
		t.Fatalf("List after delete: %v", err)
	}
	if len(objects) != 1 || objects[0].Name != "builds/43/other.zip" {
		t.Fatalf("List after delete = %+v, want only the sibling", objects)
	}
}

func TestLocalListSkipsNonRegularFiles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := NewLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "builds/real.bin", strings.NewReader("data"), 4); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "builds", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(
		filepath.Join(root, "builds", "real.bin"),
		filepath.Join(root, "builds", "link.bin"),
	); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	objects, err := store.List(ctx, "builds/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objects) != 1 || objects[0].Name != "builds/real.bin" {
		t.Fatalf("List = %+v, want only the regular file", objects)
	}
	if _, _, err := store.Open(ctx, "builds/link.bin"); err == nil {
		t.Fatal("Open followed a symlink")
	}
}

func TestLocalPutRejectsWrongSize(t *testing.T) {
	ctx := context.Background()
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "builds/bad.bin", strings.NewReader("abc"), 10); err == nil {
		t.Fatal("Put with a mismatched size succeeded")
	}
	if _, _, err := store.Open(ctx, "builds/bad.bin"); err == nil {
		t.Fatal("failed Put left a published object")
	}
}

func TestLocalPutRejectsInvalidKey(t *testing.T) {
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", "../outside", "/absolute", "a//b", `a\b`} {
		if _, err := store.Put(context.Background(), key, strings.NewReader("x"), 1); err == nil {
			t.Fatalf("Put(%q) succeeded, want error", key)
		}
	}
}

func TestLocalPutSyncsFileAndDirectory(t *testing.T) {
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previousFile, previousDir := syncFile, syncDir
	t.Cleanup(func() { syncFile, syncDir = previousFile, previousDir })
	var events []string
	syncFile = func(file *os.File) error {
		events = append(events, "file")
		return file.Sync()
	}
	syncDir = func(path string) error {
		events = append(events, "dir:"+filepath.Base(path))
		return nil
	}
	if _, err := store.Put(context.Background(), "builds/42/client.zip", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Put: %v", err)
	}
	want := []string{"file", "dir:42"}
	if !slices.Equal(events, want) {
		t.Fatalf("sync order = %v, want %v (file before rename, directory after)", events, want)
	}
}

func TestLocalListPrefixBoundary(t *testing.T) {
	ctx := context.Background()
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a/b/x", "a/b/y", "a/b-c", "a/bc/d", "top", "top2", "x/yz"} {
		if _, err := store.Put(ctx, key, strings.NewReader("x"), 1); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}
	cases := []struct {
		name   string
		prefix string
		want   []string
	}{
		{"directory prefix excludes siblings", "a/b", []string{"a/b/x", "a/b/y"}},
		{"trailing slash", "a/b/", []string{"a/b/x", "a/b/y"}},
		{"dash sibling excluded", "a/b-c", []string{"a/b-c"}},
		{"nested directory", "a/bc", []string{"a/bc/d"}},
		{"exact object", "top", []string{"top"}},
		// The prefix names no existing path, only its sibling "x/yz" shares
		// the text: a plain string prefix would wrongly return it.
		{"missing prefix excludes text sibling", "x/y", nil},
		{"missing prefix with slash", "x/y/", nil},
		{"empty prefix lists everything", "", []string{"a/b-c", "a/b/x", "a/b/y", "a/bc/d", "top", "top2", "x/yz"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objects, err := store.List(ctx, tc.prefix)
			if err != nil {
				t.Fatalf("List(%q): %v", tc.prefix, err)
			}
			got := make([]string, len(objects))
			for i, object := range objects {
				got[i] = object.Name
			}
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("List(%q) = %v, want %v", tc.prefix, got, want)
			}
		})
	}
}

func TestLocalRejectsSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := NewLocal(root)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Put(ctx, "link/passwd", strings.NewReader("x"), 1); !errors.Is(err, errInvalidKey) {
		t.Fatalf("Put through symlink = %v, want invalid key", err)
	}
	if _, err := store.Put(ctx, "link/sub/passwd", strings.NewReader("x"), 1); !errors.Is(err, errInvalidKey) {
		t.Fatalf("Put through nested symlink = %v, want invalid key", err)
	}
	if _, _, err := store.Open(ctx, "link/secret"); !errors.Is(err, errInvalidKey) {
		t.Fatalf("Open through symlink = %v, want invalid key", err)
	}
	if err := store.DeletePrefix(ctx, "link/secret"); !errors.Is(err, errInvalidKey) {
		t.Fatalf("DeletePrefix through symlink = %v, want invalid key", err)
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "secret" {
			t.Fatalf("symlink escape created %q outside the root", entry.Name())
		}
	}
	if data, err := os.ReadFile(filepath.Join(outside, "secret")); err != nil || string(data) != "secret" {
		t.Fatalf("outside file = %q, %v; want it untouched", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "link")); err != nil {
		t.Fatalf("symlink removed: %v", err)
	}
}

func TestLocalListRejectsIntermediateSymlink(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "sub", "secret"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	store, err := NewLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"link", "link/sub"} {
		objects, err := store.List(ctx, prefix)
		if !errors.Is(err, errInvalidKey) {
			t.Fatalf("List(%q) = (%v, %v), want invalid key", prefix, objects, err)
		}
	}
}

func TestLocalStagingIsHidden(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := NewLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "builds/real.bin", strings.NewReader("data"), 4); err != nil {
		t.Fatalf("Put: %v", err)
	}

	staging := filepath.Join(root, ".staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(staging, ".artifact-partial")
	if err := os.WriteFile(partial, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	objects, err := store.List(ctx, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, object := range objects {
		if strings.HasPrefix(object.Name, ".staging") {
			t.Fatalf("List exposed staging object %q", object.Name)
		}
	}
	if _, _, err := store.Open(ctx, ".staging/.artifact-partial"); !errors.Is(err, errInvalidKey) {
		t.Fatalf("Open staging = %v, want invalid key", err)
	}
	if _, err := store.List(ctx, ".staging"); !errors.Is(err, errInvalidKey) {
		t.Fatalf("List staging = %v, want invalid key", err)
	}
	if err := store.DeletePrefix(ctx, ".staging"); !errors.Is(err, errInvalidKey) {
		t.Fatalf("DeletePrefix staging = %v, want invalid key", err)
	}
	if _, err := os.Stat(partial); err != nil {
		t.Fatalf("staging file removed: %v", err)
	}

	// A completed Put must not leave its staging file behind.
	if err := os.Remove(partial); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "builds/other.bin", strings.NewReader("data"), 4); err != nil {
		t.Fatalf("Put: %v", err)
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging directory left %d entries after Put", len(entries))
	}
}

func TestLocalSweepsStaleStagingFiles(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, ".staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(staging, ".artifact-stale")
	fresh := filepath.Join(staging, ".artifact-fresh")
	for _, path := range []string{stale, fresh} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	if _, err := NewLocal(root); err != nil {
		t.Fatalf("NewLocal: %v", err)
	}

	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale staging file still present: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh staging file swept: %v", err)
	}
}

func TestLocalDeletePrefixAllowsOneTrailingSlash(t *testing.T) {
	ctx := context.Background()
	store, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := "builds/42/client.zip"
	if _, err := store.Put(ctx, key, strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.DeletePrefix(ctx, "builds/42/"); err != nil {
		t.Fatalf("DeletePrefix: %v", err)
	}
	if _, _, err := store.Open(ctx, key); err == nil {
		t.Fatal("object survived DeletePrefix")
	}
}

package artifactstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// stagingDirName is reserved at the store root for in-progress writes. It is
// hidden from List and rejected by key and prefix validation.
const stagingDirName = ".staging"

// stagingMaxAge bounds how long an orphaned staging file is kept.
const stagingMaxAge = 24 * time.Hour

// Local stores artifacts under a filesystem root. Every key is a validated
// relative path; symlinks and non-regular files are never listed or opened.
type Local struct {
	root string
}

// NewLocal roots a local store at dir. The directory need not exist yet:
// writes create it, reads and lists of a missing path are empty. Stale
// staging files from interrupted writes are swept here.
func NewLocal(dir string) (*Local, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("artifactstore: local root is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("artifactstore: resolve local root: %w", err)
	}
	store := &Local{root: abs}
	if err := store.sweepStaging(); err != nil {
		return nil, err
	}
	return store, nil
}

// stagingPath is the reserved directory holding in-progress writes.
func (l *Local) stagingPath() string {
	return filepath.Join(l.root, stagingDirName)
}

// sweepStaging removes staging files left behind by an interrupted Put.
func (l *Local) sweepStaging() error {
	dir := l.stagingPath()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("artifactstore: sweep staging directory: %w", err)
	}
	cutoff := time.Now().Add(-stagingMaxAge)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("artifactstore: sweep staging directory: %w", err)
		}
		if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("artifactstore: sweep staging file: %w", err)
		}
	}
	return nil
}

func (l *Local) path(key string) string {
	return filepath.Join(l.root, filepath.FromSlash(key))
}

// within reports a path that stayed inside the store root after cleaning.
func (l *Local) within(path string) error {
	return containedPath(l.root, path)
}

// containedPath reports whether path lies inside root after cleaning.
func containedPath(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return fmt.Errorf("artifactstore: resolve %q: %w", path, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: escapes the store root", errInvalidKey)
	}
	return nil
}

// withinResolved verifies that path stays inside the store root after
// resolving symlinks. A missing component is appended to its resolved parent,
// so a path that does not exist yet is still checked against the real root; a
// dangling symlink or otherwise unresolvable component is an error.
func (l *Local) withinResolved(path string) error {
	if err := l.within(path); err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(l.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // the root is missing, so nothing under it exists
		}
		return fmt.Errorf("artifactstore: resolve store root: %w", err)
	}
	resolved, err := resolveExistingPath(path)
	if err != nil {
		return err
	}
	return containedPath(root, resolved)
}

// resolveExistingPath resolves symlinks in the longest existing prefix of path
// and appends the components that do not exist yet.
func resolveExistingPath(path string) (string, error) {
	suffix := ""
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, suffix), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("artifactstore: resolve %q: %w", path, err)
		}
		if _, lerr := os.Lstat(path); lerr == nil {
			// The path exists but cannot be resolved, e.g. a dangling symlink.
			return "", fmt.Errorf("artifactstore: resolve %q: %w", path, err)
		} else if !errors.Is(lerr, fs.ErrNotExist) {
			return "", fmt.Errorf("artifactstore: resolve %q: %w", path, lerr)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", fmt.Errorf("artifactstore: resolve %q: %w", path, err)
		}
		suffix = filepath.Join(filepath.Base(path), suffix)
		path = parent
	}
}

// List returns regular files whose relative name starts with prefix. A
// missing path yields an empty result; directories and symlinks are skipped.
func (l *Local) List(ctx context.Context, prefix string) ([]Object, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}
	start := l.root
	if prefix != "" {
		candidate := l.path(prefix)
		for {
			if _, err := os.Lstat(candidate); err == nil {
				start = candidate
				break
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("artifactstore: list %q: %w", prefix, err)
			}
			parent := filepath.Dir(candidate)
			if parent == candidate || l.within(parent) != nil {
				break
			}
			candidate = parent
		}
	}
	// The start path may sit behind an intermediate symlink even though it
	// lexically looks inside the root.
	if err := l.withinResolved(start); err != nil {
		return nil, err
	}
	var objects []Object
	err := filepath.WalkDir(start, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if path == l.stagingPath() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		name, err := filepath.Rel(l.root, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(name)
		if !matchesKeyPrefix(key, prefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		objects = append(objects, Object{Name: key, Size: info.Size()})
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("artifactstore: list %q: %w", prefix, err)
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Name < objects[j].Name })
	return objects, nil
}

// Put writes r atomically under key and returns its SHA-256 hex digest.
func (l *Local) Put(ctx context.Context, key string, r io.Reader, size int64) (string, error) {
	if err := validateKey(key); err != nil {
		return "", err
	}
	if r == nil {
		return "", errors.New("artifactstore: nil reader")
	}
	target := l.path(key)
	if err := l.within(target); err != nil {
		return "", err
	}
	parent := filepath.Dir(target)
	// Resolve before creating anything so a symlinked component cannot make
	// MkdirAll write outside the root, then again after it exists.
	if err := l.withinResolved(parent); err != nil {
		return "", err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("artifactstore: create directory for %q: %w", key, err)
	}
	if err := l.withinResolved(parent); err != nil {
		return "", err
	}
	staging := l.stagingPath()
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return "", fmt.Errorf("artifactstore: create staging directory: %w", err)
	}
	tmp, err := os.CreateTemp(staging, ".artifact-*")
	if err != nil {
		return "", fmt.Errorf("artifactstore: create temporary file for %q: %w", key, err)
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}
	hashed := newHashingReader(r)
	written, err := copyContext(ctx, tmp, hashed)
	if err != nil {
		cleanup()
		return "", fmt.Errorf("artifactstore: write %q: %w", key, err)
	}
	if size >= 0 && written != size {
		cleanup()
		return "", fmt.Errorf("artifactstore: write %q: declared size %d, read %d", key, size, written)
	}
	if err := syncFile(tmp); err != nil {
		cleanup()
		return "", fmt.Errorf("artifactstore: sync %q: %w", key, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("artifactstore: close %q: %w", key, err)
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		cleanup()
		return "", fmt.Errorf("artifactstore: publish %q: %w", key, err)
	}
	if err := syncDir(parent); err != nil {
		return "", fmt.Errorf("artifactstore: sync directory for %q: %w", key, err)
	}
	return hashed.Sum(), nil
}

// syncFile and syncDir are seams for the durability regression test.
var (
	syncFile = func(file *os.File) error { return file.Sync() }
	syncDir  = syncDirectory
)

// syncDirectory flushes a directory entry update after the atomic rename.
// Directory fsync is best-effort where the platform does not support it.
func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		if runtime.GOOS == "windows" {
			return nil
		}
		return err
	}
	return nil
}

// Open returns a regular-file reader for key and the file size.
func (l *Local) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := validateKey(key); err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	path := l.path(key)
	if err := l.withinResolved(path); err != nil {
		return nil, 0, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, 0, fmt.Errorf("artifactstore: open %q: %w", key, err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("artifactstore: open %q: not a regular file", key)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("artifactstore: open %q: %w", key, err)
	}
	return f, info.Size(), nil
}

// DeletePrefix removes the given validated relative prefix (a file or a
// directory). It never accepts an empty prefix, so it cannot wipe the root.
func (l *Local) DeletePrefix(ctx context.Context, prefix string) error {
	rel, err := normalizeDeletePrefix(prefix)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	target := l.path(rel)
	if err := l.withinResolved(target); err != nil {
		return err
	}
	if err := os.RemoveAll(target); err != nil {
		return fmt.Errorf("artifactstore: delete %q: %w", prefix, err)
	}
	return nil
}

// SignedURL is unsupported for a filesystem store.
func (l *Local) SignedURL(context.Context, string, time.Duration) (string, error) {
	return "", ErrSignedURLUnsupported
}

// Package artifactstore abstracts where client-build artifacts and update
// payloads are kept. The local backend stores them on the filesystem; the S3
// backend talks to any S3-compatible object store.
package artifactstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Object is one artifact returned by List. Name is the key relative to the
// store root, using forward slashes. SHA256 is the lowercase hex digest when
// the backend can report it without an extra read: Put always returns it, but
// List may leave it empty.
type Object struct {
	Name   string
	Size   int64
	SHA256 string
}

// Store is the artifact backend contract. Keys and prefixes are relative,
// forward-slash separated paths; implementations reject traversal outside
// their configured root.
type Store interface {
	// List returns the objects under prefix, sorted by Name.
	List(ctx context.Context, prefix string) ([]Object, error)
	// Put stores r under key and returns the lowercase hex SHA-256 digest it
	// computed while reading the stream. size is the expected length, or a
	// negative value when the caller does not know it.
	Put(ctx context.Context, key string, r io.Reader, size int64) (sha256hex string, err error)
	// Open returns the object reader and its size.
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	// DeletePrefix removes every object under the validated relative prefix.
	DeletePrefix(ctx context.Context, prefix string) error
	// SignedURL returns a time-limited GET URL for key, or
	// ErrSignedURLUnsupported when the backend cannot issue one.
	SignedURL(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// ContentTypeForKey is the allowlisted media type for a stored object name:
// markup types such as text/html or image/svg+xml are never echoed from an
// artifact extension.
func ContentTypeForKey(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".json":
		return "application/json"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".zip":
		return "application/zip"
	case ".gz":
		return "application/gzip"
	case ".deb":
		return "application/vnd.debian.binary-package"
	case ".rpm":
		return "application/x-rpm"
	case ".apk":
		return "application/vnd.android.package-archive"
	default:
		return "application/octet-stream"
	}
}

// ContentDispositionForKey builds an attachment header from a sanitized
// filename, so quotes, separators or control bytes in an artifact name cannot
// inject another header parameter.
func ContentDispositionForKey(name string) string {
	safe := make([]rune, 0, len(name))
	for _, char := range name {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9', char == '.', char == '-', char == '_':
			safe = append(safe, char)
		default:
			safe = append(safe, '_')
		}
	}
	filename := strings.Trim(string(safe), ".")
	if filename == "" {
		filename = "download"
	}
	return `attachment; filename="` + filename + `"`
}

// ErrSignedURLUnsupported is returned by backends without presigning support.
var ErrSignedURLUnsupported = errors.New("artifactstore: signed URLs are not supported by this backend")

// errInvalidKey marks a key or prefix that would escape the store root or is
// not a canonical relative path.
var errInvalidKey = errors.New("artifactstore: invalid key")

// validateKey rejects anything that is not a canonical relative key: empty
// keys, absolute paths, backslashes, NUL bytes, empty segments and dot
// segments (which include traversal).
func validateKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: empty", errInvalidKey)
	}
	if strings.ContainsRune(key, '\x00') {
		return fmt.Errorf("%w: NUL byte", errInvalidKey)
	}
	if strings.Contains(key, `\`) {
		return fmt.Errorf("%w: backslash", errInvalidKey)
	}
	if strings.HasPrefix(key, "/") || filepath.IsAbs(key) {
		return fmt.Errorf("%w: absolute path", errInvalidKey)
	}
	segments := strings.Split(key, "/")
	if segments[0] == stagingDirName {
		return fmt.Errorf("%w: reserved staging path", errInvalidKey)
	}
	for _, segment := range segments {
		switch segment {
		case "":
			return fmt.Errorf("%w: empty path segment", errInvalidKey)
		case ".", "..":
			return fmt.Errorf("%w: dot segment", errInvalidKey)
		}
	}
	return nil
}

// validatePrefix checks a list prefix. A list prefix may be empty and may end
// with one slash ("builds/"); every other segment follows validateKey.
func validatePrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if strings.ContainsRune(prefix, '\x00') {
		return fmt.Errorf("%w: NUL byte", errInvalidKey)
	}
	if strings.Contains(prefix, `\`) {
		return fmt.Errorf("%w: backslash", errInvalidKey)
	}
	if strings.HasPrefix(prefix, "/") || filepath.IsAbs(prefix) {
		return fmt.Errorf("%w: absolute path", errInvalidKey)
	}
	segments := strings.Split(prefix, "/")
	if segments[0] == stagingDirName {
		return fmt.Errorf("%w: reserved staging path", errInvalidKey)
	}
	for i, segment := range segments {
		if segment == "" {
			if i == len(segments)-1 {
				continue // a single trailing slash is allowed
			}
			return fmt.Errorf("%w: empty path segment", errInvalidKey)
		}
		if segment == "." || segment == ".." {
			return fmt.Errorf("%w: dot segment", errInvalidKey)
		}
	}
	return nil
}

// matchesKeyPrefix reports whether key belongs to prefix at a path boundary:
// the exact key, any key under a prefix ending in a slash, or any key in the
// directory named by prefix. A plain string prefix would also match siblings
// such as "a/bc" for "a/b".
func matchesKeyPrefix(key, prefix string) bool {
	if !strings.HasPrefix(key, prefix) {
		return false
	}
	if key == prefix || prefix == "" || strings.HasSuffix(prefix, "/") {
		return true
	}
	return key[len(prefix)] == '/'
}

// normalizeDeletePrefix returns a non-empty prefix without at most one
// trailing slash. Refusing an empty prefix keeps DeletePrefix from wiping the
// whole store. Surrounding whitespace, leading slashes and repeated trailing
// slashes are rejected rather than silently trimmed.
func normalizeDeletePrefix(prefix string) (string, error) {
	trimmed := strings.TrimSuffix(prefix, "/")
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty prefix", errInvalidKey)
	}
	if trimmed != strings.TrimSpace(trimmed) {
		return "", fmt.Errorf("%w: surrounding whitespace", errInvalidKey)
	}
	if strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: absolute path", errInvalidKey)
	}
	if strings.HasSuffix(trimmed, "/") {
		return "", fmt.Errorf("%w: empty path segment", errInvalidKey)
	}
	if err := validateKey(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

// hashingReader hashes and counts every byte handed to its consumer.
type hashingReader struct {
	r io.Reader
	h hash.Hash
	n int64
}

func newHashingReader(r io.Reader) *hashingReader {
	return &hashingReader{r: r, h: sha256.New()}
}

func (h *hashingReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if n > 0 {
		if _, werr := h.h.Write(p[:n]); werr != nil {
			return n, werr
		}
		h.n += int64(n)
	}
	return n, err
}

// Sum returns the lowercase hex digest of the bytes read so far.
func (h *hashingReader) Sum() string {
	return hex.EncodeToString(h.h.Sum(nil))
}

// copyContext copies src to dst like io.Copy but stops between reads when the
// context is cancelled.
func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 32*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			written += int64(nw)
			if werr != nil {
				return written, werr
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
		}
		switch rerr {
		case nil:
			continue
		case io.EOF:
			return written, nil
		default:
			return written, rerr
		}
	}
}

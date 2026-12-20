package http

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/acme/autocert"
)

func TestLoggedACMECache(t *testing.T) {
	var logs bytes.Buffer
	cache := loggedACMECache{
		Cache:  autocert.DirCache(t.TempDir()),
		domain: "desk.example.org",
		logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	ctx := context.Background()
	data := []byte("private cache contents")
	for _, key := range []string{cache.domain, cache.domain + "+rsa"} {
		logs.Reset()
		if _, err := cache.Get(ctx, key); !errors.Is(err, autocert.ErrCacheMiss) {
			t.Fatalf("expected cache miss: %v", err)
		}
		if err := cache.Put(ctx, key, data); err != nil {
			t.Fatal(err)
		}
		if got, err := cache.Get(ctx, key); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("cache did not preserve data: %v", err)
		}
		for _, msg := range []string{"ACME certificate cache miss", "ACME certificate obtained and saved", "ACME certificate found in cache"} {
			if !strings.Contains(logs.String(), msg) {
				t.Errorf("missing log %q for %s", msg, key)
			}
		}
		if strings.Contains(logs.String(), string(data)) {
			t.Fatal("private cache contents logged")
		}
	}
	logs.Reset()
	for _, key := range []string{"acme_account+key", cache.domain + "+token", "challenge+http-01"} {
		if _, err := cache.Get(ctx, key); !errors.Is(err, autocert.ErrCacheMiss) {
			t.Fatalf("expected cache miss: %v", err)
		}
		if err := cache.Put(ctx, key, data); err != nil {
			t.Fatal(err)
		}
		if _, err := cache.Get(ctx, key); err != nil {
			t.Fatal(err)
		}
		if err := cache.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if logs.Len() != 0 {
		t.Fatalf("account/challenge cache operations logged: %s", &logs)
	}
}

func TestACMEDomain(t *testing.T) {
	for _, raw := range []string{"example.org", "Desk.Example.ORG", "xn--bcher-kva.example.org"} {
		if _, err := acmeDomain(raw); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{"", "localhost", "https://example.org", "example.org:443", "127.0.0.1", "*.example.org", "bad..example.org", "-bad.example.org", "example.org/path", "example.org\nother.org"} {
		if _, err := acmeDomain(raw); err == nil {
			t.Errorf("accepted invalid hostname %q", raw)
		}
	}
}

func TestHTTPSRedirect(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "http://untrusted.example/admin/?a=b", nil)
		httpsRedirect("desk.example.org").ServeHTTP(w, r)
		if method == http.MethodPost {
			if w.Code != http.StatusBadRequest {
				t.Fatalf("unsafe method redirected: %d", w.Code)
			}
			continue
		}
		if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://desk.example.org/admin/?a=b" {
			t.Fatalf("unexpected redirect: %d %q", w.Code, w.Header().Get("Location"))
		}
	}
}

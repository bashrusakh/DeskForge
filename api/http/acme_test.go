package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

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

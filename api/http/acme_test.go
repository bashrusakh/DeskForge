package http

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

type acmeTestTransport func(*http.Request) (*http.Response, error)

func (f acmeTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type acmeTestLogs struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	reject chan struct{}
}

func (l *acmeTestLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.buf.Write(p)
	if bytes.Contains(p, []byte("ACME CA returned HTTP error")) {
		select {
		case l.reject <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (l *acmeTestLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestACMECAFailureLoggedOnIssueAndRenewal(t *testing.T) {
	for _, state := range []string{"missing", "invalid", "renewal"} {
		t.Run(state, func(t *testing.T) {
			const domain = "desk.example.org"
			logs := &acmeTestLogs{reject: make(chan struct{}, 1)}
			logger := slog.New(slog.NewTextHandler(logs, nil))
			cache := autocert.DirCache(t.TempDir())
			if state != "missing" {
				data := []byte("invalid certificate cache entry")
				if state == "renewal" {
					key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
					if err != nil {
						t.Fatal(err)
					}
					now := time.Now()
					template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{domain}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
					der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
					if err != nil {
						t.Fatal(err)
					}
					private, err := x509.MarshalECPrivateKey(key)
					if err != nil {
						t.Fatal(err)
					}
					data = append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
				}
				if err := cache.Put(t.Context(), domain, data); err != nil {
					t.Fatal(err)
				}
			}
			client := newLoggedACMEClient(domain, logger, &http.Client{Transport: acmeTestTransport(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request", Header: http.Header{"Content-Type": {"application/problem+json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"urn:ietf:params:acme:error:unauthorized","detail":"private CA response"}`)), Request: req}, nil
			})})
			client.DirectoryURL = "https://test-ca.invalid/directory"
			manager := &autocert.Manager{Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist(domain), Cache: loggedACMECache{Cache: cache, domain: domain, logger: logger}, Client: client, RenewBefore: 2 * time.Hour}
			cert, err := manager.GetCertificate(&tls.ClientHelloInfo{ServerName: domain, CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}})
			if state == "renewal" {
				if err != nil || cert == nil {
					t.Fatalf("cached certificate should remain usable: %v", err)
				}
			} else if err == nil {
				t.Fatal("certificate issuance unexpectedly succeeded")
			}
			select {
			case <-logs.reject:
			case <-time.After(5 * time.Second):
				t.Fatal("CA failure not logged")
			}
			output := logs.String()
			if !strings.Contains(output, "ACME CA request started") || !strings.Contains(output, "status=400") || strings.Contains(output, "private CA response") {
				t.Fatalf("unexpected ACME log: %s", output)
			}
		})
	}
}

func TestLoggedACMETransportPreservesResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		invalid    bool
	}{
		{"invalid", `{"status":"invalid","token":"private-token"}`, true},
		{"valid", `{"status":"valid","token":"private-token"}`, false},
		{"oversized", `{"status":"invalid","token":"` + strings.Repeat("x", acmeLogResponseLimit) + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			client := newLoggedACMEClient("desk.example.org", slog.New(slog.NewTextHandler(&logs, nil)), &http.Client{Transport: acmeTestTransport(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: req}, nil
			})})
			res, err := client.HTTPClient.Get("https://test-ca.invalid/private-token")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := res.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if string(body) != tc.body || res.StatusCode != http.StatusOK {
				t.Fatal("ACME response changed")
			}
			if strings.Contains(logs.String(), "ACME CA reported invalid status") != tc.invalid || strings.Contains(logs.String(), "private-token") {
				t.Fatalf("unexpected ACME log: %s", &logs)
			}
		})
	}
}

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

func TestHTTPSNextProtos(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured []string
		http2      bool
		want       []string
	}{
		{"autocert defaults", []string{"h2", "http/1.1", "acme-tls/1"}, true, []string{"h2", "http/1.1", "acme-tls/1"}},
		{"adds http protocols after acme", []string{"acme-tls/1"}, true, []string{"acme-tls/1", "h2", "http/1.1"}},
		{"drops h2 when disabled", []string{"h2", "acme-tls/1"}, false, []string{"acme-tls/1", "http/1.1"}},
		{"keeps existing order", []string{"http/1.1", "acme-tls/1"}, true, []string{"http/1.1", "acme-tls/1", "h2"}},
		{"empty", nil, true, []string{"h2", "http/1.1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := httpsNextProtos(tc.configured, tc.http2)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("httpsNextProtos(%v, %v) = %v, want %v", tc.configured, tc.http2, got, tc.want)
			}
			if !slices.Contains(got, "http/1.1") {
				t.Fatalf("HTTP/1.1 missing from %v", got)
			}
			if tc.http2 != slices.Contains(got, "h2") {
				t.Fatalf("h2 presence does not match http2=%v in %v", tc.http2, got)
			}
			if slices.Contains(tc.configured, "acme-tls/1") && !slices.Contains(got, "acme-tls/1") {
				t.Fatalf("ACME challenge protocol dropped from %v", got)
			}
		})
	}
}

func TestTLSHandshakeTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		server *http.Server
		want   time.Duration
	}{
		{"none", &http.Server{}, 0},
		{"read header only", &http.Server{ReadHeaderTimeout: 5 * time.Second}, 5 * time.Second},
		{"smallest positive", &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 4 * time.Second}, 3 * time.Second},
		{"negative ignored", &http.Server{ReadHeaderTimeout: -1, ReadTimeout: 2 * time.Second}, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tlsHandshakeTimeout(tc.server); got != tc.want {
				t.Fatalf("tlsHandshakeTimeout = %v, want %v", got, tc.want)
			}
		})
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

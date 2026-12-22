package http

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"rustdesk-server/api/global"
)

const acmeCacheDir = "/app/data/acme"

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type loggedACMECache struct {
	autocert.Cache
	domain string
	logger *slog.Logger
}

func (c loggedACMECache) isCertificate(key string) bool {
	// autocert uses the hostname for ECDSA and hostname+rsa for RSA;
	// account keys and challenge tokens must not enter the certificate log.
	return key == c.domain || key == c.domain+"+rsa"
}

func (c loggedACMECache) Get(ctx context.Context, key string) ([]byte, error) {
	data, err := c.Cache.Get(ctx, key)
	if c.isCertificate(key) {
		switch {
		case errors.Is(err, autocert.ErrCacheMiss):
			c.logger.Info("ACME certificate cache miss; requesting certificate if required", "domain", c.domain)
		case err != nil:
			c.logger.Warn("ACME certificate cache read failed", "domain", c.domain, "error", err)
		default:
			c.logger.Info("ACME certificate found in cache; validating", "domain", c.domain)
		}
	}
	return data, err
}

func (c loggedACMECache) Put(ctx context.Context, key string, data []byte) error {
	err := c.Cache.Put(ctx, key, data)
	if c.isCertificate(key) {
		if err != nil {
			c.logger.Error("ACME certificate cache write failed", "domain", c.domain, "error", err)
		} else {
			c.logger.Info("ACME certificate obtained and saved", "domain", c.domain)
		}
	}
	return err
}

type loggedACMETransport struct {
	next   http.RoundTripper
	domain string
	logger *slog.Logger
}

func (t loggedACMETransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	t.logger.Info("ACME CA request started", "domain", t.domain, "method", req.Method)
	res, err := t.next.RoundTrip(req)
	if err != nil {
		t.logger.Warn("ACME CA request failed", "domain", t.domain, "error", err, "duration", time.Since(start))
		return res, err
	}
	if res.StatusCode >= http.StatusBadRequest {
		t.logger.Warn("ACME CA returned HTTP error", "domain", t.domain, "status", res.StatusCode, "duration", time.Since(start))
	}
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.Body != nil {
		res.Body = &loggedACMEResponse{ReadCloser: res.Body, domain: t.domain, logger: t.logger, inspectJSON: mediaType == "application/json" || mediaType == "application/problem+json"}
	}
	return res, nil
}

const acmeLogResponseLimit = 32 * 1024

// ACME can report an invalid order or authorization in an HTTP 200 response.
// Observe only bounded JSON already consumed by autocert, never its raw body.
type loggedACMEResponse struct {
	io.ReadCloser
	domain      string
	logger      *slog.Logger
	inspectJSON bool
	data        []byte
	truncated   bool
}

func (r *loggedACMEResponse) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if r.inspectJSON && !r.truncated {
		if n > acmeLogResponseLimit-len(r.data) {
			r.data = nil
			r.truncated = true
		} else {
			r.data = append(r.data, p[:n]...)
		}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		r.logger.Warn("ACME CA response read failed", "domain", r.domain, "error", err)
	}
	return n, err
}

func (r *loggedACMEResponse) Close() error {
	var result struct{ Status string }
	if r.inspectJSON && !r.truncated && json.Unmarshal(r.data, &result) == nil && result.Status == acme.StatusInvalid {
		r.logger.Warn("ACME CA reported invalid status", "domain", r.domain, "status", result.Status)
	}
	r.data = nil
	return r.ReadCloser.Close()
}

func newLoggedACMEClient(domain string, logger *slog.Logger, base *http.Client) *acme.Client {
	client := *base
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = loggedACMETransport{next: transport, domain: domain, logger: logger}
	return &acme.Client{DirectoryURL: autocert.DefaultACMEDirectory, HTTPClient: &client}
}

func acmeDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	if len(domain) > 253 || !strings.Contains(domain, ".") || net.ParseIP(domain) != nil {
		return "", errors.New("DESKFORGE_DOMAIN must be a public DNS hostname without scheme or port")
	}
	for _, label := range strings.Split(domain, ".") {
		if !dnsLabel.MatchString(label) {
			return "", errors.New("DESKFORGE_DOMAIN must be a public DNS hostname without scheme or port")
		}
	}
	return domain, nil
}

func httpsRedirect(domain string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "HTTPS required", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "https://"+domain+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

func runACME(handler http.Handler, rawDomain string, restart <-chan struct{}) error {
	domain, err := acmeDomain(rawDomain)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(acmeCacheDir, 0700); err != nil {
		return fmt.Errorf("certificate cache: %w", err)
	}
	manager := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(domain),
		Cache:      loggedACMECache{Cache: autocert.DirCache(acmeCacheDir), domain: domain, logger: global.Logger},
		Client:     newLoggedACMEClient(domain, global.Logger, http.DefaultClient),
	}
	httpServer := &http.Server{
		Handler:           manager.HTTPHandler(httpsRedirect(domain)),
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
	tlsServer := &http.Server{
		Handler:           handler,
		TLSConfig:         manager.TLSConfig(),
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
	tlsServer.TLSConfig.MinVersion = tls.VersionTLS12
	getCertificate := tlsServer.TLSConfig.GetCertificate
	var certificateReady sync.Once
	tlsServer.TLSConfig.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if !strings.EqualFold(hello.ServerName, domain) {
			return nil, errors.New("unconfigured TLS hostname")
		}
		cert, err := getCertificate(hello)
		if err == nil && !(len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto) {
			certificateReady.Do(func() {
				global.Logger.Info("HTTPS certificate ready", "domain", domain, "expires", cert.Leaf.NotAfter)
			})
		}
		return cert, err
	}

	// Serve, unlike ServeTLS, does not add the HTTP ALPN protocols.
	tlsServer.TLSConfig = tlsServer.TLSConfig.Clone()
	http2 := tlsServer.Protocols == nil || tlsServer.Protocols.HTTP2()
	tlsServer.TLSConfig.NextProtos = httpsNextProtos(tlsServer.TLSConfig.NextProtos, http2)

	plain, err := net.Listen("tcp", ":80")
	if err != nil {
		return fmt.Errorf("HTTP challenge listener: %w", err)
	}
	defer plain.Close()
	secure, err := net.Listen("tcp", ":443")
	if err != nil {
		return fmt.Errorf("HTTPS listener: %w", err)
	}
	defer secure.Close()
	// Handshake before the HTTP server accepts a connection so failed
	// handshakes stay out of its ErrorLog.
	tlsListener := newHandshakeListener(secure, tlsServer.TLSConfig, tlsHandshakeTimeout(tlsServer), global.Logger, tlsServer.ErrorLog)
	defer tlsListener.Close()
	global.Logger.Info("Standalone HTTPS listeners ready; certificate is resolved on first TLS handshake", "domain", domain, "http", plain.Addr(), "https", secure.Addr())

	errs := make(chan error, 2)
	go func() { errs <- httpServer.Serve(plain) }()
	go func() { errs <- tlsServer.Serve(tlsListener) }()
	defer httpServer.Close()
	defer tlsServer.Close()
	select {
	case err := <-errs:
		return err
	case <-restart:
		return drainServers(httpServer, tlsServer)
	}
}

// tlsHandshakeTimeout mirrors net/http's TLS handshake deadline: the smallest
// positive of the server's read-header, read and write timeouts.
func tlsHandshakeTimeout(server *http.Server) time.Duration {
	var timeout time.Duration
	for _, candidate := range [...]time.Duration{server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout} {
		if candidate > 0 && (timeout == 0 || candidate < timeout) {
			timeout = candidate
		}
	}
	return timeout
}

// httpsNextProtos returns the ALPN protocols advertised on the HTTPS
// listener: the configured entries plus HTTP/2 when enabled and HTTP/1.1.
// Existing entries keep their order, so the ACME TLS-ALPN challenge protocol
// stays advertised.
func httpsNextProtos(configured []string, http2 bool) []string {
	next := make([]string, 0, len(configured)+2)
	for _, proto := range configured {
		if proto == "h2" && !http2 {
			continue
		}
		next = append(next, proto)
	}
	if http2 && !slices.Contains(next, "h2") {
		next = append(next, "h2")
	}
	if !slices.Contains(next, "http/1.1") {
		next = append(next, "http/1.1")
	}
	return next
}

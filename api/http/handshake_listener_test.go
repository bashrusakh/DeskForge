package http

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func pendingHandshakes(listener *handshakeListener) int {
	listener.mu.Lock()
	defer listener.mu.Unlock()
	return len(listener.pending)
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"example.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

// failHandshake connects, sends payload and closes, so the listener sees a
// handshake it cannot complete.
func failHandshake(t *testing.T, listener *handshakeListener, payload string) {
	t.Helper()
	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := io.WriteString(raw, payload); err != nil {
		t.Fatal(err)
	}
}

func newTestHandshakeListener(t *testing.T, config *tls.Config, timeout time.Duration, logger *slog.Logger) *handshakeListener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := newHandshakeListener(inner, config, timeout, logger, nil)
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestHandshakeListenerServesTLS(t *testing.T) {
	certificate, roots := testCertificate(t)
	for _, tc := range []struct {
		name      string
		transport *http.Transport
		wantMajor int
	}{
		{"http1", &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}, 1},
		{"http2", &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := &tls.Config{Certificates: []tls.Certificate{certificate}, NextProtos: []string{"h2", "http/1.1"}}
			listener := newTestHandshakeListener(t, config, 5*time.Second, nil)
			var sawTLS atomic.Bool
			server := &http.Server{
				TLSConfig: config,
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sawTLS.Store(r.TLS != nil)
					_, _ = io.WriteString(w, "ok")
				}),
			}
			go func() { _ = server.Serve(listener) }()
			t.Cleanup(func() { _ = server.Close() })

			defer tc.transport.CloseIdleConnections()
			response, err := (&http.Client{Transport: tc.transport}).Get("https://" + listener.Addr().String() + "/")
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != "ok" || response.ProtoMajor != tc.wantMajor {
				t.Fatalf("got %q over %s, want ok over HTTP/%d", body, response.Proto, tc.wantMajor)
			}
			if !sawTLS.Load() {
				t.Fatal("handler request has no TLS state")
			}
		})
	}
}

func TestHandshakeListenerOffersACMEChallengeProtocol(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}, NextProtos: []string{"h2", "http/1.1", "acme-tls/1"}}
	listener := newTestHandshakeListener(t, config, 5*time.Second, nil)

	conn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"acme-tls/1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := conn.ConnectionState().NegotiatedProtocol; got != "acme-tls/1" {
		t.Fatalf("negotiated protocol %q, want acme-tls/1", got)
	}
}

func TestHandshakeListenerHandshakeFailures(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{
		NextProtos: []string{"h2", "http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != "example.com" {
				return nil, errors.New("unconfigured TLS hostname")
			}
			return &certificate, nil
		},
	}
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	listener := newTestHandshakeListener(t, config, 5*time.Second, logger)

	if conn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, ServerName: "wrong.example.com"}); err == nil {
		conn.Close()
		t.Fatal("handshake with an unconfigured hostname succeeded")
	}
	eventually(t, "first failed handshake", func() bool { return listener.handshakeFailures() == 1 })

	failHandshake(t, listener, "this is not a TLS record")
	eventually(t, "second failed handshake", func() bool { return listener.handshakeFailures() == 2 })

	if logs.String() != "" {
		t.Fatalf("handshake failures logged at info level: %s", logs.String())
	}
}

func TestHandshakeListenerDebugSummary(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	listener := newTestHandshakeListener(t, config, 5*time.Second, logger)

	failHandshake(t, listener, "garbage")
	eventually(t, "first failed handshake", func() bool { return listener.handshakeFailures() == 1 })
	failHandshake(t, listener, "garbage")
	eventually(t, "second failed handshake", func() bool { return listener.handshakeFailures() == 2 })

	// Within one interval only the first failure is summarized, and the
	// summary carries the count, not the per-connection error.
	eventually(t, "debug summary", func() bool { return strings.Contains(logs.String(), "TLS handshake failures") })
	if got := strings.Count(logs.String(), "TLS handshake failures"); got != 1 {
		t.Fatalf("got %d debug summaries, want 1: %s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "count=1") {
		t.Fatalf("debug summary lacks the failure count: %s", logs.String())
	}
}

func TestHandshakeListenerHandshakeTimeout(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	listener := newTestHandshakeListener(t, config, 100*time.Millisecond, logger)

	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	start := time.Now()
	if err := raw.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, raw); err != nil {
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			t.Fatal("stalled handshake was not closed after the timeout")
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("stalled handshake closed after %v, want about 100ms", elapsed)
	}
	eventually(t, "timed-out handshake counted", func() bool { return listener.handshakeFailures() == 1 })
	if logs.String() != "" {
		t.Fatalf("handshake timeout logged at info level: %s", logs.String())
	}
}

func TestHandshakeListenerHandshakeDoesNotBlockAccept(t *testing.T) {
	certificate, roots := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	listener := newTestHandshakeListener(t, config, time.Hour, nil)

	stalled, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	eventually(t, "pending handshake", func() bool { return pendingHandshakes(listener) == 1 })

	// A second client must complete its handshake while the first is stalled.
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", listener.Addr().String(), &tls.Config{RootCAs: roots})
	if err != nil {
		t.Fatalf("second handshake blocked behind a stalled client: %v", err)
	}
	defer conn.Close()

	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = accepted.Close()
}

func TestHandshakeListenerAcceptsError(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	listener := newTestHandshakeListener(t, config, time.Second, nil)

	if err := listener.inner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := listener.Accept(); err == nil {
		t.Fatal("Accept did not report the listener error")
	}
}

type temporaryAcceptError struct{}

func (temporaryAcceptError) Error() string   { return "temporary accept failure" }
func (temporaryAcceptError) Timeout() bool   { return false }
func (temporaryAcceptError) Temporary() bool { return true }

// flakyListener fails the first Accept with a temporary error, then delegates
// to the wrapped listener.
type flakyListener struct {
	net.Listener
	once sync.Once
	err  error
}

func (l *flakyListener) Accept() (net.Conn, error) {
	var err error
	l.once.Do(func() { err = l.err })
	if err != nil {
		return nil, err
	}
	return l.Listener.Accept()
}

func TestHandshakeListenerRetriesTemporaryAcceptError(t *testing.T) {
	certificate, roots := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	errorLog := log.New(&logs, "", 0)
	listener := newHandshakeListener(&flakyListener{Listener: inner, err: temporaryAcceptError{}}, config, 5*time.Second, nil, errorLog)
	t.Cleanup(func() { _ = listener.Close() })

	// The accept loop must survive the temporary error and keep serving.
	client, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{RootCAs: roots})
	if err != nil {
		t.Fatalf("handshake after a temporary accept error: %v", err)
	}
	defer client.Close()
	accepted := make(chan net.Conn, 1)
	acceptErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- conn
	}()
	select {
	case conn := <-accepted:
		_ = conn.Close()
	case err := <-acceptErr:
		t.Fatalf("Accept after a temporary accept error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("listener stopped serving after a temporary accept error")
	}

	eventually(t, "temporary accept error in the error log", func() bool {
		return strings.Contains(logs.String(), "HTTPS listener accept error")
	})
}

func TestHandshakeListenerCloseDoesNotWaitForCertificateResolution(t *testing.T) {
	certificate, _ := testCertificate(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	config := &tls.Config{
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			close(entered)
			<-release
			return &certificate, nil
		},
	}
	listener := newTestHandshakeListener(t, config, time.Hour, nil)

	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	clientDone := make(chan error, 1)
	go func() {
		client := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, ServerName: "example.com"})
		clientDone <- client.Handshake()
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handshake did not reach certificate resolution")
	}

	// Close must return even though the handshake cannot be canceled.
	closed := make(chan error, 1)
	go func() { closed <- listener.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		close(release) // let the stuck handshake finish so cleanup does not hang
		t.Fatal("Close blocked on certificate resolution")
	}

	if pending := pendingHandshakes(listener); pending != 1 {
		t.Fatalf("pending handshakes after Close = %d, want 1", pending)
	}

	close(release)
	eventually(t, "stuck handshake to finish", func() bool { return pendingHandshakes(listener) == 0 })
	if got := listener.handshakeFailures(); got != 0 {
		t.Fatalf("shutdown-aborted handshake counted as a failure: %d", got)
	}
	select {
	case err := <-clientDone:
		if err == nil {
			t.Fatal("client handshake succeeded after the listener closed its connection")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client connection was not closed")
	}
}

func TestHandshakeListenerCloseAbortsPendingHandshake(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	listener := newTestHandshakeListener(t, config, time.Hour, nil)

	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	acceptErr := make(chan error, 1)
	go func() {
		_, err := listener.Accept()
		acceptErr <- err
	}()
	eventually(t, "pending handshake", func() bool { return pendingHandshakes(listener) == 1 })

	closed := make(chan error, 1)
	go func() { closed <- listener.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not return")
	}
	select {
	case err := <-acceptErr:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept after Close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Accept was not unblocked by Close")
	}

	if err := raw.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, raw); err != nil {
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			t.Fatal("pending handshake was not aborted by Close")
		}
	}
	if got := listener.handshakeFailures(); got != 0 {
		t.Fatalf("shutdown aborted handshake counted as a failure: %d", got)
	}
}

func TestHandshakeListenerKeepsServerErrorLog(t *testing.T) {
	certificate, roots := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}, NextProtos: []string{"http/1.1"}}
	listener := newTestHandshakeListener(t, config, 5*time.Second, nil)

	var logs lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError}))
	server := &http.Server{
		TLSConfig: config,
		Handler:   http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom-marker") }),
		ErrorLog:  slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	failHandshake(t, listener, "garbage")
	eventually(t, "failed handshake", func() bool { return listener.handshakeFailures() == 1 })
	if logs.String() != "" {
		t.Fatalf("handshake failure reached the server error log: %s", logs.String())
	}

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	if response, err := client.Get("https://" + listener.Addr().String() + "/"); err == nil {
		response.Body.Close()
	}
	eventually(t, "handler panic in the server error log", func() bool {
		return strings.Contains(logs.String(), "boom-marker")
	})
}

func TestHandshakeListenerPlaintextHTTPHint(t *testing.T) {
	certificate, _ := testCertificate(t)
	config := &tls.Config{Certificates: []tls.Certificate{certificate}}
	listener := newTestHandshakeListener(t, config, 5*time.Second, nil)

	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := io.WriteString(raw, "GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := raw.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(response), "HTTP/1.0 400") {
		t.Fatalf("plaintext HTTP client did not receive a 400 hint: %q", response)
	}
	eventually(t, "plaintext HTTP handshake failure", func() bool { return listener.handshakeFailures() == 1 })
}

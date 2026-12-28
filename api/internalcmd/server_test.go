package internalcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

type fakeHandler struct {
	mu            sync.Mutex
	managed       bool
	deployAllow   bool
	err           error
	guids         []string
	deployCalls   []DeployPolicy
	consumeAnswer model.DeployConsumeAnswer
	consumeErr    error
	consumeCalls  []DeployConsume
}

func (f *fakeHandler) ManagedRegistration(_ context.Context, guid string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.guids = append(f.guids, guid)
	return f.managed, f.err
}

// Admission keeps the peer-policy fake complete; admission
// behavior is covered by the dedicated fake in admission_test.go.
func (f *fakeHandler) Admission(_ context.Context, _ string, _ uint, _ model.AccessRoute, _, _ string) (model.AdmissionAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return model.AdmissionAnswer{}, f.err
}

func (f *fakeHandler) DeployPolicy(_ context.Context, id, uuidHex, pkHex string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deployCalls = append(f.deployCalls, DeployPolicy{Id: id, UuidHex: uuidHex, PkHex: pkHex})
	return f.deployAllow, f.err
}

func (f *fakeHandler) DeployConsume(_ context.Context, id, uuidHex, pkHex string) (model.DeployConsumeAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consumeCalls = append(f.consumeCalls, DeployConsume{Id: id, UuidHex: uuidHex, PkHex: pkHex})
	return f.consumeAnswer, f.consumeErr
}

func (f *fakeHandler) set(managed bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.managed, f.err = managed, err
}

func (f *fakeHandler) lastGuid() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.guids) == 0 {
		return ""
	}
	return f.guids[len(f.guids)-1]
}

// stubbornHandler ignores context cancellation and blocks until released, so
// tests can prove the server frees slots on its own deadline.
type stubbornHandler struct {
	started chan struct{}
	release chan struct{}
}

func newStubbornHandler() *stubbornHandler {
	return &stubbornHandler{
		started: make(chan struct{}, 2*maxConcurrentConnections),
		release: make(chan struct{}),
	}
}

func (h *stubbornHandler) ManagedRegistration(_ context.Context, _ string) (bool, error) {
	h.started <- struct{}{}
	<-h.release
	return true, nil
}

func (h *stubbornHandler) Admission(_ context.Context, _ string, _ uint, _ model.AccessRoute, _, _ string) (model.AdmissionAnswer, error) {
	return model.AdmissionAnswer{}, nil
}

func (h *stubbornHandler) DeployPolicy(_ context.Context, _, _, _ string) (bool, error) {
	h.started <- struct{}{}
	<-h.release
	return true, nil
}

func (h *stubbornHandler) DeployConsume(_ context.Context, _, _, _ string) (model.DeployConsumeAnswer, error) {
	h.started <- struct{}{}
	<-h.release
	return model.DeployConsumeAnswer{Version: 1, Allow: false}, nil
}

type recordingLogger struct {
	mu       sync.Mutex
	messages []string
}

func (l *recordingLogger) Debug(msg string, args ...any) { l.record(append([]any{msg}, args...)...) }
func (l *recordingLogger) Warn(msg string, args ...any)  { l.record(append([]any{msg}, args...)...) }

func (l *recordingLogger) record(args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.messages = append(l.messages, fmt.Sprint(args...))
}

func (l *recordingLogger) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.messages...)
}

// startTestServer serves on an ephemeral loopback port and stops at cleanup.
func startTestServer(t *testing.T, handler Handler, logger Logger) string {
	t.Helper()
	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := NewServer(handler, logger)
	go func() { _ = server.Serve(listener) }()
	return listener.Addr().String()
}

// dial opens a test connection with a bounded deadline.
func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		_ = conn.Close()
		t.Fatalf("set deadline: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// exchange sends one request over a half-closed connection and returns the
// complete response (empty when the server answers nothing).
func exchange(t *testing.T, addr, request string) string {
	t.Helper()
	conn := dial(t, addr)
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write: %v", err)
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.CloseWrite(); err != nil {
			t.Fatalf("close write: %v", err)
		}
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(response)
}

func TestListenBindsLoopbackOnly(t *testing.T) {
	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("address %v is not TCP", listener.Addr())
	}
	if addr.IP.IsUnspecified() || !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("listener bound %v, want 127.0.0.1", addr)
	}
}

func TestServerResponses(t *testing.T) {
	handler := &fakeHandler{}
	logger := &recordingLogger{}
	addr := startTestServer(t, handler, logger)
	valid := "peer-policy " + testGuid + " -"
	cases := []struct {
		name    string
		request string
		managed bool
		err     error
		want    string
	}{
		{"managed", valid, true, nil, responseManaged},
		{"unmanaged", valid, false, nil, responseUnmanaged},
		{"handler error", valid, false, errors.New("database unavailable"), responseError},
		{"unknown command", "peer-get " + testGuid + " -", false, nil, ""},
		{"command prefix", "peer-policyx " + testGuid + " -", false, nil, ""},
		{"command only", "peer-policy", false, nil, responseError},
		{"malformed command", "peer-policy nope", false, nil, responseError},
		{"missing uuid", "peer-policy " + testGuid, false, nil, responseError},
		{"malformed uuid", "peer-policy " + testGuid + " zz", false, nil, responseError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler.set(tc.managed, tc.err)
			if got := exchange(t, addr, tc.request); got != tc.want {
				t.Fatalf("response = %q, want %q", got, tc.want)
			}
		})
	}
	if got := handler.lastGuid(); got != testGuid {
		t.Fatalf("handler saw guid %q, want %q", got, testGuid)
	}
	for _, message := range logger.all() {
		if strings.Contains(message, testGuid) || strings.Contains(message, "database unavailable") {
			t.Fatalf("log message leaks a request value: %q", message)
		}
	}
}

func TestServerEmptyResponseForUnknownCommand(t *testing.T) {
	addr := startTestServer(t, &fakeHandler{managed: true}, nil)
	if got := exchange(t, addr, "help"); got != "" {
		t.Fatalf("response = %q, want empty", got)
	}
}

func TestServerNilHandlerFailsClosed(t *testing.T) {
	addr := startTestServer(t, nil, nil)
	if got := exchange(t, addr, "peer-policy "+testGuid+" -"); got != responseError {
		t.Fatalf("response = %q, want %q", got, responseError)
	}
}

func TestServerOneCommandPerConnection(t *testing.T) {
	addr := startTestServer(t, &fakeHandler{managed: true}, nil)
	conn := dial(t, addr)
	request := "peer-policy " + testGuid + " -\n"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write: %v", err)
	}
	first, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read first response: %v", err)
	}
	if string(first) != responseManaged {
		t.Fatalf("first response = %q, want %q", first, responseManaged)
	}
	// The server closed the connection after one exchange; a second command
	// must not produce another response.
	if _, err := io.WriteString(conn, request); err == nil {
		second, _ := io.ReadAll(conn)
		if len(second) != 0 {
			t.Fatalf("second response = %q, want none", second)
		}
	}
}

// TestServerSplitWrite proves a request split across writes is assembled.
func TestServerSplitWrite(t *testing.T) {
	addr := startTestServer(t, &fakeHandler{managed: true}, nil)
	conn := dial(t, addr)
	request := "peer-policy " + testGuid + " -"
	for _, part := range []string{request[:12], request[12:30], request[30:]} {
		if _, err := io.WriteString(conn, part); err != nil {
			t.Fatalf("write %q: %v", part, err)
		}
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("connection %T is not TCP", conn)
	}
	if err := tcp.CloseWrite(); err != nil {
		t.Fatalf("close write: %v", err)
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(response) != responseManaged {
		t.Fatalf("response = %q, want %q", response, responseManaged)
	}
}

// TestServerNewlineTerminated proves a single trailing newline terminates a
// request without a half-close.
func TestServerNewlineTerminated(t *testing.T) {
	addr := startTestServer(t, &fakeHandler{managed: true}, nil)
	conn := dial(t, addr)
	if _, err := io.WriteString(conn, "peer-policy "+testGuid+" -\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(response) != responseManaged {
		t.Fatalf("response = %q, want %q", response, responseManaged)
	}
}

// TestServerTrailingBytesAfterTerminator proves bytes after the terminator
// are rejected instead of parsed as part of the request.
func TestServerTrailingBytesAfterTerminator(t *testing.T) {
	addr := startTestServer(t, &fakeHandler{managed: true}, nil)
	conn := dial(t, addr)
	if _, err := io.WriteString(conn, "peer-policy "+testGuid+" -\npeer-policy "+testGuid+" -"); err != nil {
		t.Fatalf("write: %v", err)
	}
	response, _ := io.ReadAll(conn)
	if len(response) != 0 {
		t.Fatalf("response = %q, want empty", response)
	}
}

func TestServerOversizedRequestGetsEmptyResponse(t *testing.T) {
	addr := startTestServer(t, &fakeHandler{managed: true}, nil)
	request := "peer-policy " + testGuid + " " + strings.Repeat("a", MaxRequestBytes)
	if len(request) <= MaxRequestBytes {
		t.Fatalf("test request is %d bytes, want over %d", len(request), MaxRequestBytes)
	}
	conn := dial(t, addr)
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The server stops at the 1024-byte cap and closes with the rest still
	// queued, so a reset instead of EOF is acceptable; no bytes may have been
	// answered.
	response, _ := io.ReadAll(conn)
	if len(response) != 0 {
		t.Fatalf("response = %q, want empty", response)
	}
}

// switchHandler blocks until the context deadline while block is set, and
// answers managed otherwise.
type switchHandler struct {
	mu    sync.Mutex
	block bool
}

func (h *switchHandler) setBlock(block bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.block = block
}

func (h *switchHandler) ManagedRegistration(ctx context.Context, _ string) (bool, error) {
	h.mu.Lock()
	block := h.block
	h.mu.Unlock()
	if block {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return true, nil
}

func (h *switchHandler) Admission(_ context.Context, _ string, _ uint, _ model.AccessRoute, _, _ string) (model.AdmissionAnswer, error) {
	return model.AdmissionAnswer{
		AccessDecision: model.AccessDecision{Allow: true, Reason: model.AccessReasonOwnDevice},
	}, nil
}

func (h *switchHandler) DeployPolicy(_ context.Context, _, _, _ string) (bool, error) {
	return true, nil
}

func (h *switchHandler) DeployConsume(_ context.Context, _, _, _ string) (model.DeployConsumeAnswer, error) {
	return model.DeployConsumeAnswer{Version: 1, Allow: true}, nil
}

// TestServerHandlerTimeout proves the handler runs under a context deadline
// and that a timed-out lookup answers ERROR and leaves the server usable.
func TestServerHandlerTimeout(t *testing.T) {
	handler := &switchHandler{block: true}
	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	server := NewServer(handler, nil)
	server.timeout = 50 * time.Millisecond
	go func() { _ = server.Serve(listener) }()
	addr := listener.Addr().String()

	start := time.Now()
	if got := exchange(t, addr, "peer-policy "+testGuid+" -"); got != responseError {
		t.Fatalf("response = %q, want %q", got, responseError)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %v, want about 50ms", elapsed)
	}
	handler.setBlock(false)
	if got := exchange(t, addr, "peer-policy "+testGuid+" -"); got != responseManaged {
		t.Fatalf("response after timeout = %q, want %q", got, responseManaged)
	}
}

// TestServerHandlerTimeoutFreesSlot proves slots are released at the context
// deadline even when the handler never observes cancellation: every slot is
// occupied by a handler still blocked on release, yet a new connection is
// accepted after the deadline.
func TestServerHandlerTimeoutFreesSlot(t *testing.T) {
	handler := newStubbornHandler()
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(handler.release) }) })

	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := NewServer(handler, nil)
	server.timeout = 50 * time.Millisecond
	go func() { _ = server.Serve(listener) }()
	addr := listener.Addr().String()

	conns := make([]net.Conn, 0, maxConcurrentConnections)
	for i := 0; i < maxConcurrentConnections; i++ {
		conn := dial(t, addr)
		conns = append(conns, conn)
		if _, err := io.WriteString(conn, "peer-policy "+testGuid+" -\n"); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	for i := 0; i < maxConcurrentConnections; i++ {
		select {
		case <-handler.started:
		case <-time.After(2 * time.Second):
			t.Fatal("handler did not start")
		}
	}
	for _, conn := range conns {
		response, _ := io.ReadAll(conn)
		if string(response) != responseError {
			t.Fatalf("response = %q, want %q", response, responseError)
		}
	}
	// All handlers are still blocked on release, so only the deadline can
	// have freed the slots.
	waitForHandlerStart(t, addr, handler)
}

// waitForHandlerStart dials until the server accepts and starts a handler.
// The slot release follows the response write, so retry briefly.
func waitForHandlerStart(t *testing.T, addr string, handler *stubbornHandler) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", addr, time.Second)
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			_, _ = io.WriteString(conn, "peer-policy "+testGuid+" -\n")
			select {
			case <-handler.started:
				_ = conn.Close()
				return
			case <-time.After(20 * time.Millisecond):
			}
			_ = conn.Close()
		}
		if time.Now().After(deadline) {
			t.Fatal("connection slot was not freed after the handler timeout")
		}
	}
}

// TestServerConnectionLimit proves excess connections are closed without
// occupying a handler.
func TestServerConnectionLimit(t *testing.T) {
	handler := newStubbornHandler()
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(handler.release) }) })

	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := NewServer(handler, nil)
	server.timeout = time.Minute
	go func() { _ = server.Serve(listener) }()
	addr := listener.Addr().String()

	for i := 0; i < maxConcurrentConnections; i++ {
		conn := dial(t, addr)
		if _, err := io.WriteString(conn, "peer-policy "+testGuid+" -\n"); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	for i := 0; i < maxConcurrentConnections; i++ {
		select {
		case <-handler.started:
		case <-time.After(2 * time.Second):
			t.Fatal("handler did not start")
		}
	}
	extra := dial(t, addr)
	_, _ = io.WriteString(extra, "peer-policy "+testGuid+" -\n")
	response, _ := io.ReadAll(extra)
	if len(response) != 0 {
		t.Fatalf("response beyond the connection limit = %q, want empty", response)
	}
	select {
	case <-handler.started:
		t.Fatal("handler ran beyond the connection limit")
	default:
	}
}

type temporaryAcceptError struct{}

func (temporaryAcceptError) Error() string   { return "temporary accept error" }
func (temporaryAcceptError) Timeout() bool   { return false }
func (temporaryAcceptError) Temporary() bool { return true }

// flakyListener fails Accept a fixed number of times before delegating.
type flakyListener struct {
	net.Listener
	mu       sync.Mutex
	failures int
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.failures > 0 {
		l.failures--
		l.mu.Unlock()
		return nil, temporaryAcceptError{}
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

// TestServeRetriesTemporaryAcceptError proves one transient accept failure
// does not disable the channel and that closing the listener stops Serve.
func TestServeRetriesTemporaryAcceptError(t *testing.T) {
	base, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	flaky := &flakyListener{Listener: base, failures: 1}
	server := NewServer(&fakeHandler{managed: true}, nil)
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(flaky) }()

	if got := exchange(t, base.Addr().String(), "peer-policy "+testGuid+" -"); got != responseManaged {
		t.Fatalf("response after temporary accept error = %q, want %q", got, responseManaged)
	}
	if err := base.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	select {
	case err := <-serveErr:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Serve returned %v, want net.ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after the listener was closed")
	}
}

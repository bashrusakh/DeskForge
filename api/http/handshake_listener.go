package http

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// handshakeListener completes TLS handshakes before net/http accepts a
// connection.
//
// net/http logs every failed TLS handshake through Server.ErrorLog, which
// floods the API log with scanner and misdirected-client noise. Doing the
// handshake here keeps that noise out of the server while preserving what
// net/http does for TLS connections: the delivered values are handshaked
// *tls.Conn connections, so the server's own handshake call is a no-op and
// Request.TLS, ALPN and HTTP/2 setup keep working.
type handshakeListener struct {
	inner    net.Listener
	config   *tls.Config
	timeout  time.Duration
	logger   *slog.Logger
	errorLog *log.Logger

	ctx    context.Context
	cancel context.CancelFunc

	// conns is unbuffered: a handshaked connection is either delivered to
	// the server or closed, never queued where Close would have to find it.
	conns chan net.Conn
	done  chan struct{}

	closeOnce sync.Once
	closeErr  error
	stopOnce  sync.Once

	// acceptWG tracks only the accept loop. Handshake goroutines are
	// deliberately not joined by Close; see Close.
	acceptWG sync.WaitGroup

	mu        sync.Mutex
	closed    bool
	acceptErr error
	pending   map[net.Conn]struct{}

	failures atomic.Int64

	summaryInterval time.Duration
	summaryMu       sync.Mutex
	lastSummary     time.Time
}

func newHandshakeListener(inner net.Listener, config *tls.Config, timeout time.Duration, logger *slog.Logger, errorLog *log.Logger) *handshakeListener {
	ctx, cancel := context.WithCancel(context.Background())
	listener := &handshakeListener{
		inner:           inner,
		config:          config,
		timeout:         timeout,
		logger:          logger,
		errorLog:        errorLog,
		ctx:             ctx,
		cancel:          cancel,
		conns:           make(chan net.Conn),
		done:            make(chan struct{}),
		pending:         make(map[net.Conn]struct{}),
		summaryInterval: time.Minute,
	}
	listener.acceptWG.Add(1)
	go listener.acceptLoop()
	return listener
}

func (l *handshakeListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, l.acceptError()
	case conn := <-l.conns:
		// The connection can win the select against done; do not hand it to
		// the server once the listener is stopping.
		select {
		case <-l.done:
			_ = conn.Close()
			return nil, l.acceptError()
		default:
			return conn, nil
		}
	}
}

func (l *handshakeListener) Close() error {
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		pending := make([]net.Conn, 0, len(l.pending))
		for conn := range l.pending {
			pending = append(pending, conn)
		}
		l.mu.Unlock()

		l.stop(net.ErrClosed)
		l.closeErr = l.inner.Close()
		for _, conn := range pending {
			_ = conn.Close()
		}
		// Wait only for the accept loop. Handshake goroutines are not
		// joined: certificate resolution is not cancellable (autocert makes
		// synchronous ACME HTTP requests), so waiting could block Close for
		// minutes during issuance or renewal. They observe the canceled
		// context and the closed connection and exit on their own, as
		// net/http's connection goroutines do.
		l.acceptWG.Wait()
	})
	return l.closeErr
}

func (l *handshakeListener) Addr() net.Addr { return l.inner.Addr() }

func (l *handshakeListener) handshakeFailures() int64 { return l.failures.Load() }

// stop closes done exactly once, records why Accept should fail and aborts
// in-flight handshakes.
func (l *handshakeListener) stop(err error) {
	l.stopOnce.Do(func() {
		l.mu.Lock()
		l.acceptErr = err
		l.mu.Unlock()
		close(l.done)
		l.cancel()
	})
}

func (l *handshakeListener) acceptError() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.acceptErr != nil {
		return l.acceptErr
	}
	return net.ErrClosed
}

func (l *handshakeListener) acceptLoop() {
	defer l.acceptWG.Done()
	var delay time.Duration
	for {
		raw, err := l.inner.Accept()
		if err == nil {
			delay = 0
			go l.handshake(raw)
			continue
		}
		if l.ctx.Err() != nil {
			return
		}
		// Keep net/http's resilience to temporary accept errors (for
		// example file descriptor exhaustion) with the same backoff, and
		// like net/http report them through the server's ErrorLog.
		if netErr, ok := err.(net.Error); ok && netErr.Temporary() {
			if delay == 0 {
				delay = 5 * time.Millisecond
			} else if delay *= 2; delay > time.Second {
				delay = time.Second
			}
			if l.errorLog != nil {
				l.errorLog.Printf("HTTPS listener accept error: %v; retrying in %v", err, delay)
			}
			select {
			case <-time.After(delay):
				continue
			case <-l.done:
				return
			}
		}
		l.stop(err)
		return
	}
}

func (l *handshakeListener) handshake(raw net.Conn) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = raw.Close()
		return
	}
	l.pending[raw] = struct{}{}
	l.mu.Unlock()

	tlsConn := tls.Server(raw, l.config)
	if l.timeout > 0 {
		_ = raw.SetDeadline(time.Now().Add(l.timeout))
	}
	err := tlsConn.HandshakeContext(l.ctx)

	l.mu.Lock()
	delete(l.pending, raw)
	closed := l.closed
	l.mu.Unlock()

	if err != nil {
		if l.ctx.Err() == nil {
			l.reportFailure()
			writePlaintextHTTPHint(err)
		}
		_ = raw.Close()
		return
	}
	if l.timeout > 0 {
		_ = raw.SetDeadline(time.Time{})
	}
	if closed {
		_ = tlsConn.Close()
		return
	}
	select {
	case l.conns <- tlsConn:
	case <-l.done:
		_ = tlsConn.Close()
	}
}

// reportFailure counts a failed handshake. It emits at most one aggregate
// Debug line per summary interval and never logs the connection's error, so
// default (Info) output stays quiet.
func (l *handshakeListener) reportFailure() {
	total := l.failures.Add(1)
	if l.logger == nil || !l.logger.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	now := time.Now()
	l.summaryMu.Lock()
	if !l.lastSummary.IsZero() && now.Sub(l.lastSummary) < l.summaryInterval {
		l.summaryMu.Unlock()
		return
	}
	l.lastSummary = now
	l.summaryMu.Unlock()
	l.logger.Debug("TLS handshake failures", "count", total)
}

// writePlaintextHTTPHint preserves net/http's response to a client that
// speaks plaintext HTTP to the TLS port, which the server can no longer send
// because it never sees the failed handshake.
func writePlaintextHTTPHint(err error) {
	var recordErr tls.RecordHeaderError
	if !errors.As(err, &recordErr) || recordErr.Conn == nil {
		return
	}
	switch string(recordErr.RecordHeader[:]) {
	case "GET /", "HEAD ", "POST ", "PUT /", "OPTIO":
		_, _ = io.WriteString(recordErr.Conn, "HTTP/1.0 400 Bad Request\r\n\r\nClient sent an HTTP request to an HTTPS server.\n")
	}
}

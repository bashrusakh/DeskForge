package internalcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"rustdesk-server/api/model"
)

// LoopbackHost is the only address the policy listener binds. The channel is
// local to one container/host and must never be reachable from the network.
const LoopbackHost = "127.0.0.1"

const (
	// maxConcurrentConnections bounds simultaneously handled connections. The
	// only expected client is the local HBBS, so a small fixed cap is enough
	// and excess connections are closed instead of queued.
	maxConcurrentConnections = 8
	// exchangeTimeout bounds the read and, separately, the write of one
	// connection so an idle peer cannot pin a handler slot.
	exchangeTimeout = 2 * time.Second
	// handlerTimeout bounds one policy handler call, including its database
	// query. The handler receives a context with this deadline; when it
	// expires the connection is answered with ERROR (HBBS fails closed) and
	// the slot is released even if the handler ignores cancellation.
	handlerTimeout = 2 * time.Second
	// acceptRetryInitial and acceptRetryMax bound the backoff after a
	// temporary accept error. A transient failure must not disable the
	// channel for the rest of the process lifetime.
	acceptRetryInitial = 5 * time.Millisecond
	acceptRetryMax     = time.Second
)

// Exact responses. The longest matrix answer is well below 128 bytes and the
// managed answers are 17 bytes, far below the 1 MiB response cap of the HBBS
// command transport.
const (
	responseManaged   = `{"managed":true}`
	responseUnmanaged = `{"managed":false}`
	// responseDeployAllow and responseDeployDeny are the exact deployment
	// answers: HBBS may accept the registration only on an allow.
	responseDeployAllow = `{"allow":true}`
	responseDeployDeny  = `{"allow":false}`
	// maxDeployConsumeResponseBytes bounds one deploy-consume answer.
	maxDeployConsumeResponseBytes = 256
	// responseError tells HBBS that policy is unavailable; it must fail
	// closed rather than treat the device as unmanaged or admitted.
	responseError = "ERROR"
	// maxAdmissionResponseBytes bounds one admission answer. Reason codes are
	// short and the optional commercial context is bounded per field; the cap
	// keeps an unexpected value from being echoed unbounded.
	maxAdmissionResponseBytes = 256
)

// Handler answers the loopback policy queries. Implementations must be safe
// for concurrent use and must honor ctx cancellation. A non-nil error means
// the policy cannot be determined and is reported to HBBS as ERROR.
type Handler interface {
	ManagedRegistration(ctx context.Context, guid string) (managed bool, err error)
	// Admission decides one admission request. operatorId is the claimed
	// account id (0 for anonymous), route the typed connection path, token
	// the presented session token (empty for none) and switchCode the
	// presented switch code (empty for none). Token and switch code are
	// secret-bearing: implementations must not log them or include them in
	// errors. The answer carries the optional bounded commercial context for
	// the RELAY route.
	Admission(ctx context.Context, guid string, operatorId uint, route model.AccessRoute, token, switchCode string) (answer model.AdmissionAnswer, err error)
	// DeployPolicy decides whether a registration of id with the given
	// canonical lower-case hex UUID (empty for none) and public key may
	// proceed. With the deployment gate off it allows without side effects;
	// with it on an allow consumes the matching deployment record exactly
	// once. A non-nil error means the decision is unavailable and is reported
	// to HBBS as ERROR.
	DeployPolicy(ctx context.Context, id, uuidHex, pkHex string) (allow bool, err error)
	// DeployConsume is the v1 receipt-aware deployment check: an allow may
	// carry a fresh organization claim grant for the consumed registration.
	DeployConsume(ctx context.Context, id, uuidHex, pkHex string) (model.DeployConsumeAnswer, error)
}

// Logger is the subset of the application logger used here. Every message is
// fixed text: request lines, GUIDs, UUIDs and database errors are never
// logged.
type Logger interface {
	Debug(msg string, args ...any)
	Warn(msg string, args ...any)
}

// Server serves the loopback peer-policy protocol. Its zero value is not
// usable; construct it with NewServer.
type Server struct {
	handler Handler
	logger  Logger
	// timeout overrides handlerTimeout when positive. Tests shorten it to
	// exercise the deadline without waiting the production timeout.
	timeout time.Duration
}

// NewServer builds a policy server. logger may be nil.
func NewServer(handler Handler, logger Logger) *Server {
	return &Server{handler: handler, logger: logger}
}

// Listen binds the policy listener to 127.0.0.1:port. Port 0 asks the OS for
// an ephemeral port (tests); a configured deployment always uses a real port
// because config.InternalPort defaults an unset value.
func Listen(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("internal command: port %d out of range", port)
	}
	return net.Listen("tcp4", net.JoinHostPort(LoopbackHost, strconv.Itoa(port)))
}

// Serve accepts connections until the listener is closed or fails
// permanently. Temporary accept errors are retried with a short bounded
// backoff; only a closed listener (net.ErrClosed) or a non-temporary error
// stops the loop. The process outlives the listener, so no graceful shutdown
// is implemented; per-connection work is bounded by deadlines, the handler
// timeout and the connection cap. Handler failures never stop the accept
// loop.
func (s *Server) Serve(listener net.Listener) error {
	if listener == nil {
		return errors.New("internal command: no listener")
	}
	slots := make(chan struct{}, maxConcurrentConnections)
	var backoff time.Duration
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			var temporary interface{ Temporary() bool }
			if errors.As(err, &temporary) && temporary.Temporary() {
				if backoff == 0 {
					backoff = acceptRetryInitial
				} else if backoff < acceptRetryMax {
					backoff *= 2
					if backoff > acceptRetryMax {
						backoff = acceptRetryMax
					}
				}
				s.warn("internal command: temporary accept error; retrying")
				time.Sleep(backoff)
				continue
			}
			return err
		}
		backoff = 0
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				s.handle(conn)
			}()
		default:
			s.warn("internal command: connection limit reached")
			_ = conn.Close()
		}
	}
}

// handle serves exactly one request and one response, then closes conn. It is
// the only place that reads or writes a policy connection.
//
// Framing contract (the Rust HBBS client follows it): the client writes one
// request line and either half-closes its write side (EOF delimits the line)
// or appends exactly one '\n'. [readRequestLine] enforces it.
func (s *Server) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	if err := conn.SetReadDeadline(time.Now().Add(exchangeTimeout)); err != nil {
		s.debug("internal command: could not set read deadline")
		return
	}
	line, ok := readRequestLine(conn)
	if !ok {
		s.debug("internal command: rejected request framing")
		return
	}
	if policy, ok := ParsePeerPolicy(line); ok {
		ctx, cancel := context.WithTimeout(context.Background(), s.handlerDeadline())
		defer cancel()
		s.respond(conn, s.answer(ctx, policy.Guid))
		return
	}
	if admission, token, switchCode, ok := ParseAdmission(line); ok {
		ctx, cancel := context.WithTimeout(context.Background(), s.handlerDeadline())
		defer cancel()
		s.respond(conn, s.answerAdmission(ctx, admission, token, switchCode))
		return
	}
	if deploy, ok := ParseDeployPolicy(line); ok {
		ctx, cancel := context.WithTimeout(context.Background(), s.handlerDeadline())
		defer cancel()
		s.respond(conn, s.answerDeployPolicy(ctx, deploy))
		return
	}
	if consume, ok := ParseDeployConsume(line); ok {
		ctx, cancel := context.WithTimeout(context.Background(), s.handlerDeadline())
		defer cancel()
		s.respond(conn, s.answerDeployConsume(ctx, consume))
		return
	}
	if isPeerPolicyCommand(line) || isAdmissionCommand(line) || isDeployPolicyCommand(line) ||
		isDeployConsumeCommand(line) {
		// The command is recognized but its identifiers are not: policy is
		// undetermined, so HBBS must fail closed instead of reading silence
		// as an empty answer.
		s.debug("internal command: malformed policy request")
		s.respond(conn, responseError)
		return
	}
	s.debug("internal command: rejected request")
}

// readRequestLine reads one framed request line from conn. It reads in a
// bounded loop, so a line split across writes is assembled, at most
// MaxRequestBytes bytes are accepted, and the line must be complete: either
// EOF (half-close) or a single '\n' terminator ends it. Bytes received after
// the terminator are rejected. The caller's read deadline bounds the loop.
func readRequestLine(conn net.Conn) (string, bool) {
	line := make([]byte, 0, MaxRequestBytes)
	chunk := make([]byte, MaxRequestBytes)
	for {
		n, err := conn.Read(chunk)
		if n > 0 {
			if len(line)+n > MaxRequestBytes {
				return "", false
			}
			line = append(line, chunk[:n]...)
			if i := bytes.IndexByte(line, '\n'); i >= 0 {
				if i != len(line)-1 {
					return "", false
				}
				// Reject bytes already received after the terminator without
				// waiting for more: an expired deadline makes Read return
				// buffered data first and a timeout otherwise. A timeout or
				// EOF here is the normal case for a conforming client.
				if err := conn.SetReadDeadline(time.Now()); err != nil {
					return "", false
				}
				if extra, _ := conn.Read(chunk); extra > 0 {
					return "", false
				}
				return string(line[:i]), true
			}
		}
		if err == io.EOF {
			return string(line), true
		}
		if err != nil {
			return "", false
		}
	}
}

// respond writes one exact response with its own write deadline.
func (s *Server) respond(conn net.Conn, response string) {
	if err := conn.SetWriteDeadline(time.Now().Add(exchangeTimeout)); err != nil {
		s.debug("internal command: could not set write deadline")
		return
	}
	if _, err := io.WriteString(conn, response); err != nil {
		s.debug("internal command: write failed")
	}
}

// answer maps one valid request to its exact response. The handler runs in its
// own goroutine so the slot is released when the handler returns or the
// context expires, whichever comes first; an unresponsive handler cannot pin
// the slot forever. Late results are discarded through the buffered channel.
func (s *Server) answer(ctx context.Context, guid string) string {
	if s.handler == nil {
		s.warn("internal command: policy handler unavailable")
		return responseError
	}
	type result struct {
		managed bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		managed, err := s.handler.ManagedRegistration(ctx, guid)
		done <- result{managed: managed, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			s.warn("internal command: policy lookup failed")
			return responseError
		}
		// A value returned after the deadline is not trustworthy: fail
		// closed instead of reporting a possibly stale decision.
		if ctx.Err() != nil {
			s.warn("internal command: policy lookup timed out")
			return responseError
		}
		if r.managed {
			return responseManaged
		}
		return responseUnmanaged
	case <-ctx.Done():
		s.warn("internal command: policy lookup timed out")
		return responseError
	}
}

// answerAdmission maps one valid admission request to its exact response with
// the same bounded handler behavior as answer: the handler runs in its own
// goroutine and a deadline frees the connection slot even when the handler
// ignores cancellation. A handler error or a late result answers ERROR so HBBS
// fails closed. token and switchCode are presented secrets and are never
// logged.
func (s *Server) answerAdmission(ctx context.Context, admission Admission, token, switchCode string) string {
	if s.handler == nil {
		s.warn("internal command: policy handler unavailable")
		return responseError
	}
	type result struct {
		answer model.AdmissionAnswer
		err    error
	}
	done := make(chan result, 1)
	go func() {
		answer, err := s.handler.Admission(
			ctx, admission.Guid, admission.OperatorId, admission.Route, token, switchCode,
		)
		done <- result{answer: answer, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			s.warn("internal command: admission lookup failed")
			return responseError
		}
		if ctx.Err() != nil {
			s.warn("internal command: admission lookup timed out")
			return responseError
		}
		return admissionResponse(r.answer)
	case <-ctx.Done():
		s.warn("internal command: admission lookup timed out")
		return responseError
	}
}

// answerDeployPolicy maps one valid deploy-policy request to its exact answer
// with the same bounded handler behavior as answer: the handler runs in its own
// goroutine and a deadline frees the connection slot even when it ignores
// cancellation. A handler error or a late result answers ERROR so HBBS fails
// closed.
func (s *Server) answerDeployPolicy(ctx context.Context, request DeployPolicy) string {
	if s.handler == nil {
		s.warn("internal command: policy handler unavailable")
		return responseError
	}
	type result struct {
		allow bool
		err   error
	}
	done := make(chan result, 1)
	go func() {
		allow, err := s.handler.DeployPolicy(ctx, request.Id, request.UuidHex, request.PkHex)
		done <- result{allow: allow, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			s.warn("internal command: deployment lookup failed")
			return responseError
		}
		if ctx.Err() != nil {
			s.warn("internal command: deployment lookup timed out")
			return responseError
		}
		if r.allow {
			return responseDeployAllow
		}
		return responseDeployDeny
	case <-ctx.Done():
		s.warn("internal command: deployment lookup timed out")
		return responseError
	}
}

// admissionResponse renders one typed answer as the exact JSON answer. A
// marshal failure or an overlong answer is ERROR (fail closed) instead of
// unbounded output.
func admissionResponse(answer model.AdmissionAnswer) string {
	data, err := json.Marshal(answer)
	if err != nil || len(data) > maxAdmissionResponseBytes {
		return responseError
	}
	return string(data)
}

// answerDeployConsume maps one valid deploy-consume request to its exact answer
// with the same bounded handler behavior as answerDeployPolicy: the handler
// runs in its own goroutine and a deadline frees the connection slot even when
// the handler ignores cancellation. A handler error or a late result answers
// ERROR so HBBS fails closed.
func (s *Server) answerDeployConsume(ctx context.Context, request DeployConsume) string {
	if s.handler == nil {
		s.warn("internal command: policy handler unavailable")
		return responseError
	}
	type result struct {
		answer model.DeployConsumeAnswer
		err    error
	}
	done := make(chan result, 1)
	go func() {
		answer, err := s.handler.DeployConsume(ctx, request.Id, request.UuidHex, request.PkHex)
		done <- result{answer: answer, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			s.warn("internal command: deployment consume failed")
			return responseError
		}
		if ctx.Err() != nil {
			s.warn("internal command: deployment consume timed out")
			return responseError
		}
		return deployConsumeResponse(r.answer)
	case <-ctx.Done():
		s.warn("internal command: deployment consume timed out")
		return responseError
	}
}

// deployConsumeResponse renders one typed answer as its exact v1 JSON shape.
// Malformed grants, a marshal failure or an overlong answer is ERROR so HBBS
// fails closed.
func deployConsumeResponse(answer model.DeployConsumeAnswer) string {
	if answer.Version != 1 {
		return responseError
	}
	hasGrant := answer.Guid != "" || answer.Receipt != ""
	if !answer.Allow {
		if hasGrant {
			return responseError
		}
	} else if hasGrant {
		if len(answer.Guid) != guidHexChars || !isLowerHex(answer.Guid) ||
			len(answer.Receipt) == 0 || len(answer.Receipt) > model.DeployReceiptV1MaxBytes {
			return responseError
		}
	}
	data, err := json.Marshal(answer)
	if err != nil || len(data) > maxDeployConsumeResponseBytes {
		return responseError
	}
	return string(data)
}

// handlerDeadline is the effective per-call handler timeout.
func (s *Server) handlerDeadline() time.Duration {
	if s.timeout > 0 {
		return s.timeout
	}
	return handlerTimeout
}

func (s *Server) debug(message string) {
	if s.logger != nil {
		s.logger.Debug(message)
	}
}

func (s *Server) warn(message string) {
	if s.logger != nil {
		s.logger.Warn(message)
	}
}

package http

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"rustdesk-server/api/global"
)

// managedDrainTimeout bounds connection draining in managed mode. It is
// shorter than the plain listener's gracefulShutdownTimeout: a managed restart
// is an intentional quick exit, but in-flight requests (including the apply
// request that triggered it) still finish.
const managedDrainTimeout = 10 * time.Second

// newManagedServer builds the managed listener with the same hardening as the
// plain listener (see server_options.go).
func newManagedServer(handler http.Handler, addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
}

// runManagedHTTP serves until an intentional restart or a termination signal.
// The intentional exit is owned by the API process, not Docker: s6 starts a
// new process after this function returns and other supervised services stay
// up. SIGINT/SIGTERM drain in-flight requests exactly like the plain listener.
func runManagedHTTP(handler http.Handler, addr string, restart <-chan struct{}) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := newManagedServer(handler, addr)
	defer server.Close()
	errs := make(chan error, 1)
	go func() { errs <- server.ListenAndServe() }()
	select {
	case err := <-errs:
		return err
	case <-restart:
		return drainServers(server)
	case <-ctx.Done():
		// Restore the default disposition so a second signal stops the
		// process immediately instead of waiting for the drain.
		stop()
		return drainServers(server)
	}
}

func drainServers(servers ...*http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), managedDrainTimeout)
	defer cancel()
	for _, server := range servers {
		// Shutdown drains ordinary HTTP responses, including the apply request.
		// On timeout, Close terminates remaining connections. Upgraded browser
		// WebSockets are disconnected when the old API process exits.
		if err := server.Shutdown(ctx); err != nil {
			_ = server.Close()
		}
	}
	return nil
}

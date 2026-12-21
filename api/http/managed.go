package http

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"rustdesk-server/api/global"
)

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

// The intentional exit is owned by the API process, not Docker. s6 starts a
// new process after this function returns. Other supervised services stay up.
func runManagedHTTP(handler http.Handler, addr string, restart <-chan struct{}) error {
	server := newManagedServer(handler, addr)
	defer server.Close()
	errs := make(chan error, 1)
	go func() { errs <- server.ListenAndServe() }()
	select {
	case err := <-errs:
		return err
	case <-restart:
		return drainServers(server)
	}
}

func drainServers(servers ...*http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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

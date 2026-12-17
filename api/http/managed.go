package http

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"rustdesk-server/api/global"
)

// The intentional exit is owned by the API process, not Docker. s6 starts a
// new process after this function returns. Other supervised services stay up.
func runManagedHTTP(handler http.Handler, addr string, restart <-chan struct{}) error {
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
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

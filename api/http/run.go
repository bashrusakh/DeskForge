package http

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
)

// gracefulShutdownTimeout bounds connection draining after SIGINT/SIGTERM.
// It is shorter than the previous 60s hammer window: long enough for normal
// in-flight requests to finish, short enough not to stall supervised restarts.
const gracefulShutdownTimeout = 30 * time.Second

func Run(g *gin.Engine, addr string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              addr,
		Handler:           g,
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(global.Logger.Handler(), slog.LevelError),
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	select {
	case err := <-errCh:
		// Preserve the previous caller contract: Run has no return value
		// and ApiInit discards failures, so only log here.
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			global.Logger.Error(fmt.Sprintf("http server: %v", err))
		}
	case <-ctx.Done():
		// Restore default signal disposition so a second SIGINT/SIGTERM
		// during shutdown terminates the process immediately.
		stop()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			global.Logger.Error(fmt.Sprintf("http server shutdown: %v", err))
			_ = srv.Close()
		}
		<-errCh
	}
}

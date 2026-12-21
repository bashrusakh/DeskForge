package http

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"rustdesk-server/api/global"
)

// The managed listener must carry the same hardening as the plain listener.
func TestManagedServerSharesHardenedOptions(t *testing.T) {
	previous := global.Logger
	global.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Cleanup(func() { global.Logger = previous })

	server := newManagedServer(http.NotFoundHandler(), "127.0.0.1:0")
	if server.ReadHeaderTimeout != ReadHeaderTimeout ||
		server.IdleTimeout != IdleTimeout ||
		server.MaxHeaderBytes != MaxHeaderBytes {
		t.Fatalf("managed server options = timeout %v idle %v headers %d, want the shared hardening",
			server.ReadHeaderTimeout, server.IdleTimeout, server.MaxHeaderBytes)
	}
}

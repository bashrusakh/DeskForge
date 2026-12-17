//go:build !windows

package http

import (
	"errors"
	"net/http"

	"github.com/fvbock/endless"
	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
)

func Run(g *gin.Engine, addr string) {
	server := endless.NewServer(addr, g)
	server.ReadHeaderTimeout = ReadHeaderTimeout
	server.IdleTimeout = IdleTimeout
	server.MaxHeaderBytes = MaxHeaderBytes
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		if global.Logger != nil {
			global.Logger.Errorf("API server: %v", err)
		}
	}
}

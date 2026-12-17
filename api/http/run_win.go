//go:build windows

package http

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
)

func Run(g *gin.Engine, addr string) {
	server := &http.Server{
		Addr:              addr,
		Handler:           g,
		ReadHeaderTimeout: ReadHeaderTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		if global.Logger != nil {
			global.Logger.Errorf("API server: %v", err)
		}
	}
}

package admin

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// ConnectionDiagnostics checks the configured standalone domain and local TLS.
// @Tags ADMIN
// @Summary Inspect standalone DNS and TLS status
// @Produce json
// @Success 200 {object} response.Response
// @Router /admin/config/connection_diagnostics [get]
// @Security token
func (co *Config) ConnectionDiagnostics(c *gin.Context) {
	settings := service.RuntimeProductSettings
	if settings == nil {
		response.FailStatus(c, http.StatusServiceUnavailable, 503, "product configuration is unavailable")
		return
	}
	response.Success(c, service.CheckStandaloneConnection(c.Request.Context(), settings.Domain()))
}

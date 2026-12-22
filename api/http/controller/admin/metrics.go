package admin

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type Metrics struct{}

// prometheusContentType is the Prometheus text exposition format (version
// 0.0.4). The metrics endpoint returns raw text for format=prometheus instead
// of the JSON response envelope.
const prometheusContentType = "text/plain; version=0.0.4; charset=utf-8"

// Metrics returns the API protection counters, database pool state and the
// HBBS/HBBR metrics documents. Available to the privileged console roles:
// registered under privilegedGuard, like the dashboard routes.
// @Tags Dashboard
// @Summary Get protection and server metrics
// @Description Privileged observability snapshot for administrators, operators and auditors: API rate-limit/body-limit counters, database pool statistics and the parsed HBBS/HBBR metrics. Use format=prometheus for the Prometheus text exposition format.
// @Produce json
// @Param format query string false "Response format: json (default) or prometheus"
// @Success 200 {object} response.Response{data=service.MetricsSnapshot}
// @Failure 400 {object} response.Response
// @Router /admin/metrics [get]
// @Security token
func (ct *Metrics) Metrics(c *gin.Context) {
	format := strings.TrimSpace(c.Query("format"))
	if format != "" && format != "json" && format != "prometheus" {
		response.FailStatus(c, http.StatusBadRequest, http.StatusBadRequest, "unsupported format: use json or prometheus")
		return
	}

	// The login limiter count is optional: a missing limiter is unknown (the
	// field is omitted), not a measured zero.
	var bannedSources *int
	if global.LoginLimiter != nil {
		count := global.LoginLimiter.BannedCount()
		bannedSources = &count
	}

	snapshot := service.CollectMetrics(
		global.Config.Admin.IdServerPort-1,
		global.Config.Admin.RelayServerPort,
		bannedSources,
	)

	if format == "prometheus" {
		c.Data(http.StatusOK, prometheusContentType, []byte(snapshot.Prometheus()))
		return
	}
	response.Success(c, snapshot)
}

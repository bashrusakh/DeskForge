package middleware

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestOrganizationShadowUnclassifiedRouteDivergesWithoutRawURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousConfig, previousLogger := global.Config, global.Logger
	previousDB, previousServices := service.DB, service.AllService
	t.Cleanup(func() {
		global.Config, global.Logger = previousConfig, previousLogger
		service.DB, service.AllService = previousDB, previousServices
	})
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	global.Config = config.Config{App: config.App{OrganizationsEnabled: false}}
	global.Logger = logger
	service.DB = nil
	service.AllService = &service.Service{}

	ResetOrganizationShadow()
	t.Cleanup(ResetOrganizationShadow)
	engine := gin.New()
	engine.GET("/api/unclassified/:raw_path",
		func(c *gin.Context) {
			c.Set(service.DeviceTokenContextKey, &model.DeviceApiToken{})
			c.Next()
		},
		OrgShadow(),
		func(c *gin.Context) { c.Status(http.StatusNoContent) },
	)
	request := httptest.NewRequest(http.MethodGet, "/api/unclassified/RAW_PATH_SECRET?query_secret=QUERY_SECRET", nil)
	request.RemoteAddr = "203.0.113.77:4567"
	request.Header.Set("Authorization", "Bearer HEADER_SECRET")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("unclassified route = HTTP %d, want 204", recorder.Code)
	}

	snapshot := OrganizationShadowSnapshot()
	if snapshot.Requests != 1 || snapshot.RoutesWithoutScope != 1 ||
		snapshot.UnexpectedDivergences != 1 || snapshot.RowsWouldFilter != 0 {
		t.Fatalf("unclassified snapshot = %+v, want one route without scope and one divergence", snapshot)
	}
	if len(snapshot.Cells) != 1 {
		t.Fatalf("unclassified cells = %+v, want one", snapshot.Cells)
	}
	cell := snapshot.Cells[0]
	if cell.RouteClass != "unclassified" || cell.ScopeKind != service.ScopeKindNone ||
		cell.Route != "GET (unclassified)" || cell.Requests != 1 ||
		cell.RoutesWithoutScope != 1 || cell.UnexpectedDivergences != 1 ||
		cell.RowsWouldFilter != 0 {
		t.Fatalf("unclassified cell = %+v", cell)
	}
	output := logs.String()
	for _, want := range []string{
		"organization shadow", "route_class=unclassified", "scope_kind=none",
		`route="GET (unclassified)"`, "routes_without_scope=1",
		"unexpected_divergences=1", "rows_would_filter=0",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("unclassified log missing %q: %s", want, output)
		}
	}
	for _, leaked := range []string{
		"RAW_PATH_SECRET", "QUERY_SECRET", "HEADER_SECRET",
		"/api/unclassified", "203.0.113.77", "Authorization",
	} {
		if strings.Contains(output, leaked) {
			t.Fatalf("unclassified shadow log leaked %q: %s", leaked, output)
		}
	}
}

func TestOrganizationShadowDeviceTokenScopeKind(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousConfig, previousLogger := global.Config, global.Logger
	previousDB, previousServices := service.DB, service.AllService
	t.Cleanup(func() {
		global.Config, global.Logger = previousConfig, previousLogger
		service.DB, service.AllService = previousDB, previousServices
	})
	global.Config = config.Config{App: config.App{OrganizationsEnabled: false}}
	global.Logger = nil
	service.DB = nil
	service.AllService = &service.Service{DeviceTokenService: &service.DeviceTokenService{}}
	ResetOrganizationShadow()
	t.Cleanup(ResetOrganizationShadow)

	engine := gin.New()
	engine.GET("/api/users",
		func(c *gin.Context) {
			token := &model.DeviceApiToken{}
			if c.GetHeader("X-Org-Bound") == "1" {
				token.OrganizationId = 7
			}
			c.Set(service.DeviceTokenContextKey, token)
			c.Next()
		},
		OrgShadow(),
		func(c *gin.Context) { c.Status(http.StatusNoContent) },
	)
	call := func(orgBound bool) {
		request := httptest.NewRequest(http.MethodGet, "/api/users", nil)
		if orgBound {
			request.Header.Set("X-Org-Bound", "1")
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("shadow route status = %d", recorder.Code)
		}
	}
	call(true)
	call(false)
	snapshot := OrganizationShadowSnapshot()
	if snapshot.Requests != 2 || snapshot.RowsWouldFilter != 0 || snapshot.UnexpectedDivergences != 0 {
		t.Fatalf("shadow snapshot = %+v", snapshot)
	}
	kinds := map[string]uint64{}
	for _, cell := range snapshot.Cells {
		kinds[cell.ScopeKind] += cell.Requests
	}
	if kinds[service.ScopeKindOrg] != 1 || kinds[service.ScopeKindNone] != 1 {
		t.Fatalf("device-token shadow scope kinds = %v, want one org and one none", kinds)
	}
}

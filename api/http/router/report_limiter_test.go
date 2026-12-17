package router

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/utils"
)

// reportLimitedRoutes is the complete set of routes allowed to consume the
// pre-login report budgets: /api/heartbeat uses the heartbeat class, the three
// audit/sysinfo routes use the report class and /api/switch-grant uses its own
// switch-grant class.
var reportLimitedRoutes = map[string]bool{
	"POST /api/heartbeat":    true,
	"POST /api/sysinfo":      true,
	"POST /api/audit/conn":   true,
	"POST /api/audit/file":   true,
	"POST /api/switch-grant": true,
}

// concreteRoutePath turns a registered route pattern into a request path.
func concreteRoutePath(path string) string {
	path = strings.ReplaceAll(path, ":guid", "1")
	return strings.ReplaceAll(path, "*filepath", "x")
}

func serveRoute(engine *gin.Engine, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

// TestReportLimiterIsWiredToExactlyThePreLoginReportRoutes observes the
// limiter behaviorally: with a one-request budget, only the four
// unauthenticated report routes answer 429 on the second request. No login,
// authenticated, device or other public route does. Handler failures after the
// limiter are irrelevant to the observation (the limiter runs first).
func TestReportLimiterIsWiredToExactlyThePreLoginReportRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// ApiInit loads HTML templates from a relative resources path; run the
	// test in a temporary tree with one template so it writes nothing into the
	// repository.
	dir := t.TempDir()
	templateDir := filepath.Join(dir, "resources", "templates")
	if err := os.MkdirAll(templateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templateDir, "index.html"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	previousConfig, previousLogger := global.Config, global.Logger
	previousLocalizer, previousValidator := global.Localizer, global.Validator
	previousLogin, previousReport := global.LoginLimiter, global.ReportLimiter
	t.Cleanup(func() {
		global.Config, global.Logger = previousConfig, previousLogger
		global.Localizer, global.Validator = previousLocalizer, previousValidator
		global.LoginLimiter, global.ReportLimiter = previousLogin, previousReport
	})
	global.Config = config.Config{}
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	global.Logger = logger
	bundle := i18n.NewBundle(language.English)
	for _, id := range []string{"ParamsError", "NeedLogin", "NoAccess", "PwdLoginDisabled"} {
		if err := bundle.AddMessages(language.English, &i18n.Message{ID: id, Other: id}); err != nil {
			t.Fatalf("add message %q: %v", id, err)
		}
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	global.ApiInitValidator()
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{
		CaptchaThreshold: 3, BanThreshold: 5, AttemptsWindow: time.Minute, BanDuration: time.Minute,
	})

	engine := gin.New()
	// Several handlers need runtime globals this route-wiring test does not
	// provide; recovery keeps their failure irrelevant to the limiter check.
	engine.Use(gin.Recovery())
	ApiInit(engine)

	limited := map[string]bool{}
	for _, route := range engine.Routes() {
		// A fresh budget per route isolates each observation.
		global.ReportLimiter = utils.NewReportLimiter(utils.ReportLimiterConfig{
			HeartbeatRatePerMinute:   1,
			ReportRatePerMinute:      1,
			SwitchGrantRatePerMinute: 1,
			MaxKeysPerClass:          100,
		})
		path := concreteRoutePath(route.Path)
		first := serveRoute(engine, route.Method, path)
		second := serveRoute(engine, route.Method, path)
		if first.Code == http.StatusTooManyRequests {
			t.Fatalf("%s %s: first request already limited", route.Method, route.Path)
		}
		if second.Code != http.StatusTooManyRequests {
			continue
		}
		if retry := second.Header().Get("Retry-After"); retry == "" {
			t.Fatalf("%s %s: 429 without Retry-After", route.Method, route.Path)
		}
		limited[route.Method+" "+route.Path] = true
	}
	for key := range reportLimitedRoutes {
		if !limited[key] {
			t.Fatalf("%s does not carry the report limiter", key)
		}
	}
	for key := range limited {
		if !reportLimitedRoutes[key] {
			t.Fatalf("%s unexpectedly carries the report limiter", key)
		}
	}
}

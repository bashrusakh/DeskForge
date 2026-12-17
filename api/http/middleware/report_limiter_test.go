package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/utils"
)

func withReportLimiter(t *testing.T, cfg utils.ReportLimiterConfig) {
	t.Helper()
	previous := global.ReportLimiter
	global.ReportLimiter = utils.NewReportLimiter(cfg)
	t.Cleanup(func() { global.ReportLimiter = previous })
}

func newReportEngine(t *testing.T, trusted []string, class utils.LimiterClass, handler gin.HandlerFunc) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if err := engine.SetTrustedProxies(trusted); err != nil {
		t.Fatalf("SetTrustedProxies(%v): %v", trusted, err)
	}
	engine.POST("/report", PreLoginReportLimiter(class), handler)
	return engine
}

func serveReport(engine *gin.Engine, remoteAddr, forwardedFor string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/report", nil)
	request.RemoteAddr = remoteAddr
	if forwardedFor != "" {
		request.Header.Set("X-Forwarded-For", forwardedFor)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestPreLoginReportLimiterRejectsWithRetryAfterAndNoHandler(t *testing.T) {
	withReportLimiter(t, utils.ReportLimiterConfig{HeartbeatRatePerMinute: 1, ReportRatePerMinute: 1, MaxKeysPerClass: 4})
	calls := 0
	engine := newReportEngine(t, nil, utils.LimiterClassReport, func(c *gin.Context) {
		calls++
		c.Status(http.StatusOK)
	})

	if got := serveReport(engine, "203.0.113.5:1000", "").Code; got != http.StatusOK {
		t.Fatalf("first status = %d, want 200", got)
	}
	recorder := serveReport(engine, "203.0.113.5:1000", "")
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", recorder.Code)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want 1 (limited request must not reach it)", calls)
	}
	seconds, err := strconv.Atoi(recorder.Header().Get("Retry-After"))
	if err != nil || seconds < 1 {
		t.Fatalf("Retry-After = %q, want positive seconds", recorder.Header().Get("Retry-After"))
	}
}

// The switch-grant class has its own fail-closed budget: a limited request
// answers 429 with Retry-After and never reaches the handler (and therefore
// never performs its HBBS lookup).
func TestPreLoginReportLimiterSwitchGrantClassFailsClosed(t *testing.T) {
	withReportLimiter(t, utils.ReportLimiterConfig{
		HeartbeatRatePerMinute:   1 << 20,
		ReportRatePerMinute:      1 << 20,
		SwitchGrantRatePerMinute: 1,
		MaxKeysPerClass:          4,
	})
	calls := 0
	engine := newReportEngine(t, nil, utils.LimiterClassSwitchGrant, func(c *gin.Context) {
		calls++
		c.Status(http.StatusOK)
	})
	if got := serveReport(engine, "203.0.113.9:1000", "").Code; got != http.StatusOK {
		t.Fatalf("first status = %d, want 200", got)
	}
	recorder := serveReport(engine, "203.0.113.9:1000", "")
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") == "" {
		t.Fatalf("second status = %d retry-after %q, want 429 with Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"))
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want 1 (limited request must not reach it)", calls)
	}
}

func TestPreLoginReportLimiterIgnoresForwardedForWithoutTrustedProxy(t *testing.T) {
	withReportLimiter(t, utils.ReportLimiterConfig{HeartbeatRatePerMinute: 1, ReportRatePerMinute: 1, MaxKeysPerClass: 4})
	engine := newReportEngine(t, nil, utils.LimiterClassReport, func(c *gin.Context) { c.Status(http.StatusOK) })

	if got := serveReport(engine, "203.0.113.5:1000", "198.51.100.1").Code; got != http.StatusOK {
		t.Fatalf("first status = %d, want 200", got)
	}
	if got := serveReport(engine, "203.0.113.5:1000", "198.51.100.2").Code; got != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: spoofed X-Forwarded-For must not change the key", got)
	}
}

func TestPreLoginReportLimiterHonorsForwardedForFromTrustedProxy(t *testing.T) {
	withReportLimiter(t, utils.ReportLimiterConfig{HeartbeatRatePerMinute: 1, ReportRatePerMinute: 1, MaxKeysPerClass: 4})
	engine := newReportEngine(t, []string{"203.0.113.5"}, utils.LimiterClassReport, func(c *gin.Context) { c.Status(http.StatusOK) })

	if got := serveReport(engine, "203.0.113.5:1000", "198.51.100.1").Code; got != http.StatusOK {
		t.Fatalf("first status = %d, want 200", got)
	}
	if got := serveReport(engine, "203.0.113.5:1000", "198.51.100.2").Code; got != http.StatusOK {
		t.Fatalf("second status = %d, want 200: distinct forwarded clients need distinct keys", got)
	}
	if got := serveReport(engine, "203.0.113.5:1000", "198.51.100.1").Code; got != http.StatusTooManyRequests {
		t.Fatalf("third status = %d, want 429 for the exhausted first client", got)
	}
}

func TestPreLoginReportLimiterKeyCardinalityIsBounded(t *testing.T) {
	const maxKeys = 8
	withReportLimiter(t, utils.ReportLimiterConfig{HeartbeatRatePerMinute: 1 << 20, ReportRatePerMinute: 1 << 20, MaxKeysPerClass: maxKeys})
	engine := newReportEngine(t, []string{"192.0.2.1"}, utils.LimiterClassReport, func(c *gin.Context) { c.Status(http.StatusOK) })

	for i := 0; i < 1000; i++ {
		serveReport(engine, "192.0.2.1:1000", fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	if got := global.ReportLimiter.TrackedKeys(utils.LimiterClassReport); got > maxKeys {
		t.Fatalf("tracked keys = %d, want <= %d", got, maxKeys)
	}
}

func BenchmarkPreLoginReportLimiter(b *testing.B) {
	gin.SetMode(gin.TestMode)
	previous := global.ReportLimiter
	global.ReportLimiter = utils.NewReportLimiter(utils.ReportLimiterConfig{
		HeartbeatRatePerMinute: 1 << 30,
		ReportRatePerMinute:    1 << 30,
		MaxKeysPerClass:        1,
	})
	defer func() { global.ReportLimiter = previous }()

	engine := gin.New()
	if err := engine.SetTrustedProxies(nil); err != nil {
		b.Fatal(err)
	}
	engine.POST("/report", PreLoginReportLimiter(utils.LimiterClassReport), func(c *gin.Context) { c.Status(http.StatusOK) })
	request := httptest.NewRequest(http.MethodPost, "/report", nil)
	request.RemoteAddr = "203.0.113.5:1000"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			b.Fatalf("status = %d, want 200", recorder.Code)
		}
	}
}

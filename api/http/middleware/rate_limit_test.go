package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func withRateLimiter(t *testing.T, cfg utils.RateLimitConfig) {
	t.Helper()
	previous := global.RateLimiter
	limiter := utils.NewRateLimiter(cfg)
	global.RateLimiter = limiter
	t.Cleanup(func() {
		global.RateLimiter = previous
		limiter.Stop()
	})
}

func okHandler(c *gin.Context) { c.Status(http.StatusOK) }

func TestRateLimitRejectsWithEnvelopeAndRetryAfter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withRateLimiter(t, utils.RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		Public: 2, User: 10, Admin: 10, Sensitive: 10,
	})

	g := gin.New()
	g.GET("/public", RateLimit(utils.RateClassPublic), okHandler)
	g.GET("/user", RateLimit(utils.RateClassUser), okHandler)

	do := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	for i := 0; i < 2; i++ {
		if w := do("/public"); w.Code != http.StatusOK {
			t.Fatalf("public request %d: status = %d, want 200", i+1, w.Code)
		}
	}
	w := do("/public")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("over-limit status = %d, want 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 response must carry Retry-After")
	}
	var envelope response.Response
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("429 body is not the project envelope: %v (%s)", err, w.Body.String())
	}
	if envelope.Code != http.StatusTooManyRequests {
		t.Fatalf("envelope code = %d, want 429", envelope.Code)
	}

	// A saturated class must not consume another class's budget.
	if w := do("/user"); w.Code != http.StatusOK {
		t.Fatalf("user class status = %d, want 200", w.Code)
	}
}

func TestRateLimitNilLimiterAllows(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := global.RateLimiter
	global.RateLimiter = nil
	t.Cleanup(func() { global.RateLimiter = previous })

	g := gin.New()
	g.GET("/public", RateLimit(utils.RateClassPublic), okHandler)
	for i := 0; i < 10; i++ {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/public", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("uninitialized limiter must allow, status = %d", w.Code)
		}
	}
}

// asUserFromPath mirrors the production order: authentication stores the
// account in the context before RateLimit runs. The path carries the id so one
// test can act as several accounts.
func asUserFromPath(c *gin.Context) {
	id, _ := strconv.ParseUint(c.Param("uid"), 10, 64)
	if id != 0 {
		c.Set("curUser", &model.User{IdModel: model.IdModel{Id: uint(id)}})
	}
	c.Next()
}

func doRequest(g *gin.Engine, path, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = remoteAddr
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

// TestRateLimitPerUserBudgetsByClass: each authenticated class consumes an
// account-keyed budget in addition to the per-IP one, and two accounts behind
// the same address do not share it.
func TestRateLimitPerUserBudgetsByClass(t *testing.T) {
	cases := []struct {
		name  string
		class utils.RateClass
		cfg   utils.RateLimitConfig
	}{
		{"user", utils.RateClassUser, utils.RateLimitConfig{User: 100, UserPerUser: 1}},
		{"admin", utils.RateClassAdmin, utils.RateLimitConfig{Admin: 100, AdminPerUser: 1}},
		{"sensitive", utils.RateClassSensitive, utils.RateLimitConfig{Sensitive: 100, SensitivePerUser: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			cfg := tc.cfg
			cfg.Window = time.Minute
			cfg.MaxEntries = 10
			withRateLimiter(t, cfg)

			g := gin.New()
			g.GET("/r/:uid", asUserFromPath, RateLimit(tc.class), okHandler)
			const ip = "198.51.100.7:1234"
			if w := doRequest(g, "/r/1", ip); w.Code != http.StatusOK {
				t.Fatalf("account 1 first request: status = %d, want 200", w.Code)
			}
			if w := doRequest(g, "/r/1", ip); w.Code != http.StatusTooManyRequests {
				t.Fatalf("account 1 second request: status = %d, want 429", w.Code)
			}
			// Account 2 from the same address keeps its own budget.
			if w := doRequest(g, "/r/2", ip); w.Code != http.StatusOK {
				t.Fatalf("account 2 first request: status = %d, want 200", w.Code)
			}
		})
	}
}

// TestRateLimitPerUserAcrossIPs: one account cannot escape its budget by
// rotating source addresses.
func TestRateLimitPerUserAcrossIPs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withRateLimiter(t, utils.RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		User: 100, UserPerUser: 2,
	})
	g := gin.New()
	g.GET("/r/:uid", asUserFromPath, RateLimit(utils.RateClassUser), okHandler)

	for _, ip := range []string{"198.51.100.1:1111", "198.51.100.2:1111"} {
		if w := doRequest(g, "/r/9", ip); w.Code != http.StatusOK {
			t.Fatalf("request from %s: status = %d, want 200", ip, w.Code)
		}
	}
	if w := doRequest(g, "/r/9", "198.51.100.3:1111"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("third address for the same account: status = %d, want 429", w.Code)
	}
}

// TestRateLimitGlobalCapAcrossIPs: a spray that stays under every per-IP
// budget is still stopped by the process-wide cap.
func TestRateLimitGlobalCapAcrossIPs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withRateLimiter(t, utils.RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		Public: 100, GlobalPublic: 2,
	})
	g := gin.New()
	g.GET("/p", RateLimit(utils.RateClassPublic), okHandler)

	for i, ip := range []string{"198.51.100.1:1111", "198.51.100.2:1111"} {
		if w := doRequest(g, "/p", ip); w.Code != http.StatusOK {
			t.Fatalf("request %d from a fresh address: status = %d, want 200", i+1, w.Code)
		}
	}
	if w := doRequest(g, "/p", "198.51.100.3:1111"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("third address over the global cap: status = %d, want 429", w.Code)
	}
}

// TestRateLimitAnonymousUnaffectedByUserBudget: an exhausted account budget
// does not block anonymous traffic.
func TestRateLimitAnonymousUnaffectedByUserBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withRateLimiter(t, utils.RateLimitConfig{
		Window: time.Minute, MaxEntries: 10,
		User: 100, UserPerUser: 1,
	})
	g := gin.New()
	g.GET("/r/:uid", asUserFromPath, RateLimit(utils.RateClassUser), okHandler)

	const ip = "198.51.100.7:1234"
	doRequest(g, "/r/1", ip)
	if w := doRequest(g, "/r/1", ip); w.Code != http.StatusTooManyRequests {
		t.Fatalf("account 1 budget: status = %d, want 429", w.Code)
	}
	// Anonymous: no curUser, fresh address; only the per-IP and global
	// budgets apply and neither is exhausted.
	if w := doRequest(g, "/r/0", "198.51.100.8:1234"); w.Code != http.StatusOK {
		t.Fatalf("anonymous request: status = %d, want 200", w.Code)
	}
}

// denialCount reads one cell of the protection counter matrix.
func denialCount(class utils.RateClass, scope utils.RateScope) uint64 {
	for _, denial := range utils.ProtectionMetricsSnapshot().RateLimitDenials {
		if denial.Class == class && denial.Scope == scope {
			return denial.Count
		}
	}
	return 0
}

// TestRateLimitCountsDenialsByClassAndScope proves the middleware records one
// denial for the class and the budget scope that actually rejected it, with no
// per-source label.
func TestRateLimitCountsDenialsByClassAndScope(t *testing.T) {
	cases := []struct {
		name        string
		class       utils.RateClass
		cfg         utils.RateLimitConfig
		uid         string
		remoteAddrs []string
		wantClass   utils.RateClass
		wantScope   utils.RateScope
	}{
		{
			name: "ip", class: utils.RateClassPublic,
			cfg: utils.RateLimitConfig{Public: 1, GlobalPublic: 100},
			uid: "0", remoteAddrs: []string{"198.51.100.21:1111", "198.51.100.21:1111"},
			wantClass: utils.RateClassPublic, wantScope: utils.RateScopeIP,
		},
		{
			name: "user", class: utils.RateClassUser,
			cfg: utils.RateLimitConfig{User: 100, UserPerUser: 1},
			uid: "1", remoteAddrs: []string{"198.51.100.22:1111", "198.51.100.23:1111"},
			wantClass: utils.RateClassUser, wantScope: utils.RateScopeUser,
		},
		{
			name: "global", class: utils.RateClassPublic,
			cfg: utils.RateLimitConfig{Public: 100, GlobalPublic: 1},
			uid: "0", remoteAddrs: []string{"198.51.100.24:1111", "198.51.100.25:1111"},
			wantClass: utils.RateClassPublic, wantScope: utils.RateScopeGlobal,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			utils.ResetProtectionMetrics()
			t.Cleanup(utils.ResetProtectionMetrics)

			cfg := tc.cfg
			cfg.Window = time.Minute
			cfg.MaxEntries = 10
			withRateLimiter(t, cfg)

			g := gin.New()
			g.GET("/r/:uid", asUserFromPath, RateLimit(tc.class), okHandler)
			for _, addr := range tc.remoteAddrs {
				doRequest(g, "/r/"+tc.uid, addr)
			}

			if got := denialCount(tc.wantClass, tc.wantScope); got != 1 {
				t.Fatalf("denial %s/%s = %d, want 1", tc.wantClass, tc.wantScope, got)
			}
			var total uint64
			for _, denial := range utils.ProtectionMetricsSnapshot().RateLimitDenials {
				total += denial.Count
			}
			if total != 1 {
				t.Fatalf("total denials = %d, want 1 (one rejected request)", total)
			}
		})
	}
}

// TestRateLimitLogNamesRejectingScope: the throttled warning names which
// budget rejected the request so operators can tell the cases apart.
func TestRateLimitLogNamesRejectingScope(t *testing.T) {
	cases := []struct {
		name        string
		class       utils.RateClass
		cfg         utils.RateLimitConfig
		uid         string
		remoteAddrs []string
		wantReason  string
	}{
		{
			name: "user", class: utils.RateClassUser,
			cfg: utils.RateLimitConfig{User: 100, UserPerUser: 1},
			uid: "1", remoteAddrs: []string{"198.51.100.11:1111", "198.51.100.12:1111"},
			wantReason: "reason=user",
		},
		{
			name: "global", class: utils.RateClassPublic,
			cfg: utils.RateLimitConfig{Public: 100, GlobalPublic: 1},
			uid: "0", remoteAddrs: []string{"198.51.100.13:1111", "198.51.100.14:1111"},
			wantReason: "reason=global",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			// The throttle map is package state that survives across test
			// repetitions; clear it so a repeated run logs again.
			throttledLogState.mu.Lock()
			throttledLogState.last = nil
			throttledLogState.mu.Unlock()
			cfg := tc.cfg
			cfg.Window = time.Minute
			cfg.MaxEntries = 10
			withRateLimiter(t, cfg)

			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			prevLogger := global.Logger
			global.Logger = logger
			t.Cleanup(func() { global.Logger = prevLogger })

			g := gin.New()
			g.GET("/r/:uid", asUserFromPath, RateLimit(tc.class), okHandler)
			for _, addr := range tc.remoteAddrs {
				doRequest(g, "/r/"+tc.uid, addr)
			}
			if !strings.Contains(logs.String(), tc.wantReason) {
				t.Fatalf("throttled log = %q, want it to contain %q", logs.String(), tc.wantReason)
			}
		})
	}
}

package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	apilogger "rustdesk-server/api/lib/logger"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func echoBody(c *gin.Context) {
	data, _ := io.ReadAll(c.Request.Body)
	c.String(http.StatusOK, string(data))
}

func decodeEnvelope(t *testing.T, raw string) response.Response {
	t.Helper()
	var envelope response.Response
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("decode envelope %q: %v", raw, err)
	}
	return envelope
}

func TestBodyLimitDeclaredContentLength(t *testing.T) {
	gin.SetMode(gin.TestMode)
	called := false
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/echo", func(c *gin.Context) {
		called = true
		echoBody(c)
	})

	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(strings.Repeat("a", 64))))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", w.Code)
	}
	if called {
		t.Fatal("handler must not run for an oversized declared body")
	}
	if env := decodeEnvelope(t, w.Body.String()); env.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("envelope code = %d, want 413; body=%s", env.Code, w.Body.String())
	}
}

func TestBodyLimitBoundaryAccepted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/echo", echoBody)

	exact := strings.Repeat("a", 16)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(exact)))
	if w.Code != http.StatusOK || w.Body.String() != exact {
		t.Fatalf("exactly-at-limit body: status=%d body=%q", w.Code, w.Body.String())
	}
}

func chunkedRequest(path, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	return req
}

func TestBodyLimitChunkedOverflow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/echo", echoBody)

	w := httptest.NewRecorder()
	g.ServeHTTP(w, chunkedRequest("/echo", strings.Repeat("a", 64)))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", w.Code, w.Body.String())
	}
	if env := decodeEnvelope(t, w.Body.String()); env.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("envelope code = %d, want 413", env.Code)
	}
}

func TestBodyLimitConvertsHandlerSuccessAfterOverflow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	// A handler that ignores the read error must still not report success.
	g.POST("/ignore", func(c *gin.Context) {
		_, _ = io.ReadAll(c.Request.Body)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	w := httptest.NewRecorder()
	g.ServeHTTP(w, chunkedRequest("/ignore", strings.Repeat("a", 64)))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("handler response leaked: %s", w.Body.String())
	}
}

// TestBodyLimitCountsRejections: each rejected request increments the
// protection counter exactly once, whichever path produced the 413, and an
// accepted request does not.
func TestBodyLimitCountsRejections(t *testing.T) {
	gin.SetMode(gin.TestMode)
	utils.ResetProtectionMetrics()
	t.Cleanup(utils.ResetProtectionMetrics)

	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/echo", echoBody)
	g.POST("/ignore", func(c *gin.Context) {
		_, _ = io.ReadAll(c.Request.Body)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	rejections := func() uint64 {
		return utils.ProtectionMetricsSnapshot().BodyLimitRejections
	}

	// Declared oversized Content-Length: rejected before the handler runs.
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(strings.Repeat("a", 64))))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared oversized body: status = %d, want 413", w.Code)
	}
	if got := rejections(); got != 1 {
		t.Fatalf("after declared rejection: count = %d, want 1", got)
	}

	// Streamed overflow detected while the handler reads.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, chunkedRequest("/echo", strings.Repeat("a", 64)))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked overflow: status = %d, want 413", w.Code)
	}
	if got := rejections(); got != 2 {
		t.Fatalf("after streamed rejection: count = %d, want 2", got)
	}

	// Handler ignores the read error and writes success: the writer still
	// converts it to one 413 and counts one rejection.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, chunkedRequest("/ignore", strings.Repeat("a", 64)))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("ignored overflow: status = %d, want 413", w.Code)
	}
	if got := rejections(); got != 3 {
		t.Fatalf("after converted rejection: count = %d, want 3", got)
	}

	// An accepted request is not a rejection.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader("ok")))
	if w.Code != http.StatusOK {
		t.Fatalf("accepted body: status = %d, want 200", w.Code)
	}
	if got := rejections(); got != 3 {
		t.Fatalf("after accepted request: count = %d, want 3", got)
	}
}

func TestBodyLimitRuleOverride(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{
		Default: 16,
		Rules: []BodyLimitRule{
			{Method: http.MethodPost, Path: "/api/admin/file/upload", Limit: 64},
		},
	}))
	g.POST("/api/admin/file/upload", echoBody)
	g.POST("/api/other", echoBody)

	for _, tc := range []struct {
		path string
		size int
		want int
	}{
		{"/api/admin/file/upload", 48, http.StatusOK},
		{"/api/admin/file/upload", 65, http.StatusRequestEntityTooLarge},
		{"/api/other", 48, http.StatusRequestEntityTooLarge},
	} {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(strings.Repeat("a", tc.size))))
		if w.Code != tc.want {
			t.Fatalf("%s size=%d: status = %d, want %d", tc.path, tc.size, w.Code, tc.want)
		}
	}
}

func TestServerCmdAuditBodyIsBounded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.ServerCmdAudit{}); err != nil {
		t.Fatal(err)
	}

	previousDB, previousServices := global.DB, service.AllService
	previousLogger, previousLocalizer := global.Logger, global.Localizer
	t.Cleanup(func() {
		global.DB, service.AllService = previousDB, previousServices
		global.Logger, global.Localizer = previousLogger, previousLocalizer
	})
	global.DB = db
	global.Logger = apilogger.Discard()
	global.Localizer = nil
	service.AllService = &service.Service{UserService: &service.UserService{}}

	called := false
	g := gin.New()
	// Global bound far above audit's own cap: the audit read itself must be bounded.
	g.Use(BodyLimit(BodyLimitConfig{Default: 8 << 20}))
	g.POST("/cmd", ServerCmdAudit(), func(c *gin.Context) {
		called = true
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/cmd", strings.NewReader(strings.Repeat("a", auditBodyMaxLen+1))))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", w.Code, w.Body.String())
	}
	if called {
		t.Fatal("handler must not run with an oversized audited body")
	}
	var count int64
	if err := db.Model(&model.ServerCmdAudit{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("audit rows = %d, want 0 for a rejected request", count)
	}
}

func TestServerCmdAuditReplaysAcceptedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.ServerCmdAudit{}); err != nil {
		t.Fatal(err)
	}

	previousDB, previousServices := global.DB, service.AllService
	previousLogger, previousLocalizer := global.Logger, global.Localizer
	t.Cleanup(func() {
		global.DB, service.AllService = previousDB, previousServices
		global.Logger, global.Localizer = previousLogger, previousLocalizer
	})
	global.DB = db
	global.Logger = apilogger.Discard()
	global.Localizer = nil
	service.AllService = &service.Service{UserService: &service.UserService{}}

	const payload = `{"cmd":"id","arg":"status"}`
	var got string
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 1 << 20}))
	g.POST("/cmd", ServerCmdAudit(), func(c *gin.Context) {
		data, _ := io.ReadAll(c.Request.Body)
		got = string(data)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/cmd", strings.NewReader(payload)))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if got != payload {
		t.Fatalf("handler read %q, want the replayed payload %q", got, payload)
	}
	var entry model.ServerCmdAudit
	if err := db.First(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if entry.Params != payload {
		t.Fatalf("audit params = %q, want %q", entry.Params, payload)
	}
}

func captureLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous := global.Logger
	t.Cleanup(func() { global.Logger = previous })
	buf := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	global.Logger = logger
	return buf
}

// TestBodyLimitLogsRejection: both 413 paths leave one rate-limited log line
// with the source, route and limit, and never the body.
func TestBodyLimitLogsRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	buf := captureLogger(t)
	// -count=N reruns share the package throttle state.
	throttledLogState.mu.Lock()
	throttledLogState.last = nil
	throttledLogState.mu.Unlock()

	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/secret", echoBody)
	g.POST("/ignore", func(c *gin.Context) {
		_, _ = io.ReadAll(c.Request.Body)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	post := func(path, remoteAddr, body string, chunked bool) *httptest.ResponseRecorder {
		var req *http.Request
		if chunked {
			req = chunkedRequest(path, body)
		} else {
			req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		}
		req.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	// Declared Content-Length path.
	if w := post("/secret", "198.51.100.42:1111", strings.Repeat("s", 64), false); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared path: status = %d, want 413", w.Code)
	}
	logged := buf.String()
	for _, want := range []string{"ip=198.51.100.42", "route=/secret", "limit=16"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("declared path log %q missing %q", logged, want)
		}
	}
	if strings.Contains(logged, strings.Repeat("s", 8)) {
		t.Fatalf("declared path log leaked the body: %q", logged)
	}

	// Same source within the throttle interval: suppressed.
	buf.Reset()
	post("/secret", "198.51.100.42:1111", strings.Repeat("s", 64), false)
	if buf.Len() != 0 {
		t.Fatalf("same-source rejection should be throttled, got %q", buf.String())
	}

	// Overflow path (chunked, no declared length).
	buf.Reset()
	if w := post("/ignore", "198.51.100.43:1111", strings.Repeat("o", 64), true); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("overflow path: status = %d, want 413", w.Code)
	}
	logged = buf.String()
	for _, want := range []string{"ip=198.51.100.43", "route=/ignore", "limit=16"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("overflow path log %q missing %q", logged, want)
		}
	}
	if strings.Contains(logged, strings.Repeat("o", 8)) {
		t.Fatalf("overflow path log leaked the body: %q", logged)
	}
}

// TestBodyLimitFlushAfterOverflow: a streaming handler that flushes after an
// oversized read must still produce the 413, not an early 200 header.
func TestBodyLimitFlushAfterOverflow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/stream", func(c *gin.Context) {
		_, _ = io.ReadAll(c.Request.Body)
		c.Writer.Flush()
		_, _ = c.Writer.WriteString("late")
	})

	w := httptest.NewRecorder()
	g.ServeHTTP(w, chunkedRequest("/stream", strings.Repeat("a", 64)))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "late") {
		t.Fatalf("handler output leaked after flush: %s", w.Body.String())
	}
}

// TestBodyLimitFlushCommitsResponse: once a handler flushes, the response is
// committed, so a later body overflow must not append a contradictory 413
// envelope after the flushed 200.
func TestBodyLimitFlushCommitsResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(BodyLimit(BodyLimitConfig{Default: 16}))
	g.POST("/stream", func(c *gin.Context) {
		c.Writer.Flush()
		_, _ = io.ReadAll(c.Request.Body)
		_, _ = c.Writer.WriteString("late")
	})

	w := httptest.NewRecorder()
	g.ServeHTTP(w, chunkedRequest("/stream", strings.Repeat("a", 64)))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want the committed 200; body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"code":413`) {
		t.Fatalf("contradictory 413 appended after a flushed 200: %s", w.Body.String())
	}
}

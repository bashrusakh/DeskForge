package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestPreAuthLimiterPerIPWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Unix(1_700_000_000, 0)
	limiter := newPreAuthLimiter(2, time.Minute)
	limiter.now = func() time.Time { return now }
	handler := limiter.handler()
	calls := 0
	call := func(remoteAddr string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/sysinfo", nil)
		c.Request.RemoteAddr = remoteAddr
		handler(c)
		if !c.IsAborted() {
			calls++
		}
		return rec
	}
	wantStatus := func(rec *httptest.ResponseRecorder, want int, label string) {
		if rec.Code != want {
			t.Fatalf("%s: status = %d, want %d (%s)", label, rec.Code, want, rec.Body.String())
		}
	}
	wantStatus(call("203.0.113.9:1234"), http.StatusOK, "first request")
	wantStatus(call("203.0.113.9:1234"), http.StatusOK, "second request")
	rec := call("203.0.113.9:1234")
	wantStatus(rec, http.StatusTooManyRequests, "third request")
	if calls != 2 {
		t.Fatalf("next handler calls = %d, want 2", calls)
	}
	wantStatus(call("203.0.113.10:1234"), http.StatusOK, "different IP")
	now = now.Add(time.Minute)
	wantStatus(call("203.0.113.9:1234"), http.StatusOK, "request after window")
}

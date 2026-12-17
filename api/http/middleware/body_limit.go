package middleware

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/utils"
)

// Protective request-body bounds, not commercial quotas.
const (
	// DefaultRequestBodyLimit bounds every API request body unless a route
	// rule raises it.
	DefaultRequestBodyLimit int64 = 1 << 20 // 1 MiB
	// DefaultRequestBodyLimitUpload covers the admin PNG upload: the
	// controller accepts at most 5 MiB of file bytes, plus multipart framing
	// and form fields.
	DefaultRequestBodyLimitUpload int64 = 6 << 20 // 6 MiB

	// AddressBookRequestBodyLimit covers whole-address-book synchronization
	// (POST /api/ab): the native client sends its entire address book,
	// including credentials and collection metadata, as one JSON body.
	AddressBookRequestBodyLimit int64 = 8 << 20 // 8 MiB
)

// BodyLimitRule raises (or lowers) the body bound for one registered route.
type BodyLimitRule struct {
	Method string
	Path   string // gin route pattern, e.g. /api/admin/file/upload
	Limit  int64
}

// BodyLimitConfig configures the global request-body bound.
type BodyLimitConfig struct {
	Default int64
	Rules   []BodyLimitRule
}

// BodyLimit enforces a maximum request body size before handlers run. It
// rejects a declared oversized Content-Length immediately and wraps the body
// in http.MaxBytesReader otherwise, so no downstream reader (including
// ServerCmdAudit) can consume an unbounded body. When a handler trips the
// reader, its response is replaced by a 413 envelope.
func BodyLimit(cfg BodyLimitConfig) gin.HandlerFunc {
	if cfg.Default <= 0 {
		cfg.Default = DefaultRequestBodyLimit
	}
	rules := make(map[string]int64, len(cfg.Rules))
	for _, rule := range cfg.Rules {
		// A non-positive rule is "no override": the route keeps the global
		// bound. Callers that need a protective floor for a route (such as the
		// admin upload) must resolve it when building the rule.
		if rule.Limit > 0 {
			rules[rule.Method+" "+rule.Path] = rule.Limit
		}
	}
	return func(c *gin.Context) {
		limit := cfg.Default
		if ruleLimit, ok := rules[c.Request.Method+" "+c.FullPath()]; ok {
			limit = ruleLimit
		}
		if c.Request.ContentLength > limit {
			utils.RecordBodyLimitRejection()
			logBodyLimitRejected(c, limit)
			response.FailStatus(c, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge,
				localizedMessage(c, "RequestTooLarge", "request body too large"))
			c.Abort()
			return
		}
		// Bodiless requests (static assets, SPA files, WebSocket upgrades,
		// most GETs) keep the raw writer so streaming/sendfile is untouched.
		if c.Request.Body == nil || c.Request.Body == http.NoBody {
			c.Next()
			return
		}

		overflow := false
		c.Request.Body = &maxBytesBody{
			ReadCloser: http.MaxBytesReader(c.Writer, c.Request.Body, limit),
			overflow:   &overflow,
		}
		original := c.Writer
		guarded := &bodyLimitWriter{ResponseWriter: original, overflow: &overflow, context: c, limit: limit}
		c.Writer = guarded
		c.Next()
		if overflow && !guarded.rejected && !guarded.wrote {
			guarded.reject()
		}
		c.Writer = original
	}
}

// maxBytesBody records when http.MaxBytesReader rejected the body so the
// response writer can turn whatever the handler writes into a single 413.
type maxBytesBody struct {
	io.ReadCloser
	overflow *bool
}

func (b *maxBytesBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		*b.overflow = true
	}
	return n, err
}

// bodyLimitWriter suppresses a handler's response once the request body
// overflowed and emits the project envelope with HTTP 413 instead.
//
// Read-before-write invariant: once the body read has overflowed, the 413
// must replace handler output. Every method here that can commit a response
// (WriteHeader, WriteHeaderNow, Write, WriteString, Flush) checks *overflow
// before touching the wrapped writer. A handler must therefore read the body
// before it writes or flushes: after a response is committed the header can no
// longer be replaced. Flush is guarded as well, so a streaming handler that
// reads and then flushes gets the 413 instead of an early 200. A new
// ResponseWriter method that can write or flush must preserve that check.
type bodyLimitWriter struct {
	gin.ResponseWriter
	overflow *bool
	context  *gin.Context
	limit    int64
	rejected bool
	wrote    bool
}

func (w *bodyLimitWriter) WriteHeader(code int) {
	if w.rejected {
		return
	}
	if *w.overflow && !w.wrote {
		w.reject()
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *bodyLimitWriter) WriteHeaderNow() {
	if w.rejected {
		return
	}
	if *w.overflow && !w.wrote {
		w.reject()
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeaderNow()
}

func (w *bodyLimitWriter) Write(data []byte) (int, error) {
	if w.rejected {
		return len(data), nil
	}
	if *w.overflow && !w.wrote {
		w.reject()
		return len(data), nil
	}
	w.wrote = true
	return w.ResponseWriter.Write(data)
}

func (w *bodyLimitWriter) WriteString(s string) (int, error) {
	if w.rejected {
		return len(s), nil
	}
	if *w.overflow && !w.wrote {
		w.reject()
		return len(s), nil
	}
	w.wrote = true
	return w.ResponseWriter.WriteString(s)
}

// Flush keeps the read-before-write invariant: a streaming handler that reads
// an oversized body and then flushes must get the 413, not an early 200.
func (w *bodyLimitWriter) Flush() {
	if w.rejected {
		return
	}
	if *w.overflow && !w.wrote {
		w.reject()
		return
	}
	w.ResponseWriter.Flush()
}

func (w *bodyLimitWriter) reject() {
	w.rejected = true
	utils.RecordBodyLimitRejection()
	logBodyLimitRejected(w.context, w.limit)
	message := localizedMessage(w.context, "RequestTooLarge", "request body too large")
	body, err := json.Marshal(response.Response{
		Code:    http.StatusRequestEntityTooLarge,
		Message: message,
	})
	if err != nil {
		body = []byte(`{"code":413,"message":"request body too large","data":null}`)
	}
	header := w.ResponseWriter.Header()
	header.Set("Content-Type", "application/json; charset=utf-8")
	w.ResponseWriter.WriteHeader(http.StatusRequestEntityTooLarge)
	_, _ = w.ResponseWriter.Write(body)
}

// logBodyLimitRejected records a 413 denial with its route and limit, never
// the body, throttled per source IP so an oversized-body flood cannot flood
// the server log.
func logBodyLimitRejected(c *gin.Context, limit int64) {
	ip := clientKey(c)
	logThrottled("body-limit|"+ip, "request body too large: ip=%s route=%s limit=%d", ip, requestPath(c), limit)
}

// localizedMessage translates id when the i18n bundle is initialized and
// falls back to literal otherwise (middleware can run in tests and CLI modes
// where no localizer exists).
func localizedMessage(c *gin.Context, id, literal string) string {
	if global.Localizer == nil {
		return literal
	}
	return response.TranslateMsg(c, id)
}

package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// Bounds for one server metrics document. The command channel already caps a
// response at 1 MiB; the parser enforces the same bound independently so a
// different transport, a test double or a future channel change cannot feed it
// unbounded input.
const (
	MaxServerMetricsResponse = 1 << 20 // 1 MiB
	// maxServerMetricsFields bounds the number of series one server can
	// contribute to the Prometheus output.
	maxServerMetricsFields = 64
	// maxServerMetricsFieldName bounds a JSON key.
	maxServerMetricsFieldName = 64
	// maxServerMetricsString bounds a string value kept in the JSON document.
	maxServerMetricsString = 128
	// maxServerMetricsError bounds the error text exposed to the admin.
	maxServerMetricsError = 200
)

// MetricsSnapshot is one point-in-time observability report for the admin
// dashboard: the API's own protection counters and the HBBS/HBBR metrics
// documents.
type MetricsSnapshot struct {
	Timestamp   time.Time     `json:"timestamp"`
	API         APIMetrics    `json:"api"`
	IDServer    ServerMetrics `json:"id_server"`
	RelayServer ServerMetrics `json:"relay_server"`
}

// APIMetrics is the API-local part of the snapshot.
type APIMetrics struct {
	// Version is omitted when the version resource could not be read.
	Version string `json:"version,omitempty"`
	// UptimeSeconds is omitted when the process start time is unknown: an
	// unknown uptime must never be rendered as a measured zero.
	UptimeSeconds       *int64                  `json:"uptime_seconds,omitempty"`
	RateLimitDenials    []RateLimitDenialMetric `json:"rate_limit_denials"`
	BodyLimitRejections uint64                  `json:"body_limit_rejections"`
	// BannedSources is the login-limiter ban count; omitted when the limiter
	// does not exist. Only the count is exported, never an address.
	BannedSources *int `json:"banned_sources,omitempty"`
	// Database is omitted when no database handle is available.
	Database *DatabasePoolMetrics `json:"database,omitempty"`
}

// RateLimitDenialMetric is one cell of the bounded class x scope matrix.
type RateLimitDenialMetric struct {
	Class string `json:"class"`
	Scope string `json:"scope"`
	Count uint64 `json:"count"`
}

// DatabasePoolMetrics mirrors the database/sql pool statistics exposed by
// gorm's underlying handle.
type DatabasePoolMetrics struct {
	MaxOpenConnections int   `json:"max_open_connections"`
	OpenConnections    int   `json:"open_connections"`
	InUse              int   `json:"in_use"`
	Idle               int   `json:"idle"`
	WaitCount          int64 `json:"wait_count"`
	WaitDurationMS     int64 `json:"wait_duration_ms"`
	MaxIdleClosed      int64 `json:"max_idle_closed"`
	MaxIdleTimeClosed  int64 `json:"max_idle_time_closed"`
	MaxLifetimeClosed  int64 `json:"max_lifetime_closed"`
}

// ServerMetrics is the parsed metrics document of one RustDesk server, or an
// explicit unavailable result. Available=false means unknown, never zero.
type ServerMetrics struct {
	Available bool           `json:"available"`
	Port      int            `json:"port"`
	Metrics   map[string]any `json:"metrics,omitempty"`
	Error     string         `json:"error,omitempty"`
}

// CollectMetrics gathers one snapshot. The two server commands run
// concurrently and each is bounded by the command channel's own timeout, so
// the admin request cannot block indefinitely on a server that accepts the
// connection and never closes it. bannedSources is supplied by the caller
// (nil when no login limiter exists).
func CollectMetrics(idPort, relayPort int, bannedSources *int) *MetricsSnapshot {
	var (
		wg              sync.WaitGroup
		idRaw, relayRaw string
		idErr, relayErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		idRaw, idErr = sendMetricsCommand(idPort)
	}()
	go func() {
		defer wg.Done()
		relayRaw, relayErr = sendMetricsCommand(relayPort)
	}()
	wg.Wait()

	return &MetricsSnapshot{
		Timestamp:   time.Now().UTC(),
		API:         collectAPIMetrics(bannedSources),
		IDServer:    newServerMetrics(idPort, idRaw, idErr),
		RelayServer: newServerMetrics(relayPort, relayRaw, relayErr),
	}
}

// sendMetricsCommand is the only place the metrics code talks to hbbs/hbbr.
// The response is plain text until connection close (see SendCmd).
//
// SendCmd is receiver-independent, so the nil embedded *ServerCmdService that
// service.New produces (AllService = new(Service)) is a valid method set, not
// an unavailable service: the admin dashboard dials servers the same way. Only
// a missing AllService is unavailable here; dial and response failures are
// reported by SendCmd itself.
func sendMetricsCommand(port int) (string, error) {
	if AllService == nil {
		return "", errors.New("server command service unavailable")
	}
	command, err := ParseServerCommand(model.ServerCmdTargetIdServer, "metrics", "")
	if err != nil {
		return "", err
	}
	return AllService.ServerCmdService.SendCmd(port, command)
}

func collectAPIMetrics(bannedSources *int) APIMetrics {
	counters := utils.ProtectionMetricsSnapshot()
	denials := make([]RateLimitDenialMetric, 0, len(counters.RateLimitDenials))
	for _, denial := range counters.RateLimitDenials {
		denials = append(denials, RateLimitDenialMetric{
			Class: string(denial.Class),
			Scope: string(denial.Scope),
			Count: denial.Count,
		})
	}
	metrics := APIMetrics{
		RateLimitDenials:    denials,
		BodyLimitRejections: counters.BodyLimitRejections,
		BannedSources:       bannedSources,
		Database:            databasePoolMetrics(DB),
	}
	// As with ServerCmdService, the embedded *AppService is nil in production
	// wiring and its accessors are receiver-independent. With no service state
	// at all, version and uptime are unknown and omitted.
	if AllService != nil {
		app := AllService.AppService
		metrics.Version = strings.TrimSpace(app.GetAppVersion())
		uptimeSeconds := int64(app.Uptime() / time.Second)
		metrics.UptimeSeconds = &uptimeSeconds
	}
	return metrics
}

// databasePoolMetrics reads the underlying sql.DB pool counters. gorm v1.31
// exposes them through DB(), not a gorm-owned stats type; a nil or non-SQL
// handle yields no section rather than fabricated zeros.
func databasePoolMetrics(db *gorm.DB) *DatabasePoolMetrics {
	if db == nil {
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil || sqlDB == nil {
		return nil
	}
	stats := sqlDB.Stats()
	return &DatabasePoolMetrics{
		MaxOpenConnections: stats.MaxOpenConnections,
		OpenConnections:    stats.OpenConnections,
		InUse:              stats.InUse,
		Idle:               stats.Idle,
		WaitCount:          stats.WaitCount,
		WaitDurationMS:     stats.WaitDuration.Milliseconds(),
		MaxIdleClosed:      stats.MaxIdleClosed,
		MaxIdleTimeClosed:  stats.MaxIdleTimeClosed,
		MaxLifetimeClosed:  stats.MaxLifetimeClosed,
	}
}

func newServerMetrics(port int, raw string, cmdErr error) ServerMetrics {
	if cmdErr != nil {
		return ServerMetrics{Port: port, Error: boundedMetricsError(cmdErr)}
	}
	metrics, err := ParseServerMetrics(raw)
	if err != nil {
		return ServerMetrics{Port: port, Error: boundedMetricsError(err)}
	}
	return ServerMetrics{Available: true, Port: port, Metrics: metrics}
}

// ParseServerMetrics parses exactly one JSON object of scalar fields, as
// produced by the servers' `metrics` command. It rejects (rather than
// truncates) oversized documents, too many fields, non-scalar values and
// unbounded field names or strings so neither the admin response nor the
// Prometheus label set can be inflated by a misbehaving server. Numbers stay
// json.Number to preserve the server's exact integer text.
func ParseServerMetrics(raw string) (map[string]any, error) {
	if len(raw) > MaxServerMetricsResponse {
		return nil, fmt.Errorf("response exceeds %d bytes", MaxServerMetricsResponse)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty response")
	}
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		// Never include the payload or decoder context: it may echo server
		// data that must not reach logs or the admin response.
		return nil, errors.New("invalid JSON")
	}
	// Exactly one document: trailing tokens are a protocol violation.
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after JSON document")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	if len(object) > maxServerMetricsFields {
		return nil, fmt.Errorf("too many fields: %d (max %d)", len(object), maxServerMetricsFields)
	}
	metrics := make(map[string]any, len(object))
	for key, field := range object {
		if !validMetricsFieldName(key) {
			return nil, fmt.Errorf("invalid field name %q", boundedMetricsText(key, 32))
		}
		switch typed := field.(type) {
		case json.Number:
			metrics[key] = typed
		case string:
			if len(typed) > maxServerMetricsString {
				return nil, fmt.Errorf("field %q: string value exceeds %d bytes", key, maxServerMetricsString)
			}
			metrics[key] = typed
		case bool:
			metrics[key] = typed
		default:
			return nil, fmt.Errorf("field %q is not a scalar", key)
		}
	}
	return metrics, nil
}

// validMetricsFieldName keeps Prometheus label values to the documented
// snake_case schema: a lowercase letter or underscore first, then lowercase
// letters, digits and underscores.
func validMetricsFieldName(name string) bool {
	if len(name) == 0 || len(name) > maxServerMetricsFieldName {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// boundedMetricsError keeps command and parse errors short. They are our own
// messages or network errors; no payload is ever included.
func boundedMetricsError(err error) string {
	if err == nil {
		return ""
	}
	return boundedMetricsText(err.Error(), maxServerMetricsError)
}

func boundedMetricsText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	// Cut on a rune boundary so the JSON encoder never receives invalid UTF-8.
	cut := limit
	for cut > 0 && !utf8Start(text[cut]) {
		cut--
	}
	return text[:cut]
}

func utf8Start(b byte) bool {
	return b&0xC0 != 0x80
}

// Prometheus renders the snapshot in the Prometheus text exposition format.
// Labels are limited to the fixed class/scope and server/field dimensions;
// addresses, ids and string fields are never exported. An unavailable server
// contributes no series and a field that is not a finite number or boolean is
// skipped: unknown values are omitted, not zeroed.
func (m *MetricsSnapshot) Prometheus() string {
	var w prometheusWriter
	if m == nil {
		return ""
	}
	w.writeAPI(m.API)
	w.writeServers(m.IDServer, m.RelayServer)
	return w.b.String()
}

type prometheusWriter struct {
	b strings.Builder
}

func (w *prometheusWriter) family(name, help, metricType string) {
	fmt.Fprintf(&w.b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, metricType)
}

func (w *prometheusWriter) sample(name, labels, value string) {
	w.b.WriteString(name)
	if labels != "" {
		w.b.WriteString("{")
		w.b.WriteString(labels)
		w.b.WriteString("}")
	}
	w.b.WriteString(" ")
	w.b.WriteString(value)
	w.b.WriteString("\n")
}

func labelPair(name, value string) string {
	return name + `="` + prometheusLabelValue(value) + `"`
}

func prometheusLabelValue(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return replacer.Replace(value)
}

func (w *prometheusWriter) writeAPI(api APIMetrics) {
	if api.Version != "" {
		w.family("deskforge_api_info", "API build information.", "gauge")
		w.sample("deskforge_api_info", labelPair("version", api.Version), "1")
	}
	if api.UptimeSeconds != nil {
		w.family("deskforge_api_uptime_seconds", "API process uptime.", "gauge")
		w.sample("deskforge_api_uptime_seconds", "", strconv.FormatInt(*api.UptimeSeconds, 10))
	}

	w.family("deskforge_api_rate_limit_denials_total", "Requests rejected by the endpoint-class rate limiter.", "counter")
	for _, denial := range api.RateLimitDenials {
		w.sample("deskforge_api_rate_limit_denials_total",
			labelPair("class", denial.Class)+","+labelPair("scope", denial.Scope),
			strconv.FormatUint(denial.Count, 10))
	}

	w.family("deskforge_api_body_limit_rejections_total", "Requests rejected for an oversized body.", "counter")
	w.sample("deskforge_api_body_limit_rejections_total", "", strconv.FormatUint(api.BodyLimitRejections, 10))

	if api.BannedSources != nil {
		w.family("deskforge_api_banned_sources", "Source addresses currently banned by the login limiter.", "gauge")
		w.sample("deskforge_api_banned_sources", "", strconv.Itoa(*api.BannedSources))
	}

	db := api.Database
	if db == nil {
		return
	}
	w.family("deskforge_api_db_connections", "Database connection pool size by state.", "gauge")
	w.sample("deskforge_api_db_connections", labelPair("state", "open"), strconv.Itoa(db.OpenConnections))
	w.sample("deskforge_api_db_connections", labelPair("state", "in_use"), strconv.Itoa(db.InUse))
	w.sample("deskforge_api_db_connections", labelPair("state", "idle"), strconv.Itoa(db.Idle))
	w.family("deskforge_api_db_max_open_connections", "Configured maximum of open database connections.", "gauge")
	w.sample("deskforge_api_db_max_open_connections", "", strconv.Itoa(db.MaxOpenConnections))
	w.family("deskforge_api_db_wait_total", "Total database connection waits.", "counter")
	w.sample("deskforge_api_db_wait_total", "", strconv.FormatInt(db.WaitCount, 10))
	w.family("deskforge_api_db_wait_duration_seconds_total", "Total time blocked waiting for a database connection.", "counter")
	w.sample("deskforge_api_db_wait_duration_seconds_total", "",
		strconv.FormatFloat(float64(db.WaitDurationMS)/1000, 'g', -1, 64))
	w.family("deskforge_api_db_max_idle_closed_total", "Connections closed for exceeding the idle cap.", "counter")
	w.sample("deskforge_api_db_max_idle_closed_total", "", strconv.FormatInt(db.MaxIdleClosed, 10))
	w.family("deskforge_api_db_max_idle_time_closed_total", "Connections closed for exceeding the idle time cap.", "counter")
	w.sample("deskforge_api_db_max_idle_time_closed_total", "", strconv.FormatInt(db.MaxIdleTimeClosed, 10))
	w.family("deskforge_api_db_max_lifetime_closed_total", "Connections closed for exceeding the lifetime cap.", "counter")
	w.sample("deskforge_api_db_max_lifetime_closed_total", "", strconv.FormatInt(db.MaxLifetimeClosed, 10))
}

// writeServers renders both servers under one metric family. The family header
// must appear exactly once per exposition: repeating # HELP/# TYPE for every
// server is invalid Prometheus text and a strict parser rejects the whole
// scrape. Unavailable servers and non-numeric fields contribute no series.
func (w *prometheusWriter) writeServers(id, relay ServerMetrics) {
	type serverSample struct {
		server string
		field  string
		value  string
	}
	var samples []serverSample
	for _, server := range []struct {
		name    string
		metrics ServerMetrics
	}{{"id", id}, {"relay", relay}} {
		if !server.metrics.Available {
			continue
		}
		fields := make([]string, 0, len(server.metrics.Metrics))
		for field := range server.metrics.Metrics {
			fields = append(fields, field)
		}
		sort.Strings(fields)
		for _, field := range fields {
			if value, ok := prometheusScalar(server.metrics.Metrics[field]); ok {
				samples = append(samples, serverSample{server: server.name, field: field, value: value})
			}
		}
	}
	if len(samples) == 0 {
		return
	}
	w.family("deskforge_server_metric", "Aggregate metric reported by a RustDesk server.", "gauge")
	for _, s := range samples {
		w.sample("deskforge_server_metric",
			labelPair("server", s.server)+","+labelPair("field", s.field), s.value)
	}
}

// prometheusScalar converts a parsed metrics value to a Prometheus sample
// value. Strings (such as version) are not numeric and are omitted; numbers
// must be finite and booleans become 1/0.
func prometheusScalar(value any) (string, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := strconv.ParseFloat(string(typed), 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return "", false
		}
		return strconv.FormatFloat(number, 'g', -1, 64), true
	case bool:
		if typed {
			return "1", true
		}
		return "0", true
	default:
		return "", false
	}
}

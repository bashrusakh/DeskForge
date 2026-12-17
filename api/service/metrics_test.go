package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestParseServerMetricsAcceptsScalars(t *testing.T) {
	raw := `{"version":"0.1.0","connections":5,"must_login":false,"ratio":1.5,"big":9007199254740993}`
	metrics, err := ParseServerMetrics(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := metrics["version"]; got != "0.1.0" {
		t.Fatalf("version = %#v", got)
	}
	if got, ok := metrics["connections"].(json.Number); !ok || string(got) != "5" {
		t.Fatalf("connections = %#v, want json.Number(5)", metrics["connections"])
	}
	if got := metrics["must_login"]; got != false {
		t.Fatalf("must_login = %#v", got)
	}
	if got, ok := metrics["big"].(json.Number); !ok || string(got) != "9007199254740993" {
		t.Fatalf("big = %#v, want exact integer text", metrics["big"])
	}
}

func TestParseServerMetricsRejectsMalformed(t *testing.T) {
	tooManyFields := make(map[string]int, maxServerMetricsFields+1)
	for i := 0; i <= maxServerMetricsFields; i++ {
		tooManyFields["field_"+strconv.Itoa(i)] = i
	}
	tooManyJSON, err := json.Marshal(tooManyFields)
	if err != nil {
		t.Fatalf("marshal fields: %v", err)
	}
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "   \n", want: "empty response"},
		{name: "not json", raw: "connections: 5", want: "invalid JSON"},
		{name: "truncated", raw: `{"connections":`, want: "invalid JSON"},
		{name: "trailing data", raw: `{"connections":5}{"connections":6}`, want: "trailing data"},
		{name: "array", raw: `[1,2]`, want: "not a JSON object"},
		{name: "scalar", raw: `42`, want: "not a JSON object"},
		{name: "nested object", raw: `{"nested":{"a":1}}`, want: "not a scalar"},
		{name: "nested array", raw: `{"list":[1]}`, want: "not a scalar"},
		{name: "null", raw: `{"nothing":null}`, want: "not a scalar"},
		{name: "invalid field name", raw: `{"Bad-Name":1}`, want: "invalid field name"},
		{name: "field name leading digit", raw: `{"1st":1}`, want: "invalid field name"},
		{name: "field name too long", raw: `{"` + strings.Repeat("a", maxServerMetricsFieldName+1) + `":1}`, want: "invalid field name"},
		{name: "string too long", raw: `{"version":"` + strings.Repeat("a", maxServerMetricsString+1) + `"}`, want: "string value exceeds"},
		{name: "too many fields", raw: string(tooManyJSON), want: "too many fields"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metrics, err := ParseServerMetrics(tt.raw)
			if err == nil {
				t.Fatalf("parse accepted malformed document: %#v", metrics)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

// TestParseServerMetricsSizeBound: the bound is inclusive; one byte over is
// rejected before any parsing, and no payload is echoed in the error.
func TestParseServerMetricsSizeBound(t *testing.T) {
	const payload = `{"connections":5}`
	atLimit := strings.Repeat(" ", MaxServerMetricsResponse-len(payload)) + payload
	if metrics, err := ParseServerMetrics(atLimit); err != nil || len(metrics) != 1 {
		t.Fatalf("exactly at limit: metrics=%v err=%v", metrics, err)
	}
	overLimit := atLimit + " "
	_, err := ParseServerMetrics(overLimit)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("over limit error = %v, want size rejection", err)
	}
	if strings.Contains(err.Error(), payload) {
		t.Fatalf("error leaked payload: %v", err)
	}
}

func TestServerMetricsAvailability(t *testing.T) {
	t.Run("command error", func(t *testing.T) {
		got := newServerMetrics(21115, "", errors.New("connect to server command port: refused"))
		if got.Available || got.Metrics != nil || got.Port != 21115 {
			t.Fatalf("result = %#v, want unavailable with port", got)
		}
		if !strings.Contains(got.Error, "refused") {
			t.Fatalf("error = %q", got.Error)
		}
	})
	t.Run("command error is bounded", func(t *testing.T) {
		got := newServerMetrics(21115, "", errors.New(strings.Repeat("x", maxServerMetricsError*2)))
		if len(got.Error) > maxServerMetricsError {
			t.Fatalf("error length = %d, want <= %d", len(got.Error), maxServerMetricsError)
		}
	})
	t.Run("invalid JSON", func(t *testing.T) {
		got := newServerMetrics(21115, "not-json-sentinel", nil)
		if got.Available || got.Metrics != nil {
			t.Fatalf("result = %#v, want unavailable", got)
		}
		if strings.Contains(got.Error, "sentinel") {
			t.Fatalf("error echoed payload: %q", got.Error)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		got := newServerMetrics(21117, strings.Repeat("x", MaxServerMetricsResponse+1), nil)
		if got.Available || !strings.Contains(got.Error, "exceeds") {
			t.Fatalf("result = %#v, want oversized rejection", got)
		}
	})
	t.Run("available", func(t *testing.T) {
		got := newServerMetrics(21117, `{"connections":2}`, nil)
		if !got.Available || got.Port != 21117 || got.Error != "" {
			t.Fatalf("result = %#v, want available", got)
		}
		if _, ok := got.Metrics["connections"]; !ok {
			t.Fatalf("metrics = %#v", got.Metrics)
		}
	})
}

func metricsFixture() *MetricsSnapshot {
	banned := 1
	uptime := int64(42)
	return &MetricsSnapshot{
		Timestamp: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
		API: APIMetrics{
			Version:       "1.2.3",
			UptimeSeconds: &uptime,
			RateLimitDenials: []RateLimitDenialMetric{
				{Class: "public", Scope: "ip", Count: 2},
				{Class: "user", Scope: "global", Count: 0},
			},
			BodyLimitRejections: 3,
			BannedSources:       &banned,
			Database: &DatabasePoolMetrics{
				MaxOpenConnections: 10,
				OpenConnections:    4,
				InUse:              2,
				Idle:               2,
				WaitCount:          5,
				WaitDurationMS:     1500,
				MaxIdleClosed:      1,
				MaxIdleTimeClosed:  2,
				MaxLifetimeClosed:  3,
			},
		},
		IDServer: ServerMetrics{
			Available: true,
			Port:      21115,
			Metrics: map[string]any{
				"version":      "0.1.0",
				"connections":  json.Number("5"),
				"must_login":   true,
				"ratio":        json.Number("1.5"),
				"not_a_number": json.Number("1e999"),
			},
		},
		RelayServer: ServerMetrics{
			Available: false,
			Port:      21117,
			Error:     "connect to server command port: connection refused",
		},
	}
}

func TestMetricsSnapshotJSON(t *testing.T) {
	raw, err := json.Marshal(metricsFixture())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	// UseNumber keeps the server's exact numeric text, including values that
	// do not fit a float64.
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if _, ok := document["timestamp"].(string); !ok {
		t.Fatalf("timestamp = %#v", document["timestamp"])
	}
	api, ok := document["api"].(map[string]any)
	if !ok {
		t.Fatalf("api = %#v", document["api"])
	}
	if api["version"] != "1.2.3" || api["uptime_seconds"] != json.Number("42") {
		t.Fatalf("api identity = %#v", api)
	}
	if api["body_limit_rejections"] != json.Number("3") || api["banned_sources"] != json.Number("1") {
		t.Fatalf("api counters = %#v", api)
	}
	cells, ok := api["rate_limit_denials"].([]any)
	if !ok || len(cells) != 2 {
		t.Fatalf("rate_limit_denials = %#v", api["rate_limit_denials"])
	}
	database, ok := api["database"].(map[string]any)
	if !ok || database["in_use"] != json.Number("2") || database["wait_duration_ms"] != json.Number("1500") {
		t.Fatalf("database = %#v", api["database"])
	}

	idServer, ok := document["id_server"].(map[string]any)
	if !ok || idServer["available"] != true || idServer["port"] != json.Number("21115") {
		t.Fatalf("id_server = %#v", document["id_server"])
	}
	idMetrics, ok := idServer["metrics"].(map[string]any)
	if !ok || idMetrics["connections"] != json.Number("5") || idMetrics["version"] != "0.1.0" {
		t.Fatalf("id_server metrics = %#v", idServer["metrics"])
	}
	if idMetrics["not_a_number"] != json.Number("1e999") {
		t.Fatalf("exact number text was not preserved: %#v", idMetrics["not_a_number"])
	}

	relay, ok := document["relay_server"].(map[string]any)
	if !ok || relay["available"] != false {
		t.Fatalf("relay_server = %#v", document["relay_server"])
	}
	if _, present := relay["metrics"]; present {
		t.Fatalf("unavailable relay server must not report metrics: %#v", relay)
	}
	if errorText, ok := relay["error"].(string); !ok || errorText == "" {
		t.Fatalf("unavailable relay server error = %#v", relay["error"])
	}
}

func TestMetricsPrometheusKnownData(t *testing.T) {
	text := metricsFixture().Prometheus()
	for _, want := range []string{
		`deskforge_api_info{version="1.2.3"} 1`,
		`deskforge_api_uptime_seconds 42`,
		`deskforge_api_rate_limit_denials_total{class="public",scope="ip"} 2`,
		`deskforge_api_rate_limit_denials_total{class="user",scope="global"} 0`,
		`deskforge_api_body_limit_rejections_total 3`,
		`deskforge_api_banned_sources 1`,
		`deskforge_api_db_connections{state="open"} 4`,
		`deskforge_api_db_connections{state="in_use"} 2`,
		`deskforge_api_db_connections{state="idle"} 2`,
		`deskforge_api_db_max_open_connections 10`,
		`deskforge_api_db_wait_total 5`,
		`deskforge_api_db_wait_duration_seconds_total 1.5`,
		`deskforge_api_db_max_idle_closed_total 1`,
		`deskforge_api_db_max_idle_time_closed_total 2`,
		`deskforge_api_db_max_lifetime_closed_total 3`,
		`deskforge_server_metric{server="id",field="connections"} 5`,
		`deskforge_server_metric{server="id",field="must_login"} 1`,
		`deskforge_server_metric{server="id",field="ratio"} 1.5`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("prometheus output missing %q\n%s", want, text)
		}
	}
	for _, forbidden := range []string{
		`server="relay"`, // unavailable: no series, not zeros
		`field="version"`,
		`0.1.0`,                // string field value
		`field="not_a_number"`, // non-finite number
		`1e999`,
		`21117`, // port/address never exported
		`refused`,
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("prometheus output leaked %q\n%s", forbidden, text)
		}
	}
}

func TestMetricsPrometheusUnavailableData(t *testing.T) {
	snapshot := &MetricsSnapshot{
		API: APIMetrics{
			RateLimitDenials: []RateLimitDenialMetric{
				{Class: "public", Scope: "ip", Count: 0},
			},
			Database: nil,
		},
		IDServer:    ServerMetrics{Available: false, Port: 21115, Error: "timeout"},
		RelayServer: ServerMetrics{Available: false, Port: 21117, Error: "invalid JSON"},
	}
	text := snapshot.Prometheus()
	if !strings.Contains(text, `deskforge_api_rate_limit_denials_total{class="public",scope="ip"} 0`) {
		t.Fatalf("known counter zero must still be exported:\n%s", text)
	}
	for _, forbidden := range []string{
		`deskforge_api_info`,
		`deskforge_api_uptime_seconds`,
		`deskforge_api_banned_sources`,
		`deskforge_api_db_`,
		`deskforge_server_metric`,
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("unavailable data rendered %q:\n%s", forbidden, text)
		}
	}
}

func TestPrometheusNilSnapshot(t *testing.T) {
	var snapshot *MetricsSnapshot
	if text := snapshot.Prometheus(); text != "" {
		t.Fatalf("nil snapshot rendered %q", text)
	}
}

func TestPrometheusLabelEscaping(t *testing.T) {
	got := prometheusLabelValue("a\\b\"c\nd")
	want := `a\\b\"c\nd`
	if got != want {
		t.Fatalf("escaped = %q, want %q", got, want)
	}
}

// validatePrometheusExposition strictly checks the subset of the text
// exposition format this package emits. github.com/prometheus/common/expfmt is
// the reference parser, but it is not a dependency of this module (go.mod), and
// adding it for one test would change the module graph; the checks below cover
// the defects that matter here: unique HELP/TYPE per family, headers before the
// family's samples, well-formed labels and values, and no duplicate series.
func validatePrometheusExposition(text string) error {
	if text == "" {
		return errors.New("empty exposition")
	}
	if !strings.HasSuffix(text, "\n") {
		return errors.New("exposition does not end with a line feed")
	}
	helpSeen := make(map[string]bool)
	typeSeen := make(map[string]bool)
	sampleSeen := make(map[string]bool)
	series := make(map[string]bool)
	for lineNo, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		where := fmt.Sprintf("line %d %q", lineNo+1, line)
		if line == "" {
			return fmt.Errorf("%s: empty line", where)
		}
		if strings.HasPrefix(line, "#") {
			parts := strings.SplitN(line, " ", 4)
			if len(parts) < 3 || (parts[1] != "HELP" && parts[1] != "TYPE") {
				return fmt.Errorf("%s: unsupported comment", where)
			}
			name := parts[2]
			if !validMetricName(name) {
				return fmt.Errorf("%s: invalid metric name %q", where, name)
			}
			if sampleSeen[name] {
				return fmt.Errorf("%s: %s after samples of %q", where, parts[1], name)
			}
			switch parts[1] {
			case "HELP":
				if helpSeen[name] {
					return fmt.Errorf("%s: second HELP line for metric name %q", where, name)
				}
				if typeSeen[name] {
					return fmt.Errorf("%s: HELP after TYPE for %q", where, name)
				}
				helpSeen[name] = true
				if len(parts) == 4 {
					if err := validateHelpEscapes(parts[3]); err != nil {
						return fmt.Errorf("%s: %w", where, err)
					}
				}
			case "TYPE":
				if typeSeen[name] {
					return fmt.Errorf("%s: second TYPE line for metric name %q", where, name)
				}
				typeSeen[name] = true
				if len(parts) != 4 {
					return fmt.Errorf("%s: TYPE without a value", where)
				}
				switch parts[3] {
				case "counter", "gauge", "histogram", "summary", "untyped":
				default:
					return fmt.Errorf("%s: invalid metric type %q", where, parts[3])
				}
			}
			continue
		}

		name, labels, value, err := parsePrometheusSample(line)
		if err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if !helpSeen[name] || !typeSeen[name] {
			return fmt.Errorf("%s: sample for %q without HELP/TYPE", where, name)
		}
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return fmt.Errorf("%s: invalid sample value %q", where, value)
		}
		key := name
		if len(labels) > 0 {
			sorted := append([]string(nil), labels...)
			sort.Strings(sorted)
			key += "{" + strings.Join(sorted, ",") + "}"
		}
		if series[key] {
			return fmt.Errorf("%s: duplicate series %s", where, key)
		}
		series[key] = true
		sampleSeen[name] = true
	}
	return nil
}

func parsePrometheusSample(line string) (name string, labels []string, value string, err error) {
	i := 0
	for i < len(line) && isMetricNameChar(line[i]) {
		i++
	}
	name = line[:i]
	if !validMetricName(name) {
		return "", nil, "", fmt.Errorf("invalid metric name %q", name)
	}
	rest := line[i:]
	if strings.HasPrefix(rest, "{") {
		labels, rest, err = parsePrometheusLabels(rest[1:])
		if err != nil {
			return "", nil, "", err
		}
	}
	if !strings.HasPrefix(rest, " ") {
		return "", nil, "", errors.New("missing space before value")
	}
	value = rest[1:]
	if value == "" || strings.ContainsAny(value, " \t") {
		return "", nil, "", fmt.Errorf("invalid value %q", value)
	}
	return name, labels, value, nil
}

// parsePrometheusLabels parses the label set after "{" up to and including its
// closing brace and returns the raw name="escaped value" pairs.
func parsePrometheusLabels(text string) (pairs []string, rest string, err error) {
	seen := make(map[string]bool)
	i := 0
	for {
		start := i
		for i < len(text) && isLabelNameChar(text[i]) {
			i++
		}
		labelName := text[start:i]
		if !validLabelName(labelName) {
			return nil, "", fmt.Errorf("invalid label name %q", labelName)
		}
		if seen[labelName] {
			return nil, "", fmt.Errorf("duplicate label name %q", labelName)
		}
		seen[labelName] = true
		if i >= len(text) || text[i] != '=' {
			return nil, "", fmt.Errorf("label %q without '='", labelName)
		}
		i++
		if i >= len(text) || text[i] != '"' {
			return nil, "", fmt.Errorf("label %q value is not quoted", labelName)
		}
		i++
		valueStart := i
		for i < len(text) && text[i] != '"' {
			if text[i] == '\\' {
				i++
				if i >= len(text) {
					return nil, "", errors.New("unterminated label escape")
				}
				switch text[i] {
				case '\\', '"', 'n':
				default:
					return nil, "", fmt.Errorf("invalid label escape %q", `\`+string(text[i]))
				}
			}
			i++
		}
		if i >= len(text) {
			return nil, "", fmt.Errorf("unterminated label value for %q", labelName)
		}
		pairs = append(pairs, labelName+"="+text[valueStart:i])
		i++ // closing quote
		if i >= len(text) {
			return nil, "", errors.New("unterminated label set")
		}
		switch text[i] {
		case ',':
			i++
		case '}':
			return pairs, text[i+1:], nil
		default:
			return nil, "", fmt.Errorf("unexpected %q in label set", text[i])
		}
	}
}

func validateHelpEscapes(help string) error {
	for i := 0; i < len(help); i++ {
		if help[i] != '\\' {
			continue
		}
		i++
		if i >= len(help) {
			return errors.New("unterminated HELP escape")
		}
		if help[i] != '\\' && help[i] != 'n' {
			return fmt.Errorf("invalid HELP escape %q", `\`+string(help[i]))
		}
	}
	return nil
}

func validMetricName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isMetricNameChar(name[i]) {
			return false
		}
		if i == 0 && !isMetricNameStart(name[i]) {
			return false
		}
	}
	return true
}

func isMetricNameStart(c byte) bool {
	return c == '_' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isMetricNameChar(c byte) bool {
	return isMetricNameStart(c) || (c >= '0' && c <= '9')
}

func validLabelName(name string) bool {
	if name == "" || !(name[0] == '_' || (name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !isLabelNameChar(name[i]) {
			return false
		}
	}
	return true
}

func isLabelNameChar(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func requireValidExposition(t *testing.T, text string) {
	t.Helper()
	if err := validatePrometheusExposition(text); err != nil {
		t.Fatalf("invalid Prometheus exposition: %v\n%s", err, text)
	}
}

// TestPrometheusValidatorRejectsInvalid proves the local strict check above is
// not vacuous: each malformed document fails for the intended reason.
func TestPrometheusValidatorRejectsInvalid(t *testing.T) {
	valid := "# HELP m help\n# TYPE m gauge\nm{a=\"b\"} 1\n"
	if err := validatePrometheusExposition(valid); err != nil {
		t.Fatalf("valid exposition rejected: %v", err)
	}
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "second HELP", text: "# HELP m h\n# TYPE m gauge\n# HELP m h\nm 1\n", want: "second HELP"},
		{name: "second TYPE", text: "# HELP m h\n# TYPE m gauge\n# TYPE m gauge\nm 1\n", want: "second TYPE"},
		{name: "HELP after sample", text: "# HELP m h\n# TYPE m gauge\nm 1\n# HELP m h\n", want: "after samples"},
		{name: "sample without family", text: "m 1\n", want: "without HELP/TYPE"},
		{name: "invalid label escape", text: "# HELP m h\n# TYPE m gauge\nm{a=\"\\x\"} 1\n", want: "invalid label escape"},
		{name: "unquoted label value", text: "# HELP m h\n# TYPE m gauge\nm{a=b} 1\n", want: "not quoted"},
		{name: "duplicate label name", text: "# HELP m h\n# TYPE m gauge\nm{a=\"b\",a=\"c\"} 1\n", want: "duplicate label name"},
		{name: "duplicate series", text: "# HELP m h\n# TYPE m gauge\nm{a=\"b\"} 1\nm{a=\"b\"} 2\n", want: "duplicate series"},
		{name: "invalid value", text: "# HELP m h\n# TYPE m gauge\nm 1 2\n", want: "invalid value"},
		{name: "missing line feed", text: "# HELP m h\n# TYPE m gauge\nm 1", want: "line feed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePrometheusExposition(tt.text)
			if err == nil {
				t.Fatalf("invalid exposition accepted:\n%s", tt.text)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

// TestMetricsPrometheusBothServersAvailable: one family header for the server
// metric regardless of how many servers are available, with every series kept
// distinct by the server label.
func TestMetricsPrometheusBothServersAvailable(t *testing.T) {
	uptime := int64(7)
	snapshot := &MetricsSnapshot{
		API: APIMetrics{
			Version:       `1.2 "beta"`,
			UptimeSeconds: &uptime,
		},
		IDServer: ServerMetrics{
			Available: true,
			Port:      21115,
			Metrics: map[string]any{
				"connections": json.Number("5"),
				"must_login":  true,
				"version":     "0.1.0",
			},
		},
		RelayServer: ServerMetrics{
			Available: true,
			Port:      21117,
			Metrics: map[string]any{
				"connections": json.Number("9"),
				"active":      json.Number("2"),
				"uptime_secs": json.Number("123"),
			},
		},
	}
	text := snapshot.Prometheus()
	requireValidExposition(t, text)
	if got := strings.Count(text, "# HELP deskforge_server_metric "); got != 1 {
		t.Fatalf("deskforge_server_metric HELP count = %d, want 1:\n%s", got, text)
	}
	if got := strings.Count(text, "# TYPE deskforge_server_metric "); got != 1 {
		t.Fatalf("deskforge_server_metric TYPE count = %d, want 1:\n%s", got, text)
	}
	for _, want := range []string{
		`deskforge_api_info{version="1.2 \"beta\""} 1`,
		`deskforge_api_uptime_seconds 7`,
		`deskforge_server_metric{server="id",field="connections"} 5`,
		`deskforge_server_metric{server="id",field="must_login"} 1`,
		`deskforge_server_metric{server="relay",field="connections"} 9`,
		`deskforge_server_metric{server="relay",field="active"} 2`,
		`deskforge_server_metric{server="relay",field="uptime_secs"} 123`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("prometheus output missing %q\n%s", want, text)
		}
	}
	if strings.Contains(text, `field="version"`) {
		t.Errorf("string field exported as a sample:\n%s", text)
	}
}

// TestCollectMetricsProductionShapedWiring uses service.New's real wiring
// (AllService = new(Service), every embedded service pointer nil) and proves
// the metrics command is actually dialed: a live command server answers and a
// closed port yields the dial error, not the "service unavailable" guard.
func TestCollectMetricsProductionShapedWiring(t *testing.T) {
	previousAll, previousConfig, previousDB := AllService, Config, DB
	previousLogger, previousJwt, previousLock := Logger, Jwt, Lock
	t.Cleanup(func() {
		AllService, Config, DB = previousAll, previousConfig, previousDB
		Logger, Jwt, Lock = previousLogger, previousJwt, previousLock
	})
	New(nil, nil, nil, nil, nil)
	if AllService == nil || AllService.ServerCmdService != nil || AllService.AppService != nil {
		t.Fatalf("service.New wiring changed; this test must exercise nil embedded services: %#v", AllService)
	}

	idPort := startMetricsCommandServer(t, `{"connections":7}`)
	relayPort := startMetricsCommandServer(t, `{"active":2}`)
	snapshot := CollectMetrics(idPort, relayPort, nil)
	if !snapshot.IDServer.Available || !snapshot.RelayServer.Available {
		t.Fatalf("servers not queried through production wiring: id=%#v relay=%#v",
			snapshot.IDServer, snapshot.RelayServer)
	}
	if got := snapshot.IDServer.Metrics["connections"]; got != json.Number("7") {
		t.Fatalf("id connections = %#v", got)
	}
	if snapshot.API.UptimeSeconds == nil {
		t.Fatal("uptime unknown although the app service state exists")
	}
	if text := snapshot.Prometheus(); !strings.Contains(text, "deskforge_api_uptime_seconds") {
		t.Fatalf("known uptime not exported:\n%s", text)
	}

	closedPort := closedLoopbackPort(t)
	snapshot = CollectMetrics(closedPort, closedPort, nil)
	for name, server := range map[string]ServerMetrics{"id": snapshot.IDServer, "relay": snapshot.RelayServer} {
		if server.Available {
			t.Fatalf("%s server reported available without a listener: %#v", name, server)
		}
		if !strings.Contains(server.Error, "connect to server command port") {
			t.Fatalf("%s error = %q, want the dial error proving the command was attempted", name, server.Error)
		}
	}
}

func closedLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return port
}

// TestCollectMetricsUnknownUptime: without service state, version and uptime
// are unknown and must be omitted from both formats, never reported as an
// empty string or a measured zero.
func TestCollectMetricsUnknownUptime(t *testing.T) {
	previousAll, previousDB := AllService, DB
	AllService, DB = nil, nil
	t.Cleanup(func() { AllService, DB = previousAll, previousDB })

	snapshot := CollectMetrics(1, 2, nil)
	if snapshot.API.UptimeSeconds != nil {
		t.Fatalf("uptime = %d, want unknown", *snapshot.API.UptimeSeconds)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	api, ok := document["api"].(map[string]any)
	if !ok {
		t.Fatalf("api = %#v", document["api"])
	}
	for _, key := range []string{"uptime_seconds", "version"} {
		if _, present := api[key]; present {
			t.Fatalf("unknown %q was reported: %#v", key, api)
		}
	}
	text := snapshot.Prometheus()
	for _, forbidden := range []string{"deskforge_api_uptime_seconds", "deskforge_api_info"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("unknown data exported %q:\n%s", forbidden, text)
		}
	}
}

func TestBoundedMetricsTextKeepsValidUTF8(t *testing.T) {
	got := boundedMetricsText(strings.Repeat("ж", 100), 5)
	if len(got) > 5 || !utf8.ValidString(got) {
		t.Fatalf("bounded text = %q (len %d), want valid UTF-8 within 5 bytes", got, len(got))
	}
}

func TestDatabasePoolMetrics(t *testing.T) {
	if got := databasePoolMetrics(nil); got != nil {
		t.Fatalf("nil database = %#v, want omitted", got)
	}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	pool := databasePoolMetrics(db)
	if pool == nil {
		t.Fatal("sqlite handle should expose pool statistics")
	}
	if pool.OpenConnections < 0 || pool.InUse < 0 || pool.Idle < 0 {
		t.Fatalf("pool = %#v", pool)
	}
}

// TestCollectMetricsFromCommandChannel exercises the real transport against
// two loopback listeners and proves the parsed documents land in the snapshot.
func TestCollectMetricsFromCommandChannel(t *testing.T) {
	idPort := startMetricsCommandServer(t, `{"connections":7,"version":"0.1.0"}`)
	relayPort := startMetricsCommandServer(t, `{"active":2,"blocklist_entries":0}`)

	previousServices := AllService
	AllService = &Service{ServerCmdService: &ServerCmdService{}}
	t.Cleanup(func() { AllService = previousServices })

	start := time.Now()
	snapshot := CollectMetrics(idPort, relayPort, nil)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("collect took %s, want a bounded response", elapsed)
	}
	if !snapshot.IDServer.Available || !snapshot.RelayServer.Available {
		t.Fatalf("servers unavailable: id=%#v relay=%#v", snapshot.IDServer, snapshot.RelayServer)
	}
	if got, ok := snapshot.IDServer.Metrics["connections"].(json.Number); !ok || string(got) != "7" {
		t.Fatalf("id connections = %#v", snapshot.IDServer.Metrics["connections"])
	}
	if got, ok := snapshot.RelayServer.Metrics["active"].(json.Number); !ok || string(got) != "2" {
		t.Fatalf("relay active = %#v", snapshot.RelayServer.Metrics["active"])
	}
}

// startMetricsCommandServer accepts one command-channel connection, verifies
// the metrics command, writes response and closes (the channel is read until
// EOF).
func startMetricsCommandServer(t *testing.T, response string) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		// The validated wire command carries no trailing space for an
		// argument-less command; the daemons trim the optional newline.
		command := make([]byte, len("metrics"))
		if _, err := io.ReadFull(conn, command); err != nil {
			return
		}
		if string(command) != "metrics" {
			return
		}
		_, _ = io.WriteString(conn, response)
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

// TestCollectMetricsWithoutServices: missing services are reported as
// unavailable instead of panicking or fabricating zeros.
func TestCollectMetricsWithoutServices(t *testing.T) {
	previousServices, previousDB := AllService, DB
	AllService, DB = nil, nil
	t.Cleanup(func() { AllService, DB = previousServices, previousDB })

	snapshot := CollectMetrics(1, 2, nil)
	if snapshot == nil {
		t.Fatal("nil snapshot")
	}
	if snapshot.IDServer.Available || snapshot.RelayServer.Available {
		t.Fatalf("servers reported available without a command service: %#v %#v", snapshot.IDServer, snapshot.RelayServer)
	}
	if snapshot.API.Database != nil || snapshot.API.BannedSources != nil {
		t.Fatalf("unknown api sections must be omitted: %#v", snapshot.API)
	}
	if snapshot.API.UptimeSeconds != nil {
		t.Fatalf("unknown uptime must be omitted, got %d", *snapshot.API.UptimeSeconds)
	}
	if snapshot.Timestamp.IsZero() {
		t.Fatal("timestamp missing")
	}
}

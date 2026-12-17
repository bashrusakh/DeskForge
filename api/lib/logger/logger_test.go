package logger

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// preserveDefault restores the process-wide slog default after a test that
// calls New or newWithStdout, both of which call slog.SetDefault.
func preserveDefault(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"trace":   LevelTrace,
		"debug":   slog.LevelDebug,
		"info":    slog.LevelInfo,
		"warn":    slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
		"fatal":   slog.LevelError,
		"panic":   slog.LevelError,
		"INFO":    slog.LevelInfo,
	}
	for name, want := range cases {
		got, known := parseLevel(name)
		if !known {
			t.Errorf("parseLevel(%q) reported an unknown level", name)
		}
		if got != want {
			t.Errorf("parseLevel(%q) = %v, want %v", name, got, want)
		}
	}
	if got, known := parseLevel("bogus"); known || got != slog.LevelDebug {
		t.Errorf("parseLevel(%q) = %v, known %v; want debug fallback, unknown", "bogus", got, known)
	}
	if LevelTrace >= slog.LevelDebug {
		t.Errorf("LevelTrace %v is not below debug %v", LevelTrace, slog.LevelDebug)
	}
}

func TestNewUnknownLevelFallsBackToDebugWithWarning(t *testing.T) {
	preserveDefault(t)
	var out bytes.Buffer
	l := newWithStdout(&Config{Level: "bogus"}, &out)
	l.Debug("debug record")
	got := out.String()
	if !strings.Contains(got, "unknown log level; falling back to debug") || !strings.Contains(got, "level=bogus") {
		t.Fatalf("missing warning naming the bad level: %s", got)
	}
	if !strings.Contains(got, "level=DEBUG") || !strings.Contains(got, "debug record") {
		t.Fatalf("fallback did not keep debug records visible: %s", got)
	}
}

func TestFormatAttrGuardsNonTimeValue(t *testing.T) {
	a := slog.Attr{Key: slog.TimeKey, Value: slog.StringValue("not a time")}
	if got := formatAttr(nil, a); got.Value.String() != "not a time" {
		t.Fatalf("formatAttr changed a non-time value: %v", got)
	}
}

func TestFormatAttrTime(t *testing.T) {
	ts := time.Date(2026, 12, 17, 4, 40, 57, 123456789, time.FixedZone("test", 11*60*60))
	a := slog.Time(slog.TimeKey, ts)
	if got := formatAttr(nil, a).Value.String(); got != "[2026-12-17 04:40:57.123456 +11:00]" {
		t.Fatalf("unexpected timestamp: %q", got)
	}
	if got := formatAttr([]string{"details"}, a); !got.Equal(a) {
		t.Fatalf("formatAttr changed a grouped attribute: %v", got)
	}
}

func TestNewTextPresentation(t *testing.T) {
	preserveDefault(t)
	for _, reportCaller := range []bool{false, true} {
		var out bytes.Buffer
		l := newWithStdout(&Config{Level: "info", ReportCaller: reportCaller}, &out)
		l.Warn("example warning", "user_id", 42)
		got := out.String()
		if !strings.Contains(got, "level=WARN") ||
			!strings.Contains(got, "component=api") ||
			!strings.Contains(got, "user_id=42") ||
			!strings.Contains(got, `msg="example warning"`) {
			t.Fatalf("missing standard log fields: %q", got)
		}
		if strings.Contains(got, "source=") != reportCaller {
			t.Fatalf("reportCaller=%v: %q", reportCaller, got)
		}
		if reportCaller && !strings.Contains(got, "source=logger_test.go:") {
			t.Fatalf("expected short source file and line: %q", got)
		}
		if strings.Count(got, "\n") != 1 {
			t.Fatalf("expected one physical log line: %q", got)
		}
	}
}

func TestRotationBounds(t *testing.T) {
	r := newRotatingLogger(filepath.Join(t.TempDir(), "api.log"))
	if r.MaxSize != 10 || r.MaxBackups != 10 {
		t.Fatalf("rotation bounds = MaxSize %d, MaxBackups %d; want 10 MB, 10 backups", r.MaxSize, r.MaxBackups)
	}
	if r.FileMode != 0o640 {
		t.Fatalf("backup file mode = %o, want 0640", r.FileMode)
	}
	if !r.LocalTime {
		t.Fatal("backup timestamps are not in local time")
	}
}

func TestNewWritesToFileAndStdout(t *testing.T) {
	preserveDefault(t)
	path := filepath.Join(t.TempDir(), "api.log")
	var stdout bytes.Buffer
	l := newWithStdout(&Config{Path: path, Level: "info"}, &stdout)
	l.Info("hello both sinks")
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"file": string(file), "stdout": stdout.String()} {
		if !strings.Contains(got, "hello both sinks") {
			t.Errorf("%s missing the record: %q", name, got)
		}
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestFanoutKeepsWritingAfterSinkFailure(t *testing.T) {
	var got bytes.Buffer
	record := []byte("survives one failing sink\n")
	n, err := (fanout{writers: []io.Writer{failWriter{}, &got}}).Write(record)
	if err != nil {
		t.Fatalf("fanout reported an error although one sink succeeded: %v", err)
	}
	if n != len(record) {
		t.Fatalf("fanout wrote %d bytes, want %d", n, len(record))
	}
	if !strings.Contains(got.String(), "survives one failing sink") {
		t.Fatalf("working sink missed the record: %q", got.String())
	}
	if _, err := (fanout{writers: []io.Writer{failWriter{}, failWriter{}}}).Write(record); err == nil {
		t.Fatal("fanout reported success although every sink failed")
	}
}

func TestErrorWriterBuffersAcrossWrites(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	w := ErrorWriter(l)
	if _, err := w.Write([]byte("hel")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("lo\nwor")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("ld\npartial")); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "msg=hello") || !strings.Contains(got, "msg=world") {
		t.Fatalf("buffered lines not emitted: %s", got)
	}
	if strings.Contains(got, "partial") {
		t.Fatalf("incomplete line emitted early: %s", got)
	}
	if !strings.Contains(got, "level=ERROR") {
		t.Fatalf("lines not emitted at error level: %s", got)
	}
}

func TestNewWithFilePathCreatesLogFile(t *testing.T) {
	preserveDefault(t)
	path := filepath.Join(t.TempDir(), "sub", "api.log")
	l := New(&Config{Path: path, Level: "info"})
	l.Info("hello file")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Fatal("log file is empty")
	}
	if perm := info.Mode().Perm(); perm&0o600 != 0o600 {
		t.Fatalf("log file mode = %o, want owner read/write set", perm)
	} else if perm&^0o640 != 0 {
		t.Fatalf("log file mode = %o, want no permissions beyond 0640", perm)
	}
}

func TestNewTightensExistingLogFileMode(t *testing.T) {
	preserveDefault(t)
	cases := map[string]struct {
		before os.FileMode
		after  os.FileMode
	}{
		// An upgraded deployment can leave a world-readable file behind.
		"world-readable is tightened": {0o644, 0o640},
		// The fix must never add group or world access.
		"private file is not widened": {0o600, 0o600},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "api.log")
			if err := os.WriteFile(path, []byte("existing\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.before); err != nil {
				t.Fatal(err)
			}
			_ = New(&Config{Path: path, Level: "info"})
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != tc.after {
				t.Fatalf("log file mode = %o after New on an existing %o file, want %o", perm, tc.before, tc.after)
			}
		})
	}
}

func TestNewLeavesNonRegularTargetUntouched(t *testing.T) {
	preserveDefault(t)
	before, err := os.Stat(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if before.Mode().IsRegular() {
		t.Skipf("%s is a regular file on this platform; a non-regular target is needed", os.DevNull)
	}
	var stdout bytes.Buffer
	_ = newWithStdout(&Config{Path: os.DevNull, Level: "info"}, &stdout)
	after, err := os.Stat(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode() != before.Mode() {
		t.Fatalf("%s mode changed from %v to %v", os.DevNull, before.Mode(), after.Mode())
	}
}

func TestGormWriterPrintf(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	GormWriter(l).Printf("sql %s %d", "query", 7)
	if !strings.Contains(buf.String(), "sql query 7") {
		t.Fatalf("gorm writer output = %s", buf.String())
	}
}

func TestDiscardIsNonNil(t *testing.T) {
	if Discard() == nil {
		t.Fatal("Discard returned nil")
	}
}

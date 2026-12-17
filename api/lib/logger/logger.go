package logger

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/DeRuina/timberjack"
)

const (
	DebugMode   = "debug"
	ReleaseMode = "release"
)

// LevelTrace is below slog.LevelDebug, preserving the legacy trace level.
const LevelTrace = slog.LevelDebug - 4

type Config struct {
	Path         string
	Level        string
	ReportCaller bool
}

// parseLevel maps a configured level name to a slog level. The second result
// reports whether the name was recognized; an unknown name falls back to debug
// so a typo cannot crash-loop the server.
func parseLevel(name string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "trace":
		return LevelTrace, true
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error", "fatal", "panic":
		return slog.LevelError, true
	default:
		return slog.LevelDebug, false
	}
}

// formatAttr uses the standard TextHandler attribute hook to keep timestamps
// comparable with native server logs and omit build-machine source paths.
func formatAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) != 0 {
		return a
	}
	switch a.Key {
	case slog.TimeKey:
		if a.Value.Kind() == slog.KindTime {
			a.Value = slog.StringValue(a.Value.Time().Format("[2006-01-02 15:04:05.000000 -07:00]"))
		}
	case slog.SourceKey:
		if source, ok := a.Value.Any().(*slog.Source); ok && source != nil {
			short := *source
			short.File = filepath.Base(short.File)
			a.Value = slog.AnyValue(&short)
		}
	}
	return a
}

// newRotatingLogger builds the file writer with the documented rotation bounds:
// 10 MB per file, at most 10 gzip-compressed backups, never deleted by age.
// LocalTime keeps backup filenames in the same zone as the log records (the
// container image sets TZ=UTC, but a bare host need not be UTC). FileMode is
// restrictive because the log can contain the generated admin password.
func newRotatingLogger(path string) *timberjack.Logger {
	return &timberjack.Logger{
		Filename:    path,
		MaxSize:     10,
		MaxBackups:  10,
		MaxAge:      0,
		Compression: "gzip",
		LocalTime:   true,
		FileMode:    0o640,
	}
}

func New(c *Config) *slog.Logger {
	return newWithStdout(c, os.Stdout)
}

// newWithStdout is New with an injectable stdout sink so tests can observe
// records without capturing the process stdout.
func newWithStdout(c *Config, stdout io.Writer) *slog.Logger {
	level, known := parseLevel(c.Level)

	f := c.Path
	var write io.Writer
	if f != "" {
		dir := filepath.Dir(f)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			panic(fmt.Sprintf("open log file fail!: %v", err))
		}
		probe, err := os.OpenFile(f, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
		if err != nil {
			panic(fmt.Sprintf("open log file fail!: %v", err))
		}
		info, err := probe.Stat()
		if err != nil {
			panic(fmt.Sprintf("open log file fail!: %v", err))
		}
		if err := probe.Close(); err != nil {
			panic(fmt.Sprintf("open log file fail!: %v", err))
		}
		// The open above keeps an existing file's mode; the log can contain the
		// generated admin password, so tighten anything beyond 0640. Only bits
		// are removed: an already-private file is left untouched. A non-regular
		// target (device, pipe) has no log-file mode and keeps its own.
		if info.Mode().IsRegular() {
			if perm := info.Mode().Perm(); perm&^0o640 != 0 {
				if err := os.Chmod(f, perm&0o640); err != nil {
					panic(fmt.Sprintf("open log file fail!: %v", err))
				}
			}
		}
		write = fanout{writers: []io.Writer{newRotatingLogger(f), stdout}}
	} else {
		write = stdout
	}

	handler := slog.NewTextHandler(write, &slog.HandlerOptions{
		Level:       level,
		AddSource:   c.ReportCaller,
		ReplaceAttr: formatAttr,
	})
	l := slog.New(handler).With("component", "api")
	if !known {
		l.Warn("unknown log level; falling back to debug", "level", c.Level)
	}
	slog.SetDefault(l)
	return l
}

// fanout writes each record to every destination, best effort: a failing sink
// never suppresses the others, and the write fails only when every sink fails.
// slog ignores handler write errors, so keeping the surviving copy matters more
// than reporting the first failure.
type fanout struct {
	writers []io.Writer
}

func (f fanout) Write(p []byte) (int, error) {
	var firstErr error
	wrote := false
	for _, w := range f.writers {
		n, err := w.Write(p)
		if err == nil && n == len(p) {
			wrote = true
			continue
		}
		if err == nil {
			err = io.ErrShortWrite
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if wrote {
		return len(p), nil
	}
	if firstErr == nil {
		firstErr = io.ErrShortWrite
	}
	return 0, firstErr
}

// Discard returns a logger that discards all records, for tests.
func Discard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: LevelTrace}))
}

type lineWriter struct {
	mu  sync.Mutex
	l   *slog.Logger
	buf []byte
}

// ErrorWriter returns an io.Writer that buffers across writes and emits each
// complete line at error level, for integrations such as gin's error writer.
func ErrorWriter(l *slog.Logger) io.Writer {
	return &lineWriter{l: l}
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimRight(w.buf[:i], "\r")
		w.buf = append([]byte(nil), w.buf[i+1:]...)
		if w.l != nil {
			w.l.Error(string(line))
		}
	}
	return len(p), nil
}

type printfWriter struct {
	l *slog.Logger
}

// PrintfWriter is the Printf-style writer GORM expects.
type PrintfWriter interface {
	Printf(format string, args ...any)
}

// GormWriter adapts a slog logger to the Printf-style writer GORM expects.
func GormWriter(l *slog.Logger) PrintfWriter {
	return printfWriter{l: l}
}

func (w printfWriter) Printf(format string, args ...any) {
	if w.l != nil {
		w.l.Info(fmt.Sprintf(format, args...))
	}
}

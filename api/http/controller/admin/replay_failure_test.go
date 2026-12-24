package admin

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
)

func TestReplayServerCmdsReportsStateReadFailure(t *testing.T) {
	setNativeStartupEnv(t, nil)
	_, sqlDB := setupServerCmdTest(t, 32116, 32118)
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previousLogger := global.Logger
	global.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	t.Cleanup(func() { global.Logger = previousLogger })
	previousDelay := replayServerCmdsDelay
	replayServerCmdsDelay = 0
	t.Cleanup(func() { replayServerCmdsDelay = previousDelay })

	calls := 0
	stubSendServerCommand(t, func(int, string, string, string) (string, error) {
		calls++
		return "ok", nil
	})

	done := ReplayServerCmds()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ReplayServerCmds did not finish after the state read failure")
	}
	if calls != 0 {
		t.Fatalf("sendServerCommand calls = %d, want 0", calls)
	}
	got := logs.String()
	if !strings.Contains(got, "ReplayServerCmds: failed to load server commands") || !strings.Contains(got, "database is closed") {
		t.Fatalf("ReplayServerCmds did not log the state read failure: %q", got)
	}
}

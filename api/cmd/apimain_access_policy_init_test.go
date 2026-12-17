package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"log/slog"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// fakeMustLoginSource is the HBBS MUST_LOGIN seam of the startup initializer.
type fakeMustLoginSource struct {
	value bool
	err   error
	calls int
}

func (f *fakeMustLoginSource) MustLogin() (bool, error) {
	f.calls++
	return f.value, f.err
}

// replayAwareMustLogin models HBBS while the startup replay runs: until the
// replay completion signal is closed it still answers the pre-replay switch
// value, afterwards the persisted one. readBeforeReplay records a read that
// raced the replay.
type replayAwareMustLogin struct {
	replayDone       <-chan struct{}
	before, after    bool
	readBeforeReplay bool
}

func (r *replayAwareMustLogin) MustLogin() (bool, error) {
	select {
	case <-r.replayDone:
		return r.after, nil
	default:
		r.readBeforeReplay = true
		return r.before, nil
	}
}

func useMustLoginSource(t *testing.T, reader service.MustLoginReader) {
	t.Helper()
	previous := accessPolicyMustLoginSource
	accessPolicyMustLoginSource = func() service.MustLoginReader { return reader }
	t.Cleanup(func() { accessPolicyMustLoginSource = previous })
}

// newAccessPolicyInitDB installs an isolated SQLite database with the ACL
// policy table and captures the startup logger.
func newAccessPolicyInitDB(t *testing.T) (*gorm.DB, *bytes.Buffer) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.AccessPolicy{}); err != nil {
		t.Fatalf("migrate access policy: %v", err)
	}
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	previousDB, previousLogger := global.DB, global.Logger
	global.DB, global.Logger = db, logger
	t.Cleanup(func() { global.DB, global.Logger = previousDB, previousLogger })
	return db, &output
}

func loadInitPolicy(t *testing.T, db *gorm.DB) model.AccessPolicy {
	t.Helper()
	var policy model.AccessPolicy
	if err := db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; err != nil {
		t.Fatalf("load access policy: %v", err)
	}
	return policy
}

// TestInitializeAccessPolicyFromMustLogin pins the startup mirror: Y stores
// logged_in, N stores any, an unreachable HBBS leaves the policy
// uninitialized and logs the fixed message, the next call retries, and a
// stored valid mode is never overwritten.
func TestInitializeAccessPolicyFromMustLogin(t *testing.T) {
	t.Run("Y stores logged_in", func(t *testing.T) {
		db, _ := newAccessPolicyInitDB(t)
		useMustLoginSource(t, &fakeMustLoginSource{value: true})
		initializeAccessPolicy()
		if got := loadInitPolicy(t, db).Unassigned; got != model.AccessUnassignedLoggedIn {
			t.Fatalf("stored mode = %q, want logged_in", got)
		}
	})

	t.Run("N stores any", func(t *testing.T) {
		db, _ := newAccessPolicyInitDB(t)
		useMustLoginSource(t, &fakeMustLoginSource{value: false})
		initializeAccessPolicy()
		if got := loadInitPolicy(t, db).Unassigned; got != model.AccessUnassignedAny {
			t.Fatalf("stored mode = %q, want any", got)
		}
	})

	t.Run("unreachable leaves it uninitialized and retries", func(t *testing.T) {
		db, output := newAccessPolicyInitDB(t)
		reader := &fakeMustLoginSource{err: errors.New("hbbs unreachable")}
		useMustLoginSource(t, reader)
		initializeAccessPolicy()
		var count int64
		if err := db.Model(&model.AccessPolicy{}).Count(&count).Error; err != nil {
			t.Fatalf("count policies: %v", err)
		}
		if count != 0 {
			t.Fatalf("policies = %d, want none while HBBS is unreachable", count)
		}
		if !strings.Contains(output.String(), service.AccessPolicyInitUnavailableMessage) {
			t.Fatalf("log %q does not carry the fixed unavailable message", output.String())
		}

		// The next sync tick retries and now mirrors the actual Y value.
		reader.err = nil
		reader.value = true
		initializeAccessPolicy()
		if got := loadInitPolicy(t, db).Unassigned; got != model.AccessUnassignedLoggedIn {
			t.Fatalf("stored mode after retry = %q, want logged_in", got)
		}
	})

	t.Run("idempotent re-run never overwrites", func(t *testing.T) {
		db, _ := newAccessPolicyInitDB(t)
		reader := &fakeMustLoginSource{value: true}
		useMustLoginSource(t, reader)
		initializeAccessPolicy()
		reader.value = false
		initializeAccessPolicy()
		if got := loadInitPolicy(t, db).Unassigned; got != model.AccessUnassignedLoggedIn {
			t.Fatalf("stored mode = %q, want the first logged_in value", got)
		}
		if reader.calls != 1 {
			t.Fatalf("MUST_LOGIN read %d times, want only the initializing call", reader.calls)
		}
		var count int64
		if err := db.Model(&model.AccessPolicy{}).Count(&count).Error; err != nil {
			t.Fatalf("count policies: %v", err)
		}
		if count != 1 {
			t.Fatalf("policies = %d, want one singleton row", count)
		}
	})
}

// TestAwaitServerCmdReplay pins the bounded wait: a finished (or absent)
// replay returns immediately, an unfinished one returns after the timeout.
func TestAwaitServerCmdReplay(t *testing.T) {
	if !awaitServerCmdReplay(nil, time.Second) {
		t.Fatal("nil replay signal reported as unfinished")
	}
	closed := make(chan struct{})
	close(closed)
	if !awaitServerCmdReplay(closed, time.Second) {
		t.Fatal("finished replay reported as unfinished")
	}
	start := time.Now()
	if awaitServerCmdReplay(make(chan struct{}), 20*time.Millisecond) {
		t.Fatal("unfinished replay reported as finished")
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Fatalf("wait returned after %v, want at least the timeout", elapsed)
	}
}

// TestInitializeAccessPolicyWaitsForServerCmdReplay pins the startup ordering:
// the replay re-applies a persisted MUST_LOGIN, so the first policy read must
// happen after the replay finished. The fake daemon answers the pre-replay
// value until the signal, so a read that raced it would permanently store the
// opposite mode.
func TestInitializeAccessPolicyWaitsForServerCmdReplay(t *testing.T) {
	cases := []struct {
		name      string
		persisted bool
		startup   bool
		want      string
	}{
		{"persisted Y over startup N stores logged_in", true, false, model.AccessUnassignedLoggedIn},
		{"persisted N over startup Y stores any", false, true, model.AccessUnassignedAny},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := newAccessPolicyInitDB(t)
			replayDone := make(chan struct{})
			reader := &replayAwareMustLogin{replayDone: replayDone, before: tc.startup, after: tc.persisted}
			useMustLoginSource(t, reader)
			// The replay goroutine applies the persisted command shortly after
			// startup. The delay makes a read that ignores the signal observe
			// the pre-replay value deterministically.
			go func() {
				time.Sleep(100 * time.Millisecond)
				close(replayDone)
			}()
			initializeAccessPolicyAfterReplay(replayDone)
			if reader.readBeforeReplay {
				t.Fatal("HBBS MUST_LOGIN was read before the server command replay finished")
			}
			if got := loadInitPolicy(t, db).Unassigned; got != tc.want {
				t.Fatalf("stored mode = %q, want %q", got, tc.want)
			}
		})
	}
}

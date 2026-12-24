package service

// Benchmark for the ongoing HBBS peer projection sync at 10k devices.
//
// The setup builds one temporary SQLite database and inserts 10,000 peer rows
// whose derived GUID matches one of 10,000 HBBS registrations. Identity and
// status already agree between rows and registrations; every registration
// reports an advanced last_seen and an online flag, which is the steady-state
// presence churn the sync must write. Before each measured iteration the
// presence columns are reset to their pre-sync state, so every iteration
// writes the same 10,000 changed presence rows instead of measuring the no-op
// path from the second iteration on. A GORM logger counts the SQL statements
// the sync issues, reported as queries/op next to ns/op.
//
// The file is self-contained so it compiles unchanged on both compared states.

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

const bench10kPeerCount = 10_000

// bench10kCountingLogger counts every statement GORM traces.
type bench10kCountingLogger struct {
	logger.Interface
	count *atomic.Int64
}

func (l bench10kCountingLogger) Trace(_ context.Context, _ time.Time, _ func() (string, int64), _ error) {
	l.count.Add(1)
}

// bench10kSource is a complete registration snapshot with point reads: the
// RegistrationSource + RegistrationLookup contract the sync requires.
type bench10kSource struct {
	registrations []PeerRegistration
	byGuid        map[string]PeerRegistration
}

func (s bench10kSource) ListRegistrations() ([]PeerRegistration, error) {
	return s.registrations, nil
}

func (s bench10kSource) GetRegistration(guid string) (*PeerRegistration, error) {
	if registration, ok := s.byGuid[guid]; ok {
		return &registration, nil
	}
	return nil, ErrPeerNotFound
}

func bench10kUuidHex(index int) string {
	raw := make([]byte, 16)
	for i := range raw {
		raw[i] = byte(index>>(8*(i%4)) + i*7)
	}
	return hex.EncodeToString(raw)
}

func setupBench10k(b *testing.B) (*gorm.DB, RegistrationSource, *atomic.Int64) {
	b.Helper()
	var count atomic.Int64
	counting := bench10kCountingLogger{
		Interface: logger.Default.LogMode(logger.Silent),
		count:     &count,
	}
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(b.TempDir(), "projection.db")+"?_txlock=immediate&_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL"),
		&gorm.Config{Logger: counting},
	)
	if err != nil {
		b.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		b.Fatalf("get sqlite handle: %v", err)
	}
	b.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Peer{}, &model.PresenceSnapshot{}); err != nil {
		b.Fatalf("migrate peer tables: %v", err)
	}

	// A status confirmed far in the future keeps the status path out of the
	// measurement: only presence churn is exercised.
	confirmedAt := int64(1) << 62
	rows := make([]model.Peer, 0, bench10kPeerCount)
	source := bench10kSource{
		registrations: make([]PeerRegistration, 0, bench10kPeerCount),
		byGuid:        make(map[string]PeerRegistration, bench10kPeerCount),
	}
	for index := 0; index < bench10kPeerCount; index++ {
		guid := fmt.Sprintf("%032x", index)
		uuidHex := bench10kUuidHex(index)
		uuidStored := base64.StdEncoding.EncodeToString(mustHex10k(b, uuidHex))
		status := 0
		id := fmt.Sprintf("peer-%05d", index)
		rows = append(rows, model.Peer{
			Id:              id,
			Uuid:            uuidStored,
			Guid:            &guid,
			MatchState:      model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateNone,
			HbbsOnline:      false,
			LastHbbsSeen:    0,
			HbbsStatus:      &status,
			HbbsStatusAt:    confirmedAt,
		})
		registration := PeerRegistration{
			Guid:   guid,
			Id:     id,
			Uuid:   uuidHex,
			Status: 0,
			Online: true,
			// Advanced last_seen: every row has presence to write.
			LastSeen: int64(1000 + index),
		}
		source.registrations = append(source.registrations, registration)
		source.byGuid[guid] = registration
	}
	if err := db.CreateInBatches(rows, 500).Error; err != nil {
		b.Fatalf("insert %d peer rows: %v", len(rows), err)
	}
	return db, source, &count
}

func mustHex10k(b *testing.B, value string) []byte {
	b.Helper()
	raw, err := hex.DecodeString(value)
	if err != nil {
		b.Fatalf("decode hex: %v", err)
	}
	return raw
}

func BenchmarkPeerProjection10k(b *testing.B) {
	db, source, count := setupBench10k(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Undo the presence write of the previous iteration outside the
		// timer: every iteration then measures the churn path, not the
		// no-op path a second run over the same snapshot takes.
		b.StopTimer()
		if err := db.Model(&model.Peer{}).
			Where("hbbs_online = ?", true).
			UpdateColumn("hbbs_online", false).Error; err != nil {
			b.Fatalf("reset presence: %v", err)
		}
		b.StartTimer()
		count.Store(0)
		report, err := SyncPeerProjection(db, source)
		if err != nil {
			b.Fatalf("sync: %v", err)
		}
		queries := count.Load()
		b.ReportMetric(float64(queries), "queries/op")
		if report.Registrations != bench10kPeerCount {
			b.Fatalf("registrations = %d, want %d", report.Registrations, bench10kPeerCount)
		}
		if report.Presence != bench10kPeerCount {
			b.Fatalf("presence = %d, want %d changed rows every iteration", report.Presence, bench10kPeerCount)
		}
	}
}

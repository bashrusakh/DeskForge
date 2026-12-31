package main

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"log/slog"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type fakePeerRegistrationSource struct {
	registrations []service.PeerRegistration
	err           error
	// failures makes the first calls fail, simulating an HBBS that becomes
	// reachable while startup is waiting for it.
	failures []error
	calls    int
}

func (f *fakePeerRegistrationSource) ListRegistrations() ([]service.PeerRegistration, error) {
	f.calls++
	if len(f.failures) > 0 {
		err := f.failures[0]
		f.failures = f.failures[1:]
		return nil, err
	}
	return f.registrations, f.err
}

// GetRegistration answers the sync's point read from the same list.
func (f *fakePeerRegistrationSource) GetRegistration(guid string) (*service.PeerRegistration, error) {
	for _, registration := range f.registrations {
		if registration.Guid == guid {
			found := registration
			return &found, nil
		}
	}
	return nil, service.ErrPeerNotFound
}

func usePeerProjectionSource(t *testing.T, source service.RegistrationSource) {
	t.Helper()
	previous := peerProjectionSource
	peerProjectionSource = func() service.RegistrationSource { return source }
	t.Cleanup(func() { peerProjectionSource = previous })
}

func latestVersion(t *testing.T, db *gorm.DB) uint {
	t.Helper()
	var latest model.Version
	if err := db.Last(&latest).Error; err != nil {
		t.Fatalf("read latest database version: %v", err)
	}
	return latest.Version
}

func TestDatabaseVersionIncludesPeerProjection(t *testing.T) {
	// DatabaseVersion moves with every schema addition (314 adds organization
	// data-plane columns, indexes, mutation guards and identity keys, 313 adds
	// organizations and organization attribution, 312 adds uniqueness
	// constraints and server-command identity keys, 311 added indexes only on
	// top of 310 software releases, 309 account role migration and 308
	// address-book peer identity); the peer projection keeps its own gate at
	// 295 and must never be rerun by a later bump.
	if DatabaseVersion != 314 || peerProjectionMigrationVersion != 295 {
		t.Fatalf(
			"DatabaseVersion = %d, peer projection version = %d; want 314 with the projection gated at 295",
			DatabaseVersion, peerProjectionMigrationVersion,
		)
	}
}

// dataMigrationRecorded reports whether the named durable marker exists.
func dataMigrationRecorded(t *testing.T, db *gorm.DB, name string) bool {
	t.Helper()
	var count int64
	if err := db.Model(&model.DataMigration{}).Where("name = ?", name).Count(&count).Error; err != nil {
		t.Fatalf("count migration marker %q: %v", name, err)
	}
	return count > 0
}

// runPeerProjectionGate runs the real serving startup gate with a short bound.
func runPeerProjectionGate(t *testing.T, db *gorm.DB, timeout time.Duration) error {
	t.Helper()
	return runPeerProjectionStartupMigration(db, timeout, time.Millisecond)
}

// Crossing 295 records pending state without contacting HBBS: config-init runs
// before HBBS exists, so the schema migration must never need it.
func TestDatabaseAutoUpdateDefersPeerProjectionWithoutHBBS(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	var db *gorm.DB
	var peer model.Peer
	err := runStartupGate(t, func(seeded *gorm.DB) {
		db = seeded
		if err := seeded.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
			t.Fatalf("create install tables: %v", err)
		}
		if err := seeded.Create(&model.Version{Version: 294}).Error; err != nil {
			t.Fatalf("seed version: %v", err)
		}
		peer = model.Peer{Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), UserId: 4}
		if err := seeded.Create(&peer).Error; err != nil {
			t.Fatalf("seed peer: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v, want a projection-free upgrade", err)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times during schema migration", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
	if !dataMigrationRecorded(t, db, service.PeerProjectionPendingMarker) ||
		dataMigrationRecorded(t, db, service.PeerProjectionCompletedMarker) {
		t.Fatal("crossing 295 did not record exactly the pending peer projection state")
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid != nil || saved.MatchState != model.PeerMatchStateUnreconciled {
		t.Fatalf("peer changed during schema migration: %+v", saved)
	}
}

// runMigrateOn runs Migrate against a supplied database and target version,
// restoring the process globals afterwards.
func runMigrateOn(t *testing.T, db *gorm.DB, version uint) error {
	t.Helper()
	prevDB, prevLogger := global.DB, global.Logger
	logger := slog.New(slog.DiscardHandler)
	global.DB = db
	global.Logger = logger
	t.Cleanup(func() { global.DB, global.Logger = prevDB, prevLogger })
	return Migrate(version)
}

// runDatabaseAutoUpdateOn runs the real startup gate against a supplied
// database, restoring the process globals afterwards.
func runDatabaseAutoUpdateOn(t *testing.T, db *gorm.DB) error {
	t.Helper()
	prevDB, prevLogger, prevGormType := global.DB, global.Logger, global.Config.Gorm.Type
	logger := slog.New(slog.DiscardHandler)
	global.DB = db
	global.Logger = logger
	global.Config.Gorm.Type = config.TypeSqlite
	t.Cleanup(func() {
		global.DB = prevDB
		global.Logger = prevLogger
		global.Config.Gorm.Type = prevGormType
	})
	return DatabaseAutoUpdate()
}

// A sync that is still running must not overlap the next tick.
func TestSyncPeerProjectionOnceSkipsOverlappingRun(t *testing.T) {
	source := &fakePeerRegistrationSource{}
	usePeerProjectionSource(t, source)
	peerProjectionSyncLock.Lock()
	defer peerProjectionSyncLock.Unlock()
	syncPeerProjectionOnce()
	if source.calls != 0 {
		t.Fatalf("registration source called %d times while a sync was running", source.calls)
	}
}

// An unreachable HBBS is logged and retried later; it never stops the process.
func TestSyncPeerProjectionOnceSurvivesSourceFailure(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "sync.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	prevDB, prevLogger := global.DB, global.Logger
	logger := slog.New(slog.DiscardHandler)
	global.DB = db
	global.Logger = logger
	t.Cleanup(func() { global.DB, global.Logger = prevDB, prevLogger })

	usePeerProjectionSource(t, &fakePeerRegistrationSource{err: errors.New("hbbs unreachable")})
	syncPeerProjectionOnce()
}

// An install already at 295 must not rerun the one-shot projection on a later
// schema bump: no HBBS call, no GUID/assignment rewrite, and only version 296
// is recorded.
func TestPeerProjectionDoesNotRerunAfter295(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "version.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.Version{Version: 295}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	guid := strings.Repeat("a", 32)
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), UserId: 3,
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}

	if err := runMigrateOn(t, db, 296); err != nil {
		t.Fatalf("Migrate(296) error = %v", err)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times when upgrading 295 -> 296", source.calls)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched ||
		saved.AssignmentState != model.PeerAssignmentStateUnverified || saved.UserId != 3 {
		t.Fatalf("peer projection rewritten on 295 -> 296: %+v", saved)
	}
	var versions []model.Version
	if err := db.Order("id").Find(&versions).Error; err != nil {
		t.Fatalf("read versions: %v", err)
	}
	if len(versions) != 2 || versions[0].Version != 295 || versions[1].Version != 296 {
		t.Fatalf("versions = %#v, want 295 then 296 only", versions)
	}
}

// Migration 296 is a column addition only: an install recorded at 295 gains
// peers.last_sysinfo_at with the zero default, keeps its rows, and does not
// rerun the 295 projection.
func TestMigration289AddsLastSysinfoAtOnUpgradeFrom288(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-296.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), Hostname: "kept",
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Create(&model.Version{Version: 295}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 295 install predates the column.
	if err := db.Migrator().DropColumn(&model.Peer{}, "last_sysinfo_at"); err != nil {
		t.Fatalf("simulate the 295 schema: %v", err)
	}
	if db.Migrator().HasColumn(&model.Peer{}, "last_sysinfo_at") {
		t.Fatal("last_sysinfo_at still present after drop; the test would not prove the migration")
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	if !db.Migrator().HasColumn(&model.Peer{}, "last_sysinfo_at") {
		t.Fatal("migration 296 did not add peers.last_sysinfo_at")
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" || saved.LastSysinfoAt != 0 {
		t.Fatalf("peer after migration = %+v, want the existing row with last_sysinfo_at 0", saved)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times on 295 -> 296", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// Migration 303 is a column addition only: an install recorded at 302 gains
// peers.note with the empty default, keeps its rows, and does not rerun the 295
// projection.
func TestMigration296AddsPeerNoteOnUpgradeFrom295(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-303.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}),
		Hostname: "kept", Alias: "office",
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Create(&model.Version{Version: 302}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 302 install predates the column.
	if err := db.Migrator().DropColumn(&model.Peer{}, "note"); err != nil {
		t.Fatalf("simulate the 302 schema: %v", err)
	}
	if db.Migrator().HasColumn(&model.Peer{}, "note") {
		t.Fatal("note still present after drop; the test would not prove the migration")
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	if !db.Migrator().HasColumn(&model.Peer{}, "note") {
		t.Fatal("migration 303 did not add peers.note")
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" || saved.Alias != "office" || saved.Note != "" {
		t.Fatalf("peer after migration = %+v, want the existing row with an empty note", saved)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times on 302 -> 303", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// Migration 299 is an addition only: an install recorded at 298 gains the
// derived HBBS presence fields with the zero default and the presence snapshot
// singleton table, keeps its rows, and does not rerun the 295 projection.
func TestMigration292AddsPresenceOnUpgradeFrom291(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-299.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}),
		Hostname: "kept", LastOnlineTime: 77,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Create(&model.Version{Version: 298}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 298 install predates the presence fields and the singleton.
	for _, column := range []string{"hbbs_online", "last_hbbs_seen"} {
		if err := db.Migrator().DropColumn(&model.Peer{}, column); err != nil {
			t.Fatalf("simulate the 298 schema (%s): %v", column, err)
		}
		if db.Migrator().HasColumn(&model.Peer{}, column) {
			t.Fatalf("%s still present after drop; the test would not prove the migration", column)
		}
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	for _, column := range []string{"hbbs_online", "last_hbbs_seen"} {
		if !db.Migrator().HasColumn(&model.Peer{}, column) {
			t.Fatalf("migration 299 did not add peers.%s", column)
		}
	}
	if !db.Migrator().HasTable(&model.PresenceSnapshot{}) {
		t.Fatal("migration 299 did not create the presence snapshot table")
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" || saved.LastOnlineTime != 77 ||
		saved.HbbsOnline || saved.LastHbbsSeen != 0 {
		t.Fatalf("peer after migration = %+v, want the existing row with unknown presence", saved)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times on 298 -> 299", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// Migration 300 is an addition only: an install recorded at 299 gains the HBBS
// status projection with NULL/zero defaults, keeps its rows, and does not rerun
// the 295 projection.
func TestMigration293AddsHbbsStatusOnUpgradeFrom292(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-300.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}),
		Hostname: "kept", HbbsOnline: true, LastHbbsSeen: 77,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Create(&model.Version{Version: 299}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 299 install predates the status projection.
	for _, column := range []string{"hbbs_status", "hbbs_status_at"} {
		if err := db.Migrator().DropColumn(&model.Peer{}, column); err != nil {
			t.Fatalf("simulate the 299 schema (%s): %v", column, err)
		}
		if db.Migrator().HasColumn(&model.Peer{}, column) {
			t.Fatalf("%s still present after drop; the test would not prove the migration", column)
		}
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	for _, column := range []string{"hbbs_status", "hbbs_status_at"} {
		if !db.Migrator().HasColumn(&model.Peer{}, column) {
			t.Fatalf("migration 300 did not add peers.%s", column)
		}
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" || !saved.HbbsOnline || saved.LastHbbsSeen != 77 ||
		saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("peer after migration = %+v, want the existing row with unknown status", saved)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times on 299 -> 300", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// seedPeerInstall294 creates the pre-upgrade shape: recorded schema 294 with
// one peer row. peers.note (schema 303) is dropped so the real AutoMigrate path
// has to re-create it during the upgrade.
func seedPeerInstall294(t *testing.T, db *gorm.DB, peer *model.Peer) {
	t.Helper()
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.Version{Version: 294}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Migrator().DropColumn(&model.Peer{}, "note"); err != nil {
		t.Fatalf("simulate the 294 schema: %v", err)
	}
	if db.Migrator().HasColumn(&model.Peer{}, "note") {
		t.Fatal("note still present after drop; the test would not prove the schema upgrade")
	}
}

// The upgrade that matters: a 294 install with peer rows goes through the real
// schema migration and then the serving startup gate. The schema migration
// must not need HBBS; the gate waits for it (bounded), projects once and
// records completion, and never reruns an install that already crossed 295.
func TestPeerProjectionUpgradeFrom294(t *testing.T) {
	rawUuid := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6}
	storedUuid := base64.StdEncoding.EncodeToString(rawUuid)
	guid := strings.Repeat("a", 32)
	registration := service.PeerRegistration{Guid: guid, Id: "100", Uuid: hex.EncodeToString(rawUuid)}

	t.Run("hbbs reachable applies the projection once", func(t *testing.T) {
		source := &fakePeerRegistrationSource{registrations: []service.PeerRegistration{registration}}
		usePeerProjectionSource(t, source)

		var db *gorm.DB
		peer := model.Peer{Id: "100", Uuid: storedUuid, UserId: 4}
		mustNoError(t, runStartupGate(t, func(seeded *gorm.DB) {
			db = seeded
			seedPeerInstall294(t, seeded, &peer)
		}))
		mustNoError(t, runPeerProjectionGate(t, db, time.Second))

		var saved model.Peer
		mustNoError(t, db.Where("row_id = ?", peer.RowId).First(&saved).Error)
		if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched ||
			saved.AssignmentState != model.PeerAssignmentStateUnverified || saved.UserId != 4 {
			t.Fatalf("peer projection = %+v, want guid %q matched with the legacy owner preserved", saved, guid)
		}
		if source.calls != 1 {
			t.Fatalf("registration source called %d times, want exactly once", source.calls)
		}
		if !dataMigrationRecorded(t, db, service.PeerProjectionCompletedMarker) ||
			dataMigrationRecorded(t, db, service.PeerProjectionPendingMarker) {
			t.Fatal("the applied projection did not record exactly the completed state")
		}
	})

	t.Run("hbbs unreachable fails closed and a later retry succeeds", func(t *testing.T) {
		source := &fakePeerRegistrationSource{err: errors.New("hbbs unreachable")}
		usePeerProjectionSource(t, source)

		var db *gorm.DB
		staleGuid := strings.Repeat("d", 32)
		peer := model.Peer{
			Id: "100", Uuid: storedUuid, UserId: 4,
			Guid: &staleGuid, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateUnverified,
		}
		mustNoError(t, runStartupGate(t, func(seeded *gorm.DB) {
			db = seeded
			seedPeerInstall294(t, seeded, &peer)
		}))

		err := runPeerProjectionGate(t, db, 10*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "peer GUID projection did not complete") {
			t.Fatalf("startup gate error = %v, want a bounded projection failure", err)
		}
		if dataMigrationRecorded(t, db, service.PeerProjectionCompletedMarker) {
			t.Fatal("failed projection recorded completion")
		}
		if !dataMigrationRecorded(t, db, service.PeerProjectionPendingMarker) {
			t.Fatal("failed projection lost the pending state needed for retry")
		}
		var interrupted model.Peer
		mustNoError(t, db.Where("row_id = ?", peer.RowId).First(&interrupted).Error)
		if interrupted.Guid == nil || *interrupted.Guid != staleGuid ||
			interrupted.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("failed projection changed the peer: %+v", interrupted)
		}
		if got := latestVersion(t, db); got != DatabaseVersion {
			t.Fatalf("latest database version after failed gate = %d, want %d", got, DatabaseVersion)
		}

		source.err = nil
		source.registrations = []service.PeerRegistration{registration}
		mustNoError(t, runPeerProjectionGate(t, db, time.Second))
		var saved model.Peer
		mustNoError(t, db.Where("row_id = ?", peer.RowId).First(&saved).Error)
		if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("peer projection after retry = %+v, want guid %q matched", saved, guid)
		}
		if !dataMigrationRecorded(t, db, service.PeerProjectionCompletedMarker) ||
			dataMigrationRecorded(t, db, service.PeerProjectionPendingMarker) {
			t.Fatal("the retried projection did not record exactly the completed state")
		}
	})

	t.Run("waits while hbbs is not yet reachable", func(t *testing.T) {
		source := &fakePeerRegistrationSource{
			registrations: []service.PeerRegistration{registration},
			failures:      []error{errors.New("connect: connection refused"), errors.New("connect: connection refused")},
		}
		usePeerProjectionSource(t, source)

		var db *gorm.DB
		mustNoError(t, runStartupGate(t, func(seeded *gorm.DB) {
			db = seeded
			seedPeerInstall294(t, seeded, &model.Peer{Id: "100", Uuid: storedUuid, UserId: 4})
		}))
		mustNoError(t, runPeerProjectionGate(t, db, time.Second))
		if source.calls != 3 {
			t.Fatalf("registration source called %d times, want 3 (two waits then success)", source.calls)
		}
	})

	t.Run("install already at or above 295 is not rerun", func(t *testing.T) {
		// 295 exercises the migration-time decision. DatabaseVersion exercises
		// the trap: DatabaseAutoUpdate does not run when the recorded version is
		// already current, so the gate alone must recognize the missing marker
		// as an install that crossed 295 before the markers existed.
		for _, seedVersion := range []uint{295, DatabaseVersion} {
			t.Run(fmt.Sprint("schema-", seedVersion), func(t *testing.T) {
				source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
				usePeerProjectionSource(t, source)

				existingGuid := strings.Repeat("c", 32)
				var db *gorm.DB
				peer := model.Peer{
					Id: "100", Uuid: storedUuid, UserId: 4,
					Guid: &existingGuid, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateUnverified,
				}
				mustNoError(t, runStartupGate(t, func(seeded *gorm.DB) {
					db = seeded
					mustNoError(t, seeded.AutoMigrate(&model.Version{}, &model.Peer{}, &model.DataMigration{}))
					mustNoError(t, seeded.Create(&model.Version{Version: seedVersion}).Error)
					mustNoError(t, seeded.Create(&peer).Error)
				}))
				mustNoError(t, runPeerProjectionGate(t, db, time.Second))

				if source.calls != 0 {
					t.Fatalf("registration source called %d times for an install already at %d", source.calls, seedVersion)
				}
				var saved model.Peer
				mustNoError(t, db.Where("row_id = ?", peer.RowId).First(&saved).Error)
				if saved.Guid == nil || *saved.Guid != existingGuid ||
					saved.AssignmentState != model.PeerAssignmentStateUnverified {
					t.Fatalf("peer projection rewritten on an install already at %d: %+v", seedVersion, saved)
				}
				if !dataMigrationRecorded(t, db, service.PeerProjectionCompletedMarker) {
					t.Fatalf("an install already at %d did not record completion", seedVersion)
				}
			})
		}
	})

	t.Run("fresh empty install completes trivially", func(t *testing.T) {
		source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
		usePeerProjectionSource(t, source)

		// The true fresh-install path needs the full process initialization
		// (the first migration creates the default groups and admin), so use
		// the isolated startup helper rather than a bare in-memory seed.
		global.ConfigPath = prepareIsolatedStartup(t, nil)
		mustNoError(t, InitGlobal(false))
		mustNoError(t, runPeerProjectionStartupMigration(global.DB, time.Second, time.Millisecond))

		if source.calls != 0 {
			t.Fatalf("registration source called %d times for an empty peer table", source.calls)
		}
		if !dataMigrationRecorded(t, global.DB, service.PeerProjectionCompletedMarker) {
			t.Fatal("a fresh install did not record completion")
		}
	})
}

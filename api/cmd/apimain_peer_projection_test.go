package main

import (
	apilogger "rustdesk-server/api/lib/logger"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type fakePeerRegistrationSource struct {
	registrations []service.PeerRegistration
	err           error
	calls         int
}

func (f *fakePeerRegistrationSource) ListRegistrations() ([]service.PeerRegistration, error) {
	f.calls++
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

// seedPeerProjectionMarker simulates an install whose one-shot peer GUID
// projection already completed.
func seedPeerProjectionMarker(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.DataMigration{}); err != nil {
		t.Fatalf("create data migration table: %v", err)
	}
	if err := db.Create(&model.DataMigration{Name: peerProjectionDataMigrationName}).Error; err != nil {
		t.Fatalf("seed peer projection marker: %v", err)
	}
}

func peerProjectionMarked(t *testing.T, db *gorm.DB) bool {
	t.Helper()
	completed, err := dataMigrationCompleted(db, peerProjectionDataMigrationName)
	if err != nil {
		t.Fatalf("read peer projection marker: %v", err)
	}
	return completed
}

func TestDatabaseVersionIncludesPeerProjection(t *testing.T) {
	if DatabaseVersion != 296 || peerProjectionMigrationVersion != 288 {
		t.Fatalf(
			"DatabaseVersion = %d, peer projection version = %d; want 296 with the projection gated at 288",
			DatabaseVersion, peerProjectionMigrationVersion,
		)
	}
}

// A fresh install has an empty peer table: the projection must not contact
// HBBS at all and the version is recorded normally.
func TestDatabaseAutoUpdatePeerProjectionSkipsEmptyPeerTable(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	var db *gorm.DB
	err := runStartupGate(t, func(seeded *gorm.DB) {
		db = seeded
		if err := seeded.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
			t.Fatalf("create install tables: %v", err)
		}
		if err := seeded.Create(&model.Version{Version: 287}).Error; err != nil {
			t.Fatalf("seed version: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v, want skipped projection", err)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times for an empty peer table", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
	if !peerProjectionMarked(t, db) {
		t.Fatal("peer projection completion marker not recorded for an empty peer table")
	}
}

// An unreachable or malformed HBBS answer must leave the recorded version
// below 288 so the migration is retried, and the peer row must stay
// unreconciled.
func TestDatabaseAutoUpdatePeerProjectionFailureDoesNotRecordVersion(t *testing.T) {
	usePeerProjectionSource(t, &fakePeerRegistrationSource{err: errors.New("hbbs unreachable")})

	var db *gorm.DB
	var peer model.Peer
	err := runStartupGate(t, func(seeded *gorm.DB) {
		db = seeded
		if err := seeded.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
			t.Fatalf("create install tables: %v", err)
		}
		if err := seeded.Create(&model.Version{Version: 287}).Error; err != nil {
			t.Fatalf("seed version: %v", err)
		}
		peer = model.Peer{Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4})}
		if err := seeded.Create(&peer).Error; err != nil {
			t.Fatalf("seed peer: %v", err)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "peer GUID projection") || !strings.Contains(err.Error(), "not recorded") {
		t.Fatalf("DatabaseAutoUpdate() error = %v, want a peer projection diagnostic", err)
	}
	if got := latestVersion(t, db); got != 287 {
		t.Fatalf("latest database version = %d, want 287 (retryable)", got)
	}
	if peerProjectionMarked(t, db) {
		t.Fatal("peer projection completion marker recorded after a failed projection")
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.MatchState != model.PeerMatchStateUnreconciled || saved.Guid != nil {
		t.Fatalf("peer changed after failed projection: %+v", saved)
	}
}

// A reachable, unambiguous HBBS answer records the projection together with
// version 288.
func TestDatabaseAutoUpdatePeerProjectionSuccess(t *testing.T) {
	rawUuid := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6}
	guid := strings.Repeat("a", 32)
	usePeerProjectionSource(t, &fakePeerRegistrationSource{registrations: []service.PeerRegistration{
		{Guid: guid, Id: "100", Uuid: hex.EncodeToString(rawUuid)},
	}})

	var db *gorm.DB
	var peer model.Peer
	err := runStartupGate(t, func(seeded *gorm.DB) {
		db = seeded
		if err := seeded.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
			t.Fatalf("create install tables: %v", err)
		}
		if err := seeded.Create(&model.Version{Version: 287}).Error; err != nil {
			t.Fatalf("seed version: %v", err)
		}
		peer = model.Peer{Id: "100", Uuid: base64.StdEncoding.EncodeToString(rawUuid)}
		if err := seeded.Create(&peer).Error; err != nil {
			t.Fatalf("seed peer: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v", err)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("peer projection = %+v, want guid %q matched", saved, guid)
	}
	if !peerProjectionMarked(t, db) {
		t.Fatal("peer projection completion marker not recorded after a successful projection")
	}
}

// runMigrateOn runs Migrate against a supplied database and target version,
// restoring the process globals afterwards.
func runMigrateOn(t *testing.T, db *gorm.DB, version uint) error {
	t.Helper()
	prevDB, prevLogger := global.DB, global.Logger
	logger := apilogger.Discard()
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
	logger := apilogger.Discard()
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
	logger := apilogger.Discard()
	global.DB = db
	global.Logger = logger
	t.Cleanup(func() { global.DB, global.Logger = prevDB, prevLogger })

	usePeerProjectionSource(t, &fakePeerRegistrationSource{err: errors.New("hbbs unreachable")})
	syncPeerProjectionOnce()
}

// An install whose one-shot projection already completed must not rerun it on
// a later schema bump: the data_migrations marker, not the recorded schema
// version, is the completion evidence. No HBBS call, no GUID/assignment
// rewrite, and only the new version row is recorded.
func TestPeerProjectionDoesNotRerunAfterCompletionMarker(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "version.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.Version{Version: 294}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	seedPeerProjectionMarker(t, db)
	guid := strings.Repeat("a", 32)
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), UserId: 3,
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times when the completion marker exists", source.calls)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched ||
		saved.AssignmentState != model.PeerAssignmentStateUnverified || saved.UserId != 3 {
		t.Fatalf("peer projection rewritten after completion: %+v", saved)
	}
	var versions []model.Version
	if err := db.Order("id").Find(&versions).Error; err != nil {
		t.Fatalf("read versions: %v", err)
	}
	if len(versions) != 2 || versions[0].Version != 294 || versions[1].Version != DatabaseVersion {
		t.Fatalf("versions = %#v, want 294 then %d only", versions, DatabaseVersion)
	}
}

// A recorded schema version at or past 288 is not evidence that the one-shot
// projection ran: an install imported or restored at 294 may still carry
// legacy owned peer rows with a NULL GUID, and the marker is the only proof.
// The projection must run once and record the marker.
func TestPeerProjectionRunsOnVersion294WithoutMarker(t *testing.T) {
	rawUuid := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6}
	guid := strings.Repeat("e", 32)
	usePeerProjectionSource(t, &fakePeerRegistrationSource{registrations: []service.PeerRegistration{
		{Guid: guid, Id: "100", Uuid: hex.EncodeToString(rawUuid)},
	}})

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "version-294.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.Version{Version: 294}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString(rawUuid), UserId: 7,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed legacy peer: %v", err)
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("peer projection = %+v, want guid %q matched on a 294 install", saved, guid)
	}
	if saved.AssignmentState != model.PeerAssignmentStateUnverified || saved.UserId != 7 {
		t.Fatalf("peer projection lost the legacy owner: %+v", saved)
	}
	if !peerProjectionMarked(t, db) {
		t.Fatal("peer projection completion marker not recorded")
	}
}

// A current-version install with no marker is still projected: the marker, not
// the recorded schema version, decides, and no schema migration is needed.
func TestPeerProjectionRunsOnCurrentVersionWithoutMarker(t *testing.T) {
	rawUuid := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6}
	guid := strings.Repeat("f", 32)
	usePeerProjectionSource(t, &fakePeerRegistrationSource{registrations: []service.PeerRegistration{
		{Guid: guid, Id: "100", Uuid: hex.EncodeToString(rawUuid)},
	}})

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "current-version.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}, &model.DataMigration{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.Version{Version: DatabaseVersion}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString(rawUuid), UserId: 7,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed legacy peer: %v", err)
	}

	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v", err)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("peer projection = %+v, want guid %q matched without a schema bump", saved, guid)
	}
	if !peerProjectionMarked(t, db) {
		t.Fatal("peer projection completion marker not recorded")
	}
	var versions int64
	if err := db.Model(&model.Version{}).Count(&versions).Error; err != nil || versions != 1 {
		t.Fatalf("version rows = %d, error = %v; want no new version row", versions, err)
	}
}

// Migration 289 is a column addition only: an install recorded at 288 gains
// peers.last_sysinfo_at with the zero default, keeps its rows, and does not
// rerun the 288 projection.
func TestMigration289AddsLastSysinfoAtOnUpgradeFrom288(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-289.db")), &gorm.Config{})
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
	if err := db.Create(&model.Version{Version: 288}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 288 install completed the one-shot projection under the
	// previous version-keyed scheme.
	seedPeerProjectionMarker(t, db)
	// A recorded 288 install predates the column.
	if err := db.Migrator().DropColumn(&model.Peer{}, "last_sysinfo_at"); err != nil {
		t.Fatalf("simulate the 288 schema: %v", err)
	}
	if db.Migrator().HasColumn(&model.Peer{}, "last_sysinfo_at") {
		t.Fatal("last_sysinfo_at still present after drop; the test would not prove the migration")
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	if !db.Migrator().HasColumn(&model.Peer{}, "last_sysinfo_at") {
		t.Fatal("migration 289 did not add peers.last_sysinfo_at")
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" || saved.LastSysinfoAt != 0 {
		t.Fatalf("peer after migration = %+v, want the existing row with last_sysinfo_at 0", saved)
	}
	if source.calls != 0 {
		t.Fatalf("registration source called %d times on 288 -> 289", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// Migration 292 is an addition only: an install recorded at 291 gains the
// derived HBBS presence fields with the zero default and the presence snapshot
// singleton table, keeps its rows, and does not rerun the 288 projection.
func TestMigration292AddsPresenceOnUpgradeFrom291(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-292.db")), &gorm.Config{})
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
	if err := db.Create(&model.Version{Version: 291}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 291 install completed the one-shot projection under the
	// previous version-keyed scheme.
	seedPeerProjectionMarker(t, db)
	// A recorded 291 install predates the presence fields and the singleton.
	for _, column := range []string{"hbbs_online", "last_hbbs_seen"} {
		if err := db.Migrator().DropColumn(&model.Peer{}, column); err != nil {
			t.Fatalf("simulate the 291 schema (%s): %v", column, err)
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
			t.Fatalf("migration 292 did not add peers.%s", column)
		}
	}
	if !db.Migrator().HasTable(&model.PresenceSnapshot{}) {
		t.Fatal("migration 292 did not create the presence snapshot table")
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
		t.Fatalf("registration source called %d times on 291 -> 292", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// Migration 293 is an addition only: an install recorded at 292 gains the HBBS
// status projection with NULL/zero defaults, keeps its rows, and does not rerun
// the 288 projection.
func TestMigration293AddsHbbsStatusOnUpgradeFrom292(t *testing.T) {
	source := &fakePeerRegistrationSource{err: errors.New("must not be called")}
	usePeerProjectionSource(t, source)

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-293.db")), &gorm.Config{})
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
	if err := db.Create(&model.Version{Version: 292}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// A recorded 292 install completed the one-shot projection under the
	// previous version-keyed scheme.
	seedPeerProjectionMarker(t, db)
	// A recorded 292 install predates the status projection.
	for _, column := range []string{"hbbs_status", "hbbs_status_at"} {
		if err := db.Migrator().DropColumn(&model.Peer{}, column); err != nil {
			t.Fatalf("simulate the 292 schema (%s): %v", column, err)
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
			t.Fatalf("migration 293 did not add peers.%s", column)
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
		t.Fatalf("registration source called %d times on 292 -> 293", source.calls)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// An interrupted run leaves the schema and possibly some derived GUIDs behind
// without a version row. A failed run must record no version, and the next
// successful run must reconcile to the final state.
func TestPeerProjectionResumesAfterInterruptedRun(t *testing.T) {
	rawUuid := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6}
	guid := strings.Repeat("c", 32)
	usePeerProjectionSource(t, &fakePeerRegistrationSource{err: errors.New("hbbs unreachable")})

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "interrupted.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.Version{Version: 287}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}
	// State after AutoMigrate and a committed projection whose version row
	// was never written: columns exist and a derived GUID is already stored.
	staleGuid := strings.Repeat("d", 32)
	peer := model.Peer{
		Id: "100", Uuid: base64.StdEncoding.EncodeToString(rawUuid), UserId: 4,
		Guid: &staleGuid, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}

	if err := runDatabaseAutoUpdateOn(t, db); err == nil {
		t.Fatal("DatabaseAutoUpdate() succeeded with an unreachable HBBS, want retryable failure")
	}
	if got := latestVersion(t, db); got != 287 {
		t.Fatalf("latest database version after failed run = %d, want 287", got)
	}
	var versionCount int64
	if err := db.Model(&model.Version{}).Count(&versionCount).Error; err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if versionCount != 1 {
		t.Fatalf("version rows after failed run = %d, want the single 287 row", versionCount)
	}
	var interrupted model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&interrupted).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if interrupted.Guid == nil || *interrupted.Guid != staleGuid || interrupted.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("failed run changed the interrupted state: %+v", interrupted)
	}

	usePeerProjectionSource(t, &fakePeerRegistrationSource{registrations: []service.PeerRegistration{
		{Guid: guid, Id: "100", Uuid: hex.EncodeToString(rawUuid)},
	}})
	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("DatabaseAutoUpdate() retry error = %v", err)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version after retry = %d, want %d", got, DatabaseVersion)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched ||
		saved.AssignmentState != model.PeerAssignmentStateUnverified || saved.UserId != 4 {
		t.Fatalf("peer projection after retry = %+v, want guid %q matched with the legacy owner preserved", saved, guid)
	}
}

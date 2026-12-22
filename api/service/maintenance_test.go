package service

import (
	"path/filepath"
	apilogger "rustdesk-server/api/lib/logger"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
)

func newMaintenanceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "maintenance.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.AuditConn{}, &model.AuditFile{}, &model.LoginLog{},
		&model.ServerCmdAudit{}, &model.ServerAudit{}, &model.UserToken{},
		&model.MFAChallenge{}, &model.DeviceDeployment{},
	); err != nil {
		t.Fatal(err)
	}
	oldDB, oldLogger := DB, Logger
	t.Cleanup(func() { DB, Logger = oldDB, oldLogger })
	DB = db
	logger := apilogger.Discard()
	Logger = logger
	return db
}

func timeAt(at time.Time) model.TimeModel {
	return model.TimeModel{CreatedAt: custom_types.AutoTime(at)}
}

func countRows(t *testing.T, db *gorm.DB, dest any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(dest).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func TestMaintenanceZeroRetentionKeepsAuditRows(t *testing.T) {
	db := newMaintenanceTestDB(t)
	old := time.Now().Add(-200 * 24 * time.Hour)
	if err := db.Create(&model.AuditConn{TimeModel: timeAt(old)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AuditFile{TimeModel: timeAt(old)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.LoginLog{TimeModel: timeAt(old)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ServerCmdAudit{TimeModel: timeAt(old)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ServerAudit{
		Action:    model.ServerAuditActionPeerDelete,
		Result:    model.ServerAuditResultSuccess,
		CreatedAt: custom_types.AutoTime(old),
	}).Error; err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	runMaintenance(MaintenanceOptions{AuditRetentionDays: 0, Now: func() time.Time { return now }}, now)

	for _, dest := range []any{
		&model.AuditConn{}, &model.AuditFile{}, &model.LoginLog{},
		&model.ServerCmdAudit{}, &model.ServerAudit{},
	} {
		if got := countRows(t, db, dest); got != 1 {
			t.Fatalf("%T rows = %d, want 1 (0 keeps audit history forever)", dest, got)
		}
	}
}

func TestMaintenanceRetentionPurgesOnlyRowsOlderThanCutoff(t *testing.T) {
	db := newMaintenanceTestDB(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-31 * 24 * time.Hour)
	recent := now.Add(-29 * 24 * time.Hour)
	boundary := now.Add(-30 * 24 * time.Hour) // cutoff itself is kept (strict <)

	tables := []struct {
		name   string
		dest   any
		create func(at time.Time) uint
	}{
		{"audit_conn", &model.AuditConn{}, func(at time.Time) uint {
			row := &model.AuditConn{TimeModel: timeAt(at)}
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			return row.Id
		}},
		{"audit_file", &model.AuditFile{}, func(at time.Time) uint {
			row := &model.AuditFile{TimeModel: timeAt(at)}
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			return row.Id
		}},
		{"login_log", &model.LoginLog{}, func(at time.Time) uint {
			row := &model.LoginLog{TimeModel: timeAt(at)}
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			return row.Id
		}},
		{"server_cmd_audit", &model.ServerCmdAudit{}, func(at time.Time) uint {
			row := &model.ServerCmdAudit{TimeModel: timeAt(at)}
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			return row.Id
		}},
		{"server_audit", &model.ServerAudit{}, func(at time.Time) uint {
			row := &model.ServerAudit{
				Action:    model.ServerAuditActionPeerDelete,
				Result:    model.ServerAuditResultSuccess,
				CreatedAt: custom_types.AutoTime(at),
			}
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			return row.Id
		}},
	}
	for _, table := range tables {
		oldId, recentId, boundaryId := table.create(old), table.create(recent), table.create(boundary)
		runMaintenance(MaintenanceOptions{
			AuditRetentionDays: 30,
			Now:                func() time.Time { return now },
		}, now)
		var count int64
		if err := db.Model(table.dest).Where("id = ?", oldId).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s: row older than retention kept", table.name)
		}
		for label, id := range map[string]uint{"recent": recentId, "boundary": boundaryId} {
			count = 0
			if err := db.Model(table.dest).Where("id = ?", id).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("%s: %s row deleted", table.name, label)
			}
		}
		// Clean up the kept rows for the next table's purge assertion.
		if err := db.Where("1 = 1").Delete(table.dest).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestMaintenanceRetentionIsBatchedAndCapped(t *testing.T) {
	db := newMaintenanceTestDB(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-40 * 24 * time.Hour)
	for i := 0; i < 20; i++ {
		if err := db.Create(&model.AuditConn{TimeModel: timeAt(old)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	opts := MaintenanceOptions{
		AuditRetentionDays: 30,
		BatchSize:          7,
		MaxBatches:         1,
		Now:                func() time.Time { return now },
	}
	runMaintenance(opts, now)
	if got := countRows(t, db, &model.AuditConn{}); got != 13 {
		t.Fatalf("after one capped batch rows = %d, want 13", got)
	}
	opts.MaxBatches = 100
	runMaintenance(opts, now)
	if got := countRows(t, db, &model.AuditConn{}); got != 0 {
		t.Fatalf("after full purge rows = %d, want 0", got)
	}
}

func TestMaintenancePurgesExpiredDeviceDeploymentsWithoutOptIn(t *testing.T) {
	db := newMaintenanceTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	rows := []*model.DeviceDeployment{
		{Id: "expired-unconsumed", ExpiresAt: now.Add(-time.Minute).Unix()},
		{Id: "expired-consumed", ExpiresAt: now.Add(-time.Hour).Unix(), ConsumedAt: now.Add(-2 * time.Hour).Unix()},
		{Id: "unexpired", ExpiresAt: now.Add(time.Hour).Unix()},
		{Id: "no-expiry", ExpiresAt: 0},
	}
	for _, row := range rows {
		row.TimeModel = timeAt(now)
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldAudit := &model.ServerAudit{
		Action:    model.ServerAuditActionPeerDelete,
		Result:    model.ServerAuditResultSuccess,
		CreatedAt: custom_types.AutoTime(now.Add(-200 * 24 * time.Hour)),
	}
	if err := db.Create(oldAudit).Error; err != nil {
		t.Fatal(err)
	}

	runMaintenance(MaintenanceOptions{Now: func() time.Time { return now }}, now)

	for _, id := range []string{"expired-unconsumed", "expired-consumed"} {
		var count int64
		if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", id).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("expired deployment %q was kept", id)
		}
	}
	for _, id := range []string{"unexpired", "no-expiry"} {
		var count int64
		if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", id).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("usable deployment %q was deleted", id)
		}
	}
	if got := countRows(t, db, &model.ServerAudit{}); got != 1 {
		t.Fatalf("server_audits rows = %d, want 1 (zero retention keeps audit rows)", got)
	}
}

func TestMaintenancePurgesUnusableTokensAndChallenges(t *testing.T) {
	db := newMaintenanceTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	expired := &model.UserToken{UserId: 1, Token: "expired", ExpiredAt: now.Add(-time.Hour).Unix()}
	active := &model.UserToken{UserId: 1, Token: "active", ExpiredAt: now.Add(time.Hour).Unix()}
	// ExpiredAt 0 is rejected by InfoByAccessToken (0 < now), so it is unusable too.
	legacy := &model.UserToken{UserId: 1, Token: "legacy", ExpiredAt: 0}
	for _, row := range []*model.UserToken{expired, active, legacy} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	stale := &model.MFAChallenge{UserId: 2, Digest: strings.Repeat("a", 64), Fingerprint: "f", ExpiresAt: now.Add(-time.Minute).Unix()}
	live := &model.MFAChallenge{UserId: 3, Digest: strings.Repeat("b", 64), Fingerprint: "f", ExpiresAt: now.Add(time.Minute).Unix()}
	for _, row := range []*model.MFAChallenge{stale, live} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	runMaintenance(MaintenanceOptions{Now: func() time.Time { return now }}, now)

	for _, id := range []uint{expired.Id, legacy.Id} {
		var count int64
		if err := db.Model(&model.UserToken{}).Where("id = ?", id).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("unusable token %d kept", id)
		}
	}
	if got := countRows(t, db, &model.UserToken{}); got != 1 {
		t.Fatalf("user_token rows = %d, want 1 (active only)", got)
	}
	if got := countRows(t, db, &model.MFAChallenge{}); got != 1 {
		t.Fatalf("mfa_challenge rows = %d, want 1 (live only)", got)
	}
}

func TestMaintenanceOptionsNormalizeRetention(t *testing.T) {
	negative := MaintenanceOptions{AuditRetentionDays: -5}.normalized()
	if negative.AuditRetentionDays != 0 {
		t.Fatalf("negative retention = %d, want 0 (disabled)", negative.AuditRetentionDays)
	}
	huge := MaintenanceOptions{AuditRetentionDays: maxRetentionDays + 1}.normalized()
	if huge.AuditRetentionDays != maxRetentionDays {
		t.Fatalf("huge retention = %d, want clamp to %d", huge.AuditRetentionDays, maxRetentionDays)
	}
	defaults := MaintenanceOptions{}.normalized()
	if defaults.Interval != DefaultMaintenanceInterval || defaults.BatchSize != DefaultMaintenanceBatchSize ||
		defaults.MaxBatches != DefaultMaintenanceMaxBatches || defaults.Now == nil {
		t.Fatalf("defaults not applied: %+v", defaults)
	}
}

func TestMaintenanceDefaultNowUsesUTC(t *testing.T) {
	originalLocal := time.Local
	time.Local = time.FixedZone("local-test", 5*60*60)
	t.Cleanup(func() { time.Local = originalLocal })

	defaults := MaintenanceOptions{}.normalized()
	got := defaults.Now()
	if got.Location() != time.UTC || got.Format(time.RFC3339) != got.UTC().Format(time.RFC3339) {
		t.Fatalf("default Now() = %v (%v), want UTC", got, got.Location())
	}

	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("injected", 2*60*60))
	injected := MaintenanceOptions{Now: func() time.Time { return fixed }}.normalized()
	if got := injected.Now(); got != fixed {
		t.Fatalf("injected Now() = %v, want preserved %v", got, fixed)
	}
}

func TestStartMaintenanceStops(t *testing.T) {
	newMaintenanceTestDB(t)
	m := StartMaintenance(MaintenanceOptions{Interval: time.Hour})
	m.Stop()
	m.Stop() // safe to repeat
}

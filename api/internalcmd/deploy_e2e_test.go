package internalcmd_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newDeployPolicyDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "deploy-policy.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.AccessPolicy{}, &model.DeviceDeployment{}, &model.ServerAudit{}); err != nil {
		t.Fatalf("migrate deploy tables: %v", err)
	}
	return db
}

// TestDeployPolicyEndToEnd serves the real command grammar and the real
// service handler: Auto mode allows, required mode allows exactly once for the
// matching record and denies afterwards, and a malformed request is ERROR.
func TestDeployPolicyEndToEnd(t *testing.T) {
	db := newDeployPolicyDB(t)
	usePolicyDB(t, db)
	addr := startPolicyServer(t)

	id := "peer-1"
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	request := "deploy-policy " + id + " " + uuid + " " + pk

	// No policy row: Auto mode allows without writing anything.
	if got := policyExchange(t, addr, request); got != `{"allow":true}` {
		t.Fatalf("auto mode response = %q, want allow", got)
	}

	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, RequireDeployment: true,
	}).Error; err != nil {
		t.Fatalf("enable gate: %v", err)
	}
	if got := policyExchange(t, addr, request); got != `{"allow":false}` {
		t.Fatalf("missing record response = %q, want deny", got)
	}
	if err := db.Create(&model.DeviceDeployment{
		Id: id, UuidHex: uuid, PkHex: pk, TokenId: 5,
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed deployment: %v", err)
	}
	if got := policyExchange(t, addr, request); got != `{"allow":true}` {
		t.Fatalf("matching record response = %q, want allow", got)
	}
	if got := policyExchange(t, addr, request); got != `{"allow":false}` {
		t.Fatalf("consumed record response = %q, want deny", got)
	}

	if got := policyExchange(t, addr, "deploy-policy "+id+" "+uuid); got != "ERROR" {
		t.Fatalf("malformed request response = %q, want ERROR", got)
	}
}

// TestDeployPolicyEndToEndDatabaseError pins ERROR (HBBS fails closed) when the
// policy database is unavailable.
func TestDeployPolicyEndToEndDatabaseError(t *testing.T) {
	db := newDeployPolicyDB(t)
	usePolicyDB(t, db)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	addr := startPolicyServer(t)
	request := "deploy-policy peer-1 " + strings.Repeat("ab", 16) + " " + strings.Repeat("cd", 32)
	if got := policyExchange(t, addr, request); got != "ERROR" {
		t.Fatalf("database error response = %q, want ERROR", got)
	}
}

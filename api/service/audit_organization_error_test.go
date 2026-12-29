package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func armAuditMetadataFailureOnce(t *testing.T, db *gorm.DB, armed *bool) {
	t.Helper()
	fail := func(tx *gorm.DB) {
		if !*armed {
			return
		}
		table := lockTestTable(tx)
		sql := tx.Statement.SQL.String()
		if table == "sqlite_master" || strings.Contains(table, "information_schema") ||
			strings.Contains(sql, "sqlite_master") || strings.Contains(sql, "information_schema") {
			*armed = false
			_ = tx.AddError(errors.New("injected audit metadata failure"))
		}
	}
	queryName := "test:audit_metadata_fail_query_" + t.Name()
	if err := db.Callback().Query().Before("gorm:query").Register(queryName, fail); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Query().Remove(queryName)
	})
}

func seedAuditAttributionFixture(t *testing.T) (*orgUsersServiceEnv, *model.Organization, string) {
	t.Helper()
	env := newLoginAuditServiceEnv(t)
	org := env.createOrg("Audit Retry Org", 0)
	member := env.createUser("audit-retry-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	guid := fmt.Sprintf("%032x", 0xA701)
	mustCreatePeer(t, env.db, &model.Peer{
		Id: "audit-retry-reporter", Guid: &guid, MatchState: model.PeerMatchStateMatched,
		UserId: member.Id, AssignmentState: model.PeerAssignmentStateVerified,
	})
	return env, org, guid
}

func TestAuditMetadataFailurePropagatesAndRetrySucceeds(t *testing.T) {
	t.Run("connection", func(t *testing.T) {
		env, org, guid := seedAuditAttributionFixture(t)
		audits := &AuditService{}
		event := func() *model.AuditConn {
			return &model.AuditConn{
				Action: model.AuditActionNew, ConnId: 11, PeerId: "target",
				Uuid: projectionBase64Uuid(0xA7), Nonce: "metadata-retry-conn",
				RegistrationGuid: &guid, Source: model.AuditSourceClient,
			}
		}
		var armed = true
		armAuditMetadataFailureOnce(t, env.db, &armed)
		if err := audits.RecordAuditConn(event()); err == nil {
			t.Fatal("RecordAuditConn with metadata failure succeeded, want propagated error")
		}
		if armed {
			t.Fatal("audit metadata failure callback did not run")
		}
		var count int64
		if err := env.db.Model(&model.AuditConn{}).Where("nonce = ?", "metadata-retry-conn").Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("rows after metadata failure = %d err=%v, want no row", count, err)
		}
		if err := audits.RecordAuditConn(event()); err != nil {
			t.Fatalf("retry RecordAuditConn: %v", err)
		}
		var stored model.AuditConn
		if err := env.db.Where("nonce = ?", "metadata-retry-conn").First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.OrganizationId != org.Id {
			t.Fatalf("retried connection organization = %d, want %d", stored.OrganizationId, org.Id)
		}
	})

	t.Run("file", func(t *testing.T) {
		env, org, guid := seedAuditAttributionFixture(t)
		audits := &AuditService{}
		event := func() *model.AuditFile {
			return &model.AuditFile{
				PeerId: "target", Path: "/tmp/audit-retry", Info: "{}", Uuid: "audit-retry-file",
				ConnId: 21, Nonce: "metadata-retry-file", RegistrationGuid: &guid,
				Source: model.AuditSourceClient,
			}
		}
		var armed = true
		armAuditMetadataFailureOnce(t, env.db, &armed)
		if err := audits.RecordAuditFile(event()); err == nil {
			t.Fatal("RecordAuditFile with metadata failure succeeded, want propagated error")
		}
		if armed {
			t.Fatal("audit metadata failure callback did not run")
		}
		var count int64
		if err := env.db.Model(&model.AuditFile{}).Where("nonce = ?", "metadata-retry-file").Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("rows after metadata failure = %d err=%v, want no row", count, err)
		}
		if err := audits.RecordAuditFile(event()); err != nil {
			t.Fatalf("retry RecordAuditFile: %v", err)
		}
		var stored model.AuditFile
		if err := env.db.Where("nonce = ?", "metadata-retry-file").First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.OrganizationId != org.Id {
			t.Fatalf("retried file organization = %d, want %d", stored.OrganizationId, org.Id)
		}
	})
}

func TestAuditSavedEventRetryIsIdempotentWhenAttributionFails(t *testing.T) {
	t.Run("connection", func(t *testing.T) {
		env, org, guid := seedAuditAttributionFixture(t)
		audits := &AuditService{}
		event := func() *model.AuditConn {
			return &model.AuditConn{
				Action: model.AuditActionNew, ConnId: 31, PeerId: "target",
				Uuid: projectionBase64Uuid(0xA8), Nonce: "saved-retry-conn",
				RegistrationGuid: &guid, Source: model.AuditSourceClient,
			}
		}
		if err := audits.RecordAuditConn(event()); err != nil {
			t.Fatalf("initial RecordAuditConn: %v", err)
		}
		var armed = true
		armAuditMetadataFailureOnce(t, env.db, &armed)
		if err := audits.RecordAuditConn(event()); err != nil {
			t.Fatalf("saved retry with attribution failure = %v, want idempotent nil", err)
		}
		if armed {
			t.Fatal("audit metadata failure callback did not run on saved retry")
		}
		var count int64
		if err := env.db.Model(&model.AuditConn{}).Where("nonce = ?", "saved-retry-conn").Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("saved retry rows = %d err=%v, want 1", count, err)
		}
		var stored model.AuditConn
		if err := env.db.Where("nonce = ?", "saved-retry-conn").First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.OrganizationId != org.Id {
			t.Fatalf("saved connection organization = %d, want %d", stored.OrganizationId, org.Id)
		}
	})

	t.Run("file", func(t *testing.T) {
		env, org, guid := seedAuditAttributionFixture(t)
		audits := &AuditService{}
		event := func() *model.AuditFile {
			return &model.AuditFile{
				PeerId: "target", Path: "/tmp/saved-retry", Info: "{}", Uuid: "saved-retry-file",
				ConnId: 41, Nonce: "saved-retry-file", RegistrationGuid: &guid,
				Source: model.AuditSourceClient,
			}
		}
		if err := audits.RecordAuditFile(event()); err != nil {
			t.Fatalf("initial RecordAuditFile: %v", err)
		}
		var armed = true
		armAuditMetadataFailureOnce(t, env.db, &armed)
		if err := audits.RecordAuditFile(event()); err != nil {
			t.Fatalf("saved file retry with attribution failure = %v, want idempotent nil", err)
		}
		if armed {
			t.Fatal("audit metadata failure callback did not run on saved file retry")
		}
		var count int64
		if err := env.db.Model(&model.AuditFile{}).Where("nonce = ?", "saved-retry-file").Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("saved file retry rows = %d err=%v, want 1", count, err)
		}
		var stored model.AuditFile
		if err := env.db.Where("nonce = ?", "saved-retry-file").First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.OrganizationId != org.Id {
			t.Fatalf("saved file organization = %d, want %d", stored.OrganizationId, org.Id)
		}
	})
}

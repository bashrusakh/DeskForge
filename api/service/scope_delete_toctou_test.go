package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newScopeDeleteFixture(t *testing.T) *orgScopeFixture {
	t.Helper()
	f := newOrgScopeFixture(t, true)
	if err := f.db.AutoMigrate(&model.LoginLog{}, &model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate delete tables: %v", err)
	}
	return f
}

func flipBeforeDelete(t *testing.T, db *gorm.DB, table, stmt string, args ...any) {
	t.Helper()
	name := "test:flip_before_delete:" + t.Name()
	fired := false
	if err := db.Callback().Delete().Before("gorm:delete").Register(name, func(tx *gorm.DB) {
		if fired || tx.Statement.Table != table {
			return
		}
		fired = true
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, stmt, args...); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Delete().Remove(name) })
}

func mustCreateLoginLog(t *testing.T, f *orgScopeFixture, orgID uint) *model.LoginLog {
	t.Helper()
	row := &model.LoginLog{
		OrganizationId: orgID, Client: model.LoginLogClientApp,
		Type: model.LoginLogTypeAccount, Ip: "192.0.2.1",
	}
	if err := f.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func mustCreateShareRecord(t *testing.T, f *orgScopeFixture, ownerID uint, token string) *model.ShareRecord {
	t.Helper()
	row := &model.ShareRecord{
		UserId: ownerID, PeerId: "peer-1", ShareToken: token, Password: "pw",
	}
	if err := f.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func TestScopedSingleDeleteRollsBackWhenRowLeavesScope(t *testing.T) {
	t.Run("login log", func(t *testing.T) {
		f := newScopeDeleteFixture(t)
		row := mustCreateLoginLog(t, f, f.orgA.Id)
		flipBeforeDelete(t, f.db, "login_logs", "UPDATE login_logs SET organization_id = 0 WHERE id = ?", row.Id)
		if err := (&LoginLogService{}).DeleteInScope(scopeA(f), row.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete error = %v, want ErrRecordNotFound", err)
		}
		stored, err := (&LoginLogService{}).InfoByIdInScope(GlobalScope(), row.Id)
		if err != nil || stored.OrganizationId != f.orgA.Id {
			t.Fatalf("row after rejected delete = %+v err=%v", stored, err)
		}
	})
	t.Run("audit conn", func(t *testing.T) {
		f := newScopeDeleteFixture(t)
		row := &model.AuditConn{
			OrganizationId: f.orgA.Id, Action: model.AuditActionNew,
			ConnId: 1, Uuid: "conn-uuid",
		}
		if err := f.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		flipBeforeDelete(t, f.db, "audit_conns", "UPDATE audit_conns SET organization_id = 0 WHERE id = ?", row.Id)
		if err := (&AuditService{}).DeleteAuditConnInScope(scopeA(f), row.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete error = %v, want ErrRecordNotFound", err)
		}
		var stored model.AuditConn
		if err := f.db.First(&stored, row.Id).Error; err != nil || stored.OrganizationId != f.orgA.Id {
			t.Fatalf("row after rejected delete = %+v err=%v", stored, err)
		}
	})
	t.Run("server audit", func(t *testing.T) {
		f := newScopeDeleteFixture(t)
		row := &model.ServerAudit{
			OrganizationId: f.orgA.Id, Action: model.ServerAuditActionPeerDelete,
			ObjectId: "1", Result: model.ServerAuditResultSuccess,
		}
		if err := f.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		flipBeforeDelete(t, f.db, "server_audits", "UPDATE server_audits SET organization_id = 0 WHERE id = ?", row.Id)
		if err := (&ServerAuditService{}).DeleteInScope(scopeA(f), row.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete error = %v, want ErrRecordNotFound", err)
		}
		var stored model.ServerAudit
		if err := f.db.First(&stored, row.Id).Error; err != nil || stored.OrganizationId != f.orgA.Id {
			t.Fatalf("row after rejected delete = %+v err=%v", stored, err)
		}
	})
	t.Run("share record", func(t *testing.T) {
		f := newScopeDeleteFixture(t)
		owner := f.createUser("delete-share-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		row := mustCreateShareRecord(t, f, owner.Id, "delete-scope-share-a")
		flipBeforeDelete(t, f.db, "share_records", "UPDATE users SET organization_id = 0 WHERE id = ?", owner.Id)
		if err := AllService.ShareRecordService.DeleteInScope(scopeA(f), row.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("delete error = %v, want ErrRecordNotFound", err)
		}
		var stored model.ShareRecord
		if err := f.db.First(&stored, row.Id).Error; err != nil || stored.UserId != owner.Id {
			t.Fatalf("share row after rejected delete = %+v err=%v", stored, err)
		}
		var storedOwner model.User
		if err := f.db.First(&storedOwner, owner.Id).Error; err != nil || storedOwner.OrganizationId != f.orgA.Id {
			t.Fatalf("owner after rejected delete = %+v err=%v", storedOwner, err)
		}
	})
}

func TestScopedBatchDeleteRollsBackWhenAnyRowLeavesScope(t *testing.T) {
	t.Run("login logs", func(t *testing.T) {
		f := newScopeDeleteFixture(t)
		first := mustCreateLoginLog(t, f, f.orgA.Id)
		second := mustCreateLoginLog(t, f, f.orgA.Id)
		flipBeforeDelete(t, f.db, "login_logs", "UPDATE login_logs SET organization_id = 0 WHERE id = ?", second.Id)
		if err := (&LoginLogService{}).BatchDeleteInScope(scopeA(f), []uint{first.Id, second.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("batch delete error = %v, want ErrRecordNotFound", err)
		}
		var rows []model.LoginLog
		if err := f.db.Where("id IN ?", []uint{first.Id, second.Id}).Find(&rows).Error; err != nil || len(rows) != 2 {
			t.Fatalf("rows after rejected batch = %+v err=%v", rows, err)
		}
		for _, row := range rows {
			if row.OrganizationId != f.orgA.Id {
				t.Fatalf("row organization after rollback = %+v", row)
			}
		}
	})
	t.Run("share records", func(t *testing.T) {
		f := newScopeDeleteFixture(t)
		owner1 := f.createUser("delete-batch-owner-1", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		owner2 := f.createUser("delete-batch-owner-2", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		first := mustCreateShareRecord(t, f, owner1.Id, "delete-batch-share-1")
		second := mustCreateShareRecord(t, f, owner2.Id, "delete-batch-share-2")
		flipBeforeDelete(t, f.db, "share_records", "UPDATE users SET organization_id = 0 WHERE id = ?", owner2.Id)
		if err := AllService.ShareRecordService.BatchDeleteInScope(scopeA(f), []uint{first.Id, second.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("batch delete error = %v, want ErrRecordNotFound", err)
		}
		var shares []model.ShareRecord
		if err := f.db.Where("id IN ?", []uint{first.Id, second.Id}).Find(&shares).Error; err != nil || len(shares) != 2 {
			t.Fatalf("shares after rejected batch = %+v err=%v", shares, err)
		}
		var storedOwner model.User
		if err := f.db.First(&storedOwner, owner2.Id).Error; err != nil || storedOwner.OrganizationId != f.orgA.Id {
			t.Fatalf("owner after rejected batch = %+v err=%v", storedOwner, err)
		}
	})
}

func TestScopedDeleteDuplicatesAndGlobalScope(t *testing.T) {
	f := newScopeDeleteFixture(t)
	first := mustCreateLoginLog(t, f, f.orgA.Id)
	second := mustCreateLoginLog(t, f, f.orgA.Id)
	foreign := mustCreateLoginLog(t, f, f.orgB.Id)
	svc := &LoginLogService{}
	if err := svc.BatchDeleteInScope(scopeA(f), []uint{first.Id, second.Id, first.Id}); err != nil {
		t.Fatalf("own batch delete: %v", err)
	}
	if err := svc.DeleteInScope(scopeA(f), first.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("already deleted error = %v, want ErrRecordNotFound", err)
	}
	if err := svc.DeleteInScope(GlobalScope(), foreign.Id); err != nil {
		t.Fatalf("global single delete: %v", err)
	}
	if err := svc.DeleteInScope(GlobalScope(), foreign.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("global absent delete error = %v, want ErrRecordNotFound", err)
	}
	global1 := mustCreateLoginLog(t, f, f.orgB.Id)
	global2 := mustCreateLoginLog(t, f, f.orgB.Id)
	if err := svc.BatchDeleteInScope(GlobalScope(), []uint{global1.Id, global2.Id, global1.Id}); err != nil {
		t.Fatalf("global batch delete: %v", err)
	}
	remaining := mustCreateLoginLog(t, f, f.orgB.Id)
	if err := svc.BatchDeleteInScope(GlobalScope(), []uint{remaining.Id, 999999}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("global mixed batch error = %v, want ErrRecordNotFound", err)
	}
	if stored, err := svc.InfoByIdInScope(GlobalScope(), remaining.Id); err != nil || stored.Id != remaining.Id {
		t.Fatalf("remaining row after global mixed batch = %+v err=%v", stored, err)
	}

	ownerA := f.createUser("delete-dup-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("delete-dup-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	shareA1 := mustCreateShareRecord(t, f, ownerA.Id, "delete-dup-share-a1")
	shareA2 := mustCreateShareRecord(t, f, ownerA.Id, "delete-dup-share-a2")
	shareB := mustCreateShareRecord(t, f, ownerB.Id, "delete-dup-share-b")
	if err := AllService.ShareRecordService.BatchDeleteInScope(scopeA(f), []uint{shareA1.Id, shareA2.Id, shareA1.Id}); err != nil {
		t.Fatalf("own share batch delete: %v", err)
	}
	if err := AllService.ShareRecordService.DeleteInScope(scopeA(f), shareB.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign share delete error = %v, want ErrRecordNotFound", err)
	}
	if err := AllService.ShareRecordService.DeleteInScope(GlobalScope(), shareB.Id); err != nil {
		t.Fatalf("global share delete: %v", err)
	}
	if err := AllService.ShareRecordService.DeleteInScope(GlobalScope(), shareB.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("global absent share delete error = %v, want ErrRecordNotFound", err)
	}
}

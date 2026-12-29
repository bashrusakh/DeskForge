package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func peerAuditTestLocksUpdate(tx *gorm.DB) bool {
	locking, ok := tx.Statement.Clauses["FOR"].Expression.(clause.Locking)
	return ok && locking.Strength == clause.LockingStrengthUpdate
}

func TestUpdateAdminOrgAttributionFailureRollsBackAndSkipsAudit(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("update-org-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	guid := projectionGuid(0x81)
	peer := f.createPeer("update-org-peer", func(p *model.Peer) {
		p.Guid = &guid
		p.UserId = owner.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Hostname = "old-host"
	})
	failing := true
	const callbackName = "test:peer_audit_org_attribution_failure"
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !failing {
			return
		}
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "users" || table == "device_groups" {
			_ = tx.AddError(errors.New("injected peer organization attribution failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

	host := "new-host"
	if err := AllService.PeerService.UpdateAdmin(
		&model.Peer{RowId: peer.RowId}, &host, nil, nil, nil, f.admin,
	); err == nil {
		t.Fatal("UpdateAdmin succeeded although organization attribution failed")
	}
	failing = false
	if saved := loadPeer(t, f.db, peer.RowId); saved.Hostname != "old-host" {
		t.Fatalf("metadata update was not rolled back: %+v", saved)
	}
	if rows := loadServerAuditRows(t, f.db); len(rows) != 0 {
		t.Fatalf("failed attribution wrote audit rows (including org 0): %+v", rows)
	}
}

func TestUpdateAdminLocksCurrentRowAndAuditsLockedOrganization(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("update-lock-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	guid := projectionGuid(0x82)
	peer := f.createPeer("update-lock-peer", func(p *model.Peer) {
		p.Guid = &guid
		p.UserId = owner.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Hostname = "old-host"
	})
	locked := false
	const callbackName = "test:peer_audit_update_lock"
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "peers" && peerAuditTestLocksUpdate(tx) {
			locked = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

	host := "new-host"
	if err := AllService.PeerService.UpdateAdmin(
		&model.Peer{RowId: peer.RowId}, &host, nil, nil, nil, f.admin,
	); err != nil {
		t.Fatalf("UpdateAdmin: %v", err)
	}
	if !locked {
		t.Fatal("UpdateAdmin did not lock the current peer row FOR UPDATE")
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerMetadataUpdate ||
		rows[0].OrganizationId != f.orgA.Id || rows[0].Result != model.ServerAuditResultSuccess ||
		rows[0].Context != "changed=hostname" ||
		rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != *peer.Guid {
		t.Fatalf("metadata audit = %+v, want one org A hostname entry", rows)
	}
}

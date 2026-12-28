package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

func TestAssignDeviceMixedLegacyRowRepeatIsIdempotent(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("idempotent-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	mixed := orgScopePeer(f, "mixed-legacy", 0x41, func(p *model.Peer) {
		p.UserId = f.admin.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	auditCount := func() int { return len(loadServerAuditRows(t, f.db)) }
	if _, err := AllService.PeerService.AssignDevice(mixed.RowId, nil, nil, f.admin); err != nil {
		t.Fatalf("omitted repeat = %v, want idempotent success", err)
	}
	if auditCount() != 0 {
		t.Fatalf("omitted repeat wrote audits: %+v", loadServerAuditRows(t, f.db))
	}
	res, err := AllService.PeerService.AssignDevice(mixed.RowId, assignUint(f.admin.Id), nil, f.admin)
	if err != nil {
		t.Fatalf("explicit repeat = %v, want idempotent success", err)
	}
	if res.UserId != f.admin.Id || res.GroupId != f.dgA.Id || res.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("explicit repeat result = %+v", res)
	}
	if auditCount() != 0 {
		t.Fatalf("explicit repeat wrote audits: %+v", loadServerAuditRows(t, f.db))
	}
	if _, err := AllService.PeerService.AssignDevice(mixed.RowId, assignUint(f.admin.Id), assignUint(f.dgB.Id), f.admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("changed mixed assignment error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	if auditCount() != 0 {
		t.Fatalf("rejected mixed assignment wrote audits: %+v", loadServerAuditRows(t, f.db))
	}
	res, err = AllService.PeerService.AssignDevice(mixed.RowId, assignUint(ownerA.Id), assignUint(f.dgA.Id), f.admin)
	if err != nil || res.UserId != ownerA.Id || res.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("valid same-org assignment = %+v, %v", res, err)
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 1 || rows[0].OrganizationId != f.orgA.Id {
		t.Fatalf("valid assignment audits = %+v, want one org A entry", rows)
	}
	unverified := orgScopePeer(f, "mixed-unverified", 0x42, func(p *model.Peer) {
		p.UserId = f.admin.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateUnverified
	})
	if _, err := AllService.PeerService.AssignDevice(unverified.RowId, assignUint(f.admin.Id), nil, f.admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("promotion of unverified mixed row error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	saved := loadPeer(t, f.db, unverified.RowId)
	if saved.UserId != f.admin.Id || saved.GroupId != f.dgA.Id || saved.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("rejected promotion changed row: %+v", saved)
	}
	if auditCount() != 1 {
		t.Fatalf("rejected promotion wrote audits: %+v", loadServerAuditRows(t, f.db))
	}
	res, err = AllService.PeerService.AssignDevice(unverified.RowId, nil, nil, f.admin)
	if err != nil || res.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("omitted unverified repeat = %+v, %v; want preserved unverified", res, err)
	}
	if auditCount() != 1 {
		t.Fatalf("omitted unverified repeat wrote audits: %+v", loadServerAuditRows(t, f.db))
	}
}

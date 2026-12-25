package service

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestRevokeUserDeviceSessionsRequiresPeerOwnershipFlagOff(t *testing.T) {
	db := newPeerSessionTestDB(t)
	ownGuid := projectionGuid(0x91)
	foreignGuid := projectionGuid(0x92)
	own := &model.Peer{
		Id: "own-peer", Uuid: projectionBase64Uuid(0x90), Guid: &ownGuid,
		UserId: 1, AssignmentState: model.PeerAssignmentStateVerified,
	}
	foreign := &model.Peer{
		Id: "foreign-peer", Uuid: projectionBase64Uuid(0x92), Guid: &foreignGuid,
		UserId: 2, AssignmentState: model.PeerAssignmentStateVerified,
	}
	mustCreatePeer(t, db, own)
	mustCreatePeer(t, db, foreign)
	createTestToken(t, db, 1, "own-token", own.Uuid)
	createTestToken(t, db, 1, "foreign-device-token", foreign.Uuid)
	createTestToken(t, db, 2, "other-user-foreign", foreign.Uuid)
	operator := &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"}

	if revoked, err := AllService.PeerService.RevokeUserDeviceSessions(foreign.RowId, operator); !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
		t.Fatalf("foreign revoke = %d, %v; want 0, ErrRecordNotFound", revoked, err)
	}
	if remaining := len(remainingTokenNames(t, db)); remaining != 3 {
		t.Fatalf("tokens after foreign revoke = %d, want 3", remaining)
	}
	var successAudits int64
	if err := db.Model(&model.ServerAudit{}).
		Where("action = ? AND result = ?", model.ServerAuditActionMySessionRevoke, model.ServerAuditResultSuccess).
		Count(&successAudits).Error; err != nil || successAudits != 0 {
		t.Fatalf("success audits after foreign revoke = %d err=%v, want 0", successAudits, err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("failure audits after foreign revoke = %+v, want 1", rows)
	}
	foreignEntry := rows[0]
	if foreignEntry.Result != model.ServerAuditResultFailure || foreignEntry.ObjectGuid != nil ||
		foreignEntry.ObjectId != strconv.FormatUint(uint64(foreign.RowId), 10) ||
		foreignEntry.Context != "reason="+ServerAuditReasonNotFound ||
		foreignEntry.ObjectId == foreign.Id || strings.Contains(foreignEntry.Context, foreignGuid) {
		t.Fatalf("foreign failure audit = %+v", foreignEntry)
	}

	if revoked, err := AllService.PeerService.RevokeUserDeviceSessions(99999, operator); !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
		t.Fatalf("missing revoke = %d, %v; want 0, ErrRecordNotFound", revoked, err)
	}
	rows = loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("failure audits after missing revoke = %d, want 2", len(rows))
	}
	missingEntry := rows[1]
	if missingEntry.Result != foreignEntry.Result || missingEntry.ObjectGuid != nil ||
		missingEntry.Context != foreignEntry.Context {
		t.Fatalf("missing failure audit = %+v, foreign = %+v", missingEntry, foreignEntry)
	}

	if revoked, err := AllService.PeerService.RevokeUserDeviceSessionsBatch(
		[]uint{own.RowId, foreign.RowId}, operator,
	); !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
		t.Fatalf("mixed batch revoke = %d, %v; want 0, ErrRecordNotFound", revoked, err)
	}
	if remaining := len(remainingTokenNames(t, db)); remaining != 3 {
		t.Fatalf("tokens after mixed batch = %d, want the rolled-back 3", remaining)
	}
	rows = loadServerAuditRows(t, db)
	var batchSuccess int64
	for _, row := range rows {
		if row.Action == model.ServerAuditActionMySessionRevoke && row.Result == model.ServerAuditResultSuccess {
			batchSuccess++
		}
		if row.ObjectGuid != nil && *row.ObjectGuid == foreignGuid {
			t.Fatalf("failure audit leaked foreign guid: %+v", row)
		}
		if row.ObjectId == foreign.Id {
			t.Fatalf("failure audit leaked foreign id: %+v", row)
		}
	}
	if batchSuccess != 0 {
		t.Fatalf("mixed batch success audits = %d, want 0", batchSuccess)
	}
}

func TestRevokeUserDeviceSessionsRequiresPeerOwnershipFlagOn(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	userA := f.createUser("ownership-user-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userA2 := f.createUser("ownership-user-a2", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userB := f.createUser("ownership-user-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	ownGuid := projectionGuid(0xa1)
	sameOrgGuid := projectionGuid(0xa2)
	crossOrgGuid := projectionGuid(0xa3)
	own := f.createPeer("ownership-own", func(p *model.Peer) {
		p.UserId = userA.Id
		p.GroupId = f.groupA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Uuid = projectionBase64Uuid(0xa1)
		p.Guid = &ownGuid
	})
	sameOrg := f.createPeer("ownership-same-org", func(p *model.Peer) {
		p.UserId = userA2.Id
		p.GroupId = f.groupA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Uuid = projectionBase64Uuid(0xa2)
		p.Guid = &sameOrgGuid
	})
	crossOrg := f.createPeer("ownership-cross-org", func(p *model.Peer) {
		p.UserId = userB.Id
		p.GroupId = f.groupB.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Uuid = projectionBase64Uuid(0xa3)
		p.Guid = &crossOrgGuid
	})
	for i, token := range []struct {
		name, device string
	}{
		{"ownership-own-token", own.Uuid},
		{"ownership-same-token", sameOrg.Uuid},
		{"ownership-cross-token", crossOrg.Uuid},
	} {
		if err := f.db.Create(&model.UserToken{
			UserId: userA.Id, Token: token.name, DeviceUuid: token.device,
		}).Error; err != nil {
			t.Fatalf("create token %d: %v", i, err)
		}
	}
	operator := &model.User{IdModel: model.IdModel{Id: userA.Id}, Username: userA.Username}
	for _, target := range []*model.Peer{sameOrg, crossOrg} {
		if revoked, err := AllService.PeerService.RevokeUserDeviceSessions(target.RowId, operator); !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
			t.Fatalf("flag-on foreign revoke %s = %d, %v; want 0, ErrRecordNotFound", target.Id, revoked, err)
		}
	}
	principal, err := ResolveScopedPrincipal(f.db, userA.Id)
	if err != nil {
		t.Fatalf("resolve principal: %v", err)
	}
	if revoked, err := AllService.PeerService.RevokeUserDeviceSessionsBatchForPrincipal(
		principal, []uint{own.RowId, sameOrg.RowId}, operator,
	); !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
		t.Fatalf("flag-on mixed principal batch = %d, %v; want 0, ErrRecordNotFound", revoked, err)
	}
	var tokenCount int64
	if err := f.db.Model(&model.UserToken{}).Where("user_id = ?", userA.Id).Count(&tokenCount).Error; err != nil || tokenCount != 3 {
		t.Fatalf("user A tokens after foreign attempts = %d err=%v, want 3", tokenCount, err)
	}
	var successAudits int64
	if err := f.db.Model(&model.ServerAudit{}).
		Where("action = ? AND result = ?", model.ServerAuditActionMySessionRevoke, model.ServerAuditResultSuccess).
		Count(&successAudits).Error; err != nil || successAudits != 0 {
		t.Fatalf("flag-on foreign success audits = %d err=%v, want 0", successAudits, err)
	}
	var audits []model.ServerAudit
	if err := f.db.Where("action = ?", model.ServerAuditActionMySessionRevoke).Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range audits {
		if row.ObjectGuid != nil && (*row.ObjectGuid == sameOrgGuid || *row.ObjectGuid == crossOrgGuid) {
			t.Fatalf("flag-on failure audit leaked foreign guid: %+v", row)
		}
		if row.ObjectId == sameOrg.Id || row.ObjectId == crossOrg.Id {
			t.Fatalf("flag-on failure audit leaked foreign id: %+v", row)
		}
	}
	if revoked, err := AllService.PeerService.RevokeUserDeviceSessions(own.RowId, operator); err != nil || revoked != 1 {
		t.Fatalf("flag-on own revoke = %d, %v; want 1, nil", revoked, err)
	}
	var storedOwn model.ServerAudit
	if err := f.db.Where("action = ? AND result = ?", model.ServerAuditActionMySessionRevoke, model.ServerAuditResultSuccess).
		First(&storedOwn).Error; err != nil || storedOwn.ObjectId != own.Id || storedOwn.ObjectGuid == nil || *storedOwn.ObjectGuid != ownGuid ||
		storedOwn.OrganizationId != f.orgA.Id {
		t.Fatalf("flag-on own success audit = %+v err=%v", storedOwn, err)
	}
}

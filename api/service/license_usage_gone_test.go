package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

func TestQuotaCountsExcludeRegistrationGonePeers(t *testing.T) {
	env := newQuotaTestEnv(t)
	rows := []*model.Peer{
		{Id: "matched-assigned", UserId: 10, MatchState: model.PeerMatchStateMatched},
		{Id: "matched-grouped", GroupId: 5, MatchState: model.PeerMatchStateMatched},
		{Id: "quarantined-assigned", UserId: 11, MatchState: model.PeerMatchStateQuarantined},
		{Id: "unreconciled-grouped", GroupId: 6, MatchState: model.PeerMatchStateUnreconciled},
		{Id: "gone-assigned", UserId: 12, MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-grouped", GroupId: 7, MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-both", UserId: 13, GroupId: 8, MatchState: model.PeerMatchStateRegistrationGone},
	}
	for _, row := range rows {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatalf("create %s: %v", row.Id, err)
		}
	}

	managed, err := ManagedDeviceCount(env.db)
	if err != nil || managed != 4 {
		t.Fatalf("managed devices = %d, err %v, want 4", managed, err)
	}
	assigned, err := AssignedDeviceCount(env.db)
	if err != nil || assigned != 2 {
		t.Fatalf("assigned devices = %d, err %v, want 2", assigned, err)
	}
	for name, want := range map[string]uint64{
		model.LicenseQuotaManagedDevices: 4,
		model.LicenseQuotaAssignments:    2,
	} {
		used, err := env.svc.QuotaUsage(name)
		if err != nil || used != want {
			t.Fatalf("quota %s usage = %d, err %v, want %d", name, used, err, want)
		}
	}
}

func TestQuotaBoundaryAssignmentsIgnoresRegistrationGone(t *testing.T) {
	env := quotaAssignmentEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 1,
		model.LicenseQuotaAssignments:    1,
	})
	owner := &model.User{Username: "owner"}
	if err := env.db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	operator := &model.User{Username: "admin"}
	goneGuid := "guid-gone"
	if err := env.db.Create(&model.Peer{
		Id:         "gone",
		Uuid:       "uuid-gone",
		Guid:       &goneGuid,
		UserId:     owner.Id,
		MatchState: model.PeerMatchStateRegistrationGone,
	}).Error; err != nil {
		t.Fatal(err)
	}
	freshGuid := "guid-fresh"
	fresh := &model.Peer{
		Id:         "fresh",
		Uuid:       "uuid-fresh",
		Guid:       &freshGuid,
		MatchState: model.PeerMatchStateMatched,
	}
	if err := env.db.Create(fresh).Error; err != nil {
		t.Fatal(err)
	}

	names := []string{model.LicenseQuotaManagedDevices, model.LicenseQuotaAssignments}
	for _, name := range names {
		used, err := env.svc.QuotaUsage(name)
		if err != nil || used != 0 {
			t.Fatalf("%s usage with only a gone assigned row = %d, err %v, want 0", name, used, err)
		}
		if err := env.svc.CheckQuotaAdditional(name, 1); err != nil {
			t.Fatalf("%s boundary rejected new assignment because of gone row: %v", name, err)
		}
	}

	if _, err := AllService.PeerService.AssignDevice(fresh.RowId, assignUint(owner.Id), nil, operator); err != nil {
		t.Fatalf("assignment at limit with only extra row gone was rejected: %v", err)
	}
	for _, name := range names {
		used, err := env.svc.QuotaUsage(name)
		if err != nil || used != 1 {
			t.Fatalf("%s usage after assignment = %d, err %v, want 1", name, used, err)
		}
		err = env.svc.CheckQuotaAdditional(name, 1)
		var rejection *EntitlementError
		if !errors.As(err, &rejection) || rejection.Code != EntitlementCodeQuota ||
			rejection.Quota != name || rejection.Used != 1 || rejection.Limit != 1 {
			t.Fatalf("N+1 %s check = %v, want quota rejection at 1/1", name, err)
		}
	}

	secondGuid := "guid-second"
	second := &model.Peer{
		Id:         "second",
		Uuid:       "uuid-second",
		Guid:       &secondGuid,
		MatchState: model.PeerMatchStateMatched,
	}
	if err := env.db.Create(second).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := AllService.PeerService.AssignDevice(second.RowId, assignUint(owner.Id), nil, operator); !IsEntitlementError(err) {
		t.Fatalf("N+1 assignment error = %v, want quota rejection", err)
	}
	var rejected model.Peer
	if err := env.db.Where("row_id = ?", second.RowId).First(&rejected).Error; err != nil {
		t.Fatal(err)
	}
	if rejected.UserId != 0 {
		t.Fatalf("over-quota peer was assigned: %+v", rejected)
	}
}

package service

import (
	"errors"
	"net"
	"testing"
	"time"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func TestLegacyOrgUserCreateLDAPCheck(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	attempted := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			attempted <- struct{}{}
			_ = conn.Close()
		}
	}()
	env := newOrgUsersFileEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	org := env.createOrg("LDAP Org", 0)
	group := env.addOrgGroup(org.Id, "LDAP Team")
	AllService.LdapService = nil
	env.cfg.Ldap.Enable = true
	env.cfg.Ldap.Url = "ldap://" + ln.Addr().String()
	u := &model.User{Username: "ldap-probe", GroupId: group.Id, Status: model.COMMON_STATUS_ENABLE}
	requireNoError(t, AllService.UserService.Create(u))
	select {
	case <-attempted:
	case <-time.After(time.Second):
		t.Fatal("legacy LDAP uniqueness check was not attempted")
	}
}

func TestLegacyOrgUserCreateByGroup(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skipf("%s not configured", spec.env)
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			orgA := env.createOrg("Legacy A", 0)
			orgB := env.createOrg("Legacy B", 0)
			groupB := env.addOrgGroup(orgB.Id, "Beta Team")
			globalGroup := &model.Group{Name: "Global", OrganizationId: 0, Type: 3}
			missingOrgGroup := &model.Group{Name: "Missing", OrganizationId: 999999, Type: 3}
			disabledOrg := env.createOrg("Legacy Disabled", 0)
			disabledGroup := env.addOrgGroup(disabledOrg.Id, "Off Team")
			for _, g := range []*model.Group{globalGroup, missingOrgGroup} {
				requireNoError(t, db.Create(g).Error)
			}
			requireNoError(t, db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).Update("status", model.OrganizationStatusDisabled).Error)

			created := &model.User{
				Username: " Legacy-Member ", Email: "legacy@example.com", Nickname: "Legacy", Avatar: "ava", Remark: "note",
				Password: "legacy-pass", GroupId: groupB.Id, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: orgA.Id, OrgRole: model.OrgRoleAdmin,
			}
			if err := AllService.UserService.Create(created); err != nil {
				t.Fatalf("legacy org create: %v", err)
			}
			var stored model.User
			requireNoError(t, db.First(&stored, created.Id).Error)
			if stored.Username != "legacy-member" || stored.OrganizationId != orgB.Id || stored.OrgRole != model.OrgRoleMember || stored.Role != model.RoleSelfService || stored.GroupId != groupB.Id || stored.Email != "legacy@example.com" || stored.Nickname != "Legacy" || stored.Avatar != "ava" || stored.Remark != "note" || stored.Status != model.COMMON_STATUS_ENABLE {
				t.Fatalf("stored legacy member = %+v", stored)
			}
			if ok, _, err := utils.VerifyPassword(stored.Password, "legacy-pass"); err != nil || !ok {
				t.Fatalf("password not stored: ok=%v err=%v", ok, err)
			}

			invalid := []struct {
				name string
				user model.User
				want error
			}{
				{"zero group", model.User{Username: "bad-zero", GroupId: 0, Status: model.COMMON_STATUS_ENABLE}, ErrOrgUserGroupInvalid},
				{"missing group", model.User{Username: "bad-missing", GroupId: 999999, Status: model.COMMON_STATUS_ENABLE}, ErrOrgUserGroupInvalid},
				{"org zero group", model.User{Username: "bad-global", GroupId: globalGroup.Id, Status: model.COMMON_STATUS_ENABLE}, ErrOrgUserGroupInvalid},
				{"missing org group", model.User{Username: "bad-org", GroupId: missingOrgGroup.Id, Status: model.COMMON_STATUS_ENABLE}, ErrOrgUserGroupInvalid},
				{"disabled org group", model.User{Username: "bad-disabled", GroupId: disabledGroup.Id, Status: model.COMMON_STATUS_ENABLE}, ErrOrganizationDisabled},
				{"invalid status", model.User{Username: "bad-status", GroupId: groupB.Id, Status: 3}, ErrOrgUserStatusInvalid},
			}
			before := countAllOrgUsers(t, db)
			for _, tc := range invalid {
				u := tc.user
				if err := AllService.UserService.Create(&u); !errors.Is(err, tc.want) {
					t.Fatalf("%s error = %v, want %v", tc.name, err, tc.want)
				}
			}
			if after := countAllOrgUsers(t, db); after != before {
				t.Fatalf("rejected creates changed users %d -> %d", before, after)
			}
			seatOrg := env.createOrg("Seat Org", 1)
			seatGroup := env.addOrgGroup(seatOrg.Id, "Seat Team")
			env.createUser("seat-occupied", model.RoleSelfService, seatOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			u := &model.User{Username: "over-seat", GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE}
			if err := AllService.UserService.Create(u); !errors.Is(err, ErrOrgSeatLimitExceeded) || orgUserErrorCode(err) != EntitlementCodeQuota || env.userCount(u.Username) != 0 {
				t.Fatalf("seat create = %v code=%q", err, orgUserErrorCode(err))
			}
			requireNoError(t, db.Model(&model.Organization{}).Where("id = ?", seatOrg.Id).Update("seat_limit", 0).Error)
			env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(countAllOrgUsers(t, db))}
			requireNoError(t, env.svc.SetProfile(model.LicenseProfileSelfHosted, true))
			u = &model.User{Username: "over-quota", GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE}
			if err := AllService.UserService.Create(u); !errors.Is(err, ErrOrgUsersQuotaExceeded) || orgUserErrorCode(err) != EntitlementCodeQuota || env.userCount(u.Username) != 0 {
				t.Fatalf("quota create = %v code=%q", err, orgUserErrorCode(err))
			}
			env.cfg.License.FreeQuotas = nil

			base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
			env.now = base
			expires := base.Add(24 * time.Hour)
			env.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-48*time.Hour), expires)
			env.now = expires.Add(LicenseGracePeriod + time.Hour)
			u = &model.User{Username: "expired-member", GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE}
			if err := AllService.UserService.Create(u); !errors.Is(err, ErrOrgLicenseExpired) || orgUserErrorCode(err) != EntitlementCodeLicenseExpired || env.userCount(u.Username) != 0 {
				t.Fatalf("expired create = %v code=%q", err, orgUserErrorCode(err))
			}
			env.now = expires.Add(2 * 24 * time.Hour)
			u = &model.User{Username: "grace-member", GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE}
			if err := AllService.UserService.Create(u); err != nil || u.OrganizationId != seatOrg.Id || env.userCount(u.Username) != 1 {
				t.Fatalf("grace create = %+v err=%v", u, err)
			}
			env.now = expires.Add(LicenseGracePeriod + time.Hour)
			requireNoError(t, env.svc.SetProfile(model.LicenseProfileOff, true))
			u = &model.User{Username: "profile-off-member", GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE}
			if err := AllService.UserService.Create(u); err != nil || u.OrganizationId != seatOrg.Id || u.OrgRole != model.OrgRoleMember {
				t.Fatalf("profile off create = %+v err=%v", u, err)
			}

			requireNoError(t, env.svc.SetProfile(model.LicenseProfileSelfHosted, true))
			for _, role := range []model.Role{model.RoleAdmin, model.RoleOperator, model.RoleAuditor} {
				staff := &model.User{Username: "staff-" + string(role), Role: role, GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE, OrganizationId: seatOrg.Id, OrgRole: model.OrgRoleAdmin}
				if err := AllService.UserService.Create(staff); err != nil || staff.OrganizationId != 0 || staff.OrgRole != "" || staff.GroupId != seatGroup.Id || staff.Role != role || env.userCount(staff.Username) != 1 {
					t.Fatalf("staff %s create = %+v err=%v", role, staff, err)
				}
			}
			env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(countAllOrgUsers(t, db))}
			requireNoError(t, env.svc.SetProfile(model.LicenseProfileSelfHosted, true))
			over := &model.User{Username: "staff-over", Role: model.RoleOperator, GroupId: seatGroup.Id, Status: model.COMMON_STATUS_ENABLE}
			if err := AllService.UserService.Create(over); !IsEntitlementError(err) || orgUserErrorCode(err) != EntitlementCodeQuota || env.userCount(over.Username) != 0 {
				t.Fatalf("staff quota create = %v code=%q", err, orgUserErrorCode(err))
			}
			requireNoError(t, env.svc.SetProfile(model.LicenseProfileOff, true))

			env.cfg.App.OrganizationsEnabled = false
			offUser := &model.User{Username: "legacy-off", GroupId: 999999, Status: model.COMMON_STATUS_ENABLE, OrganizationId: seatOrg.Id, OrgRole: model.OrgRoleAdmin}
			if err := AllService.UserService.Create(offUser); err != nil || offUser.OrganizationId != 0 || offUser.OrgRole != "" || offUser.Role != model.RoleSelfService || offUser.GroupId != 999999 {
				t.Fatalf("flag off legacy create = %+v err=%v", offUser, err)
			}
			env.cfg.App.OrganizationsEnabled = true
			raceOrg := env.createOrg("Race Org", 1)
			raceGroup := env.addOrgGroup(raceOrg.Id, "Race Team")
			create := func(username string) error {
				return AllService.UserService.Create(&model.User{Username: username, GroupId: raceGroup.Id, Status: model.COMMON_STATUS_ENABLE})
			}
			runPair := func(t *testing.T, names [2]string, want error) {
				t.Helper()
				start := make(chan struct{})
				results := make(chan error, 2)
				for _, name := range names {
					name := name
					go func() { <-start; results <- create(name) }()
				}
				close(start)
				a, b := waitRaceDone(t, results, names[0]), waitRaceDone(t, results, names[1])
				if !((a == nil && errors.Is(b, want)) || (b == nil && errors.Is(a, want))) {
					t.Fatalf("race errors = %v / %v, want nil and %v", a, b, want)
				}
			}
			runPair(t, [2]string{"race-seat-1", "race-seat-2"}, ErrOrgSeatLimitExceeded)
			if seats := countOrgSeatsMust(t, db, raceOrg.Id); seats != 1 {
				t.Fatalf("seat race seats = %d, want 1", seats)
			}
			requireNoError(t, db.Model(&model.Organization{}).Where("id = ?", raceOrg.Id).Update("seat_limit", 0).Error)
			requireNoError(t, env.svc.Revoke(true))
			beforeRaceQuota := uint64(countAllOrgUsers(t, db))
			env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: beforeRaceQuota + 1}
			requireNoError(t, env.svc.SetProfile(model.LicenseProfileSelfHosted, true))
			runPair(t, [2]string{"race-quota-1", "race-quota-2"}, ErrOrgUsersQuotaExceeded)
			if users := uint64(countAllOrgUsers(t, db)); users != beforeRaceQuota+1 {
				t.Fatalf("quota race users = %d, want %d", users, beforeRaceQuota+1)
			}
		})
	}
}

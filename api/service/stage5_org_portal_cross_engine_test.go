package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func stage5CrossAuditTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, value := range []any{&model.AuditConn{}, &model.AuditFile{}} {
		if db.Migrator().HasTable(value) {
			if err := db.Migrator().DropTable(value); err != nil {
				t.Fatalf("drop audit table: %v", err)
			}
		}
	}
	if err := db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
}

func stage5SeedAuditRows(t *testing.T, db *gorm.DB, orgA, orgB *model.Organization, userA, userB *model.User) {
	t.Helper()
	for i, seed := range []struct {
		key  string
		org  uint
		user uint
	}{
		{"a", orgA.Id, userA.Id},
		{"b", orgB.Id, userB.Id},
		{"zero", 0, 0},
	} {
		guid := fmt.Sprintf("%032x", 0x5A00+i)
		if err := db.Create(&model.LoginLog{
			OrganizationId: seed.org, UserId: seed.user, Client: model.LoginLogClientWebAdmin,
			Type: model.LoginLogTypeAccount,
		}).Error; err != nil {
			t.Fatalf("seed login log %s: %v", seed.key, err)
		}
		if err := db.Create(&model.AuditConn{
			OrganizationId: seed.org, Action: model.AuditActionNew, ConnId: int64(i + 1),
			PeerId: "peer-" + seed.key, FromPeer: "from-" + seed.key,
			RegistrationGuid: &guid, Source: model.AuditSourceClient,
		}).Error; err != nil {
			t.Fatalf("seed audit conn %s: %v", seed.key, err)
		}
		if err := db.Create(&model.AuditFile{
			OrganizationId: seed.org, Path: "/" + seed.key, Info: "[]",
			PeerId: "peer-" + seed.key, RegistrationGuid: &guid, Source: model.AuditSourceClient,
		}).Error; err != nil {
			t.Fatalf("seed audit file %s: %v", seed.key, err)
		}
		if err := db.Create(&model.ServerAudit{
			OrganizationId: seed.org, Action: model.ServerAuditActionPeerDelete,
			ObjectGuid: &guid, ObjectId: "obj-" + seed.key, Result: model.ServerAuditResultSuccess,
		}).Error; err != nil {
			t.Fatalf("seed server audit %s: %v", seed.key, err)
		}
	}
}

func TestStage5OrgPortalReadsAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			stage5CrossAuditTables(t, db)
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true

			orgA := env.createOrg("Stage5 Cross Alpha", 5)
			orgB := env.createOrg("Stage5 Cross Beta", 2)
			aAdmin := env.createUser("s5-a-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			aMember := env.createUser("s5-a-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			aDisabled := env.createUser("s5-a-disabled", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
			staffInA := env.createUser("s5-staff-a", model.RoleAdmin, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			bAdmin := env.createUser("s5-b-admin", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			bMember := env.createUser("s5-b-member", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			globalAdmin := env.createUser("s5-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			env.createUser("s5-zero-member", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

			env.addOrgGroup(orgA.Id, "Stage5 A Extra")
			if err := db.Create(&model.Group{Name: "Stage5 Zero Group", OrganizationId: 0}).Error; err != nil {
				t.Fatal(err)
			}
			dgA := &model.DeviceGroup{Name: "Stage5 A Devices", OrganizationId: orgA.Id}
			dgB := &model.DeviceGroup{Name: "Stage5 B Devices", OrganizationId: orgB.Id}
			dgZero := &model.DeviceGroup{Name: "Stage5 Zero Devices", OrganizationId: 0}
			for _, dg := range []*model.DeviceGroup{dgA, dgB, dgZero} {
				if err := db.Create(dg).Error; err != nil {
					t.Fatal(err)
				}
			}
			peers := []*model.Peer{
				{Id: "s5-a-owned", Uuid: "s5-a-owned", OrganizationId: orgA.Id, UserId: aMember.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
				{Id: "s5-a-group", Uuid: "s5-a-group", OrganizationId: orgA.Id, GroupId: dgA.Id, MatchState: model.PeerMatchStateMatched},
				{Id: "s5-a-gone", Uuid: "s5-a-gone", OrganizationId: orgA.Id, UserId: aMember.Id, MatchState: model.PeerMatchStateRegistrationGone, AssignmentState: model.PeerAssignmentStateVerified},
				{Id: "s5-a-quarantine", Uuid: "s5-a-quarantine", OrganizationId: orgA.Id, GroupId: dgA.Id, MatchState: model.PeerMatchStateQuarantined},
				{Id: "s5-b-owned", Uuid: "s5-b-owned", OrganizationId: orgB.Id, UserId: bMember.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
				{Id: "s5-zero-peer", Uuid: "s5-zero-peer", UserId: globalAdmin.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
			}
			for _, peer := range peers {
				if err := db.Create(peer).Error; err != nil {
					t.Fatal(err)
				}
			}
			for _, book := range []struct {
				id     string
				userID uint
			}{
				{"s5-ab-a1", aMember.Id}, {"s5-ab-a2", aMember.Id}, {"s5-ab-a3", aDisabled.Id},
				{"s5-ab-b1", bMember.Id},
			} {
				if err := db.Create(&model.AddressBook{
					Id: book.id, UserId: book.userID, Password: "x", Hash: "y",
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			stage5SeedAuditRows(t, db, orgA, orgB, aAdmin, bAdmin)
			scopeA, err := OrgScope(orgA.Id)
			if err != nil {
				t.Fatal(err)
			}
			scopeB, err := OrgScope(orgB.Id)
			if err != nil {
				t.Fatal(err)
			}

			dashboardA, err := OrgDashboardForScope(db, scopeA)
			if err != nil {
				t.Fatalf("dashboard A: %v", err)
			}
			if *dashboardA != (OrgDashboardStats{
				OrganizationId: orgA.Id, TotalUsers: 3, EnabledUsers: 2, DisabledUsers: 1,
				TotalGroups: 3, TotalDeviceGroups: 1, TotalDevices: 2,
			}) {
				t.Fatalf("dashboard A = %+v", dashboardA)
			}
			dashboardB, err := OrgDashboardForScope(db, scopeB)
			if err != nil {
				t.Fatalf("dashboard B: %v", err)
			}
			if *dashboardB != (OrgDashboardStats{
				OrganizationId: orgB.Id, TotalUsers: 2, EnabledUsers: 2, DisabledUsers: 0,
				TotalGroups: 2, TotalDeviceGroups: 1, TotalDevices: 1,
			}) {
				t.Fatalf("dashboard B = %+v", dashboardB)
			}

			statusA, err := OrgLicenseStatusForScope(db, scopeA)
			if err != nil {
				t.Fatalf("license A: %v", err)
			}
			statusB, err := OrgLicenseStatusForScope(db, scopeB)
			if err != nil {
				t.Fatalf("license B: %v", err)
			}
			if statusA.SeatLimit != 5 || statusA.SeatsUsed != 2 ||
				statusA.Usage[model.LicenseQuotaUsers] != 3 ||
				statusA.Usage[model.LicenseQuotaManagedDevices] != 3 ||
				statusA.Usage[model.LicenseQuotaAssignments] != 1 ||
				statusA.Usage[model.LicenseQuotaAddressBookEntries] != 3 {
				t.Fatalf("license A seats/usage = %d/%d %v", statusA.SeatsUsed, statusA.SeatLimit, statusA.Usage)
			}
			if statusB.SeatLimit != 2 || statusB.SeatsUsed != 2 ||
				statusB.Usage[model.LicenseQuotaUsers] != 2 ||
				statusB.Usage[model.LicenseQuotaManagedDevices] != 1 ||
				statusB.Usage[model.LicenseQuotaAssignments] != 1 ||
				statusB.Usage[model.LicenseQuotaAddressBookEntries] != 1 {
				t.Fatalf("license B seats/usage = %d/%d %v", statusB.SeatsUsed, statusB.SeatLimit, statusB.Usage)
			}
			if _, ok := statusA.Usage[model.LicenseQuotaRelayChannels]; ok {
				t.Fatalf("license A relay_channels usage = %v", statusA.Usage)
			}
			statusRaw, err := json.Marshal(statusA)
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{
				`"artifact_hash"`, `"license_id"`, `"scope_type"`, `"scope_identifier"`,
				`"public_keys_configured"`, `"source"`, `"policy_version"`, `"revoked_at"`,
				`"imported_at"`, `"last_seen_at"`, `"relay_caps"`,
			} {
				if strings.Contains(string(statusRaw), forbidden) {
					t.Fatalf("license projection leaked %s: %s", forbidden, statusRaw)
				}
			}

			own, err := OrgUserByIdInScope(db, scopeA, aMember.Id)
			if err != nil || own == nil || own.Id != aMember.Id || own.OrganizationId != orgA.Id {
				t.Fatalf("own org user detail = %+v err=%v", own, err)
			}
			ownB, err := OrgUserByIdInScope(db, scopeB, bMember.Id)
			if err != nil || ownB == nil || ownB.Id != bMember.Id || ownB.OrganizationId != orgB.Id {
				t.Fatalf("own org B user detail = %+v err=%v", ownB, err)
			}
			for _, id := range []uint{bMember.Id, staffInA.Id, globalAdmin.Id, aAdmin.Id + 999999} {
				if got, err := OrgUserByIdInScope(db, scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
					t.Fatalf("foreign/global/org-0/missing user %d = %+v err=%v, want not found", id, got, err)
				}
			}

			groupsA, err := (&GroupService{}).ListInScope(scopeA, 1, 10, func(tx *gorm.DB) { tx.Order("name asc") })
			if err != nil || groupsA.Total != 3 || len(groupsA.Groups) != 3 {
				t.Fatalf("org A groups = %+v err=%v", groupsA, err)
			}
			for _, group := range groupsA.Groups {
				if group.OrganizationId != orgA.Id {
					t.Fatalf("org A group directory leaked %+v", group)
				}
			}
			groupsB, err := (&GroupService{}).ListInScope(scopeB, 1, 10, func(tx *gorm.DB) { tx.Order("name asc") })
			if err != nil || groupsB.Total != 2 || len(groupsB.Groups) != 2 {
				t.Fatalf("org B groups = %+v err=%v", groupsB, err)
			}
			for _, group := range groupsB.Groups {
				if group.OrganizationId != orgB.Id {
					t.Fatalf("org B group directory leaked %+v", group)
				}
			}

			loginA, err := (&LoginLogService{}).ListChecked(scopeA, 1, 10, func(tx *gorm.DB) {
				tx.Where("is_deleted = ?", model.IsDeletedNo)
			})
			if err != nil || loginA.Total != 1 || len(loginA.LoginLogs) != 1 || loginA.LoginLogs[0].OrganizationId != orgA.Id {
				t.Fatalf("org A login log list = %+v err=%v", loginA, err)
			}
			loginB, err := (&LoginLogService{}).ListChecked(scopeB, 1, 10, nil)
			if err != nil || loginB.Total != 1 || len(loginB.LoginLogs) != 1 || loginB.LoginLogs[0].OrganizationId != orgB.Id {
				t.Fatalf("org B login log list = %+v err=%v", loginB, err)
			}
			connsA, err := (&AuditService{}).AuditConnListChecked(scopeA, 1, 10, nil)
			if err != nil || connsA.Total != 1 || len(connsA.AuditConns) != 1 || connsA.AuditConns[0].OrganizationId != orgA.Id {
				t.Fatalf("org A audit conn list = %+v err=%v", connsA, err)
			}
			if history := connsA.History(); history.Total != 1 || len(history.AuditConns) != 1 {
				t.Fatalf("org A audit conn history = %+v", history)
			}
			connsB, err := (&AuditService{}).AuditConnListChecked(scopeB, 1, 10, nil)
			if err != nil || connsB.Total != 1 || len(connsB.AuditConns) != 1 || connsB.AuditConns[0].OrganizationId != orgB.Id {
				t.Fatalf("org B audit conn list = %+v err=%v", connsB, err)
			}
			filesA, err := (&AuditService{}).AuditFileListChecked(scopeA, 1, 10, nil)
			if err != nil || filesA.Total != 1 || len(filesA.AuditFiles) != 1 || filesA.AuditFiles[0].OrganizationId != orgA.Id {
				t.Fatalf("org A audit file list = %+v err=%v", filesA, err)
			}
			filesB, err := (&AuditService{}).AuditFileListChecked(scopeB, 1, 10, nil)
			if err != nil || filesB.Total != 1 || len(filesB.AuditFiles) != 1 || filesB.AuditFiles[0].OrganizationId != orgB.Id {
				t.Fatalf("org B audit file list = %+v err=%v", filesB, err)
			}
			serversA, err := (&ServerAuditService{}).ListChecked(scopeA, 1, 10, ServerAuditFilter{})
			if err != nil || serversA.Total != 1 || len(serversA.ServerAudits) != 1 || serversA.ServerAudits[0].OrganizationId != orgA.Id {
				t.Fatalf("org A server audit list = %+v err=%v", serversA, err)
			}
			serversB, err := (&ServerAuditService{}).ListChecked(scopeB, 1, 10, ServerAuditFilter{})
			if err != nil || serversB.Total != 1 || len(serversB.ServerAudits) != 1 || serversB.ServerAudits[0].OrganizationId != orgB.Id {
				t.Fatalf("org B server audit list = %+v err=%v", serversB, err)
			}
		})
	}
}

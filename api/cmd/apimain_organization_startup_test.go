package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestOrganizationStartupNormalizesLegacyGlobalStaff(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			mustNoError(t, DatabaseAutoUpdate())

			var defaultOrg model.Organization
			mustNoError(t, db.Order("id asc").First(&defaultOrg).Error)
			groupFor := func(orgID uint) uint {
				t.Helper()
				id, err := service.DefaultGroupIdFor(db, orgID)
				mustNoError(t, err)
				return id
			}
			defaultGroup := groupFor(defaultOrg.Id)
			disabledOrg := &model.Organization{Name: "Secret Disabled Org"}
			_, err := service.CreateOrganization(db, disabledOrg)
			mustNoError(t, err)
			disabledGroup := groupFor(disabledOrg.Id)
			mustNoError(t, db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
				Update("status", model.OrganizationStatusDisabled).Error)
			deletedOrg := &model.Organization{Name: "Secret Deleted Org"}
			_, err = service.CreateOrganization(db, deletedOrg)
			mustNoError(t, err)
			deletedGroup := groupFor(deletedOrg.Id)
			mustNoError(t, db.Delete(&model.Organization{}, deletedOrg.Id).Error)

			staff := []model.User{
				{Username: "secret-legacy-admin-deleted", Role: model.RoleAdmin, OrganizationId: deletedOrg.Id, OrgRole: model.OrgRoleAdmin, GroupId: deletedGroup, Status: model.COMMON_STATUS_ENABLE},
				{Username: "secret-legacy-operator-enabled", Role: model.RoleOperator, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleOperator, GroupId: defaultGroup, Status: model.COMMON_STATUS_ENABLE},
				{Username: "secret-legacy-auditor-disabled", Role: model.RoleAuditor, OrganizationId: disabledOrg.Id, OrgRole: model.OrgRoleAuditor, GroupId: disabledGroup, Status: model.COMMON_STATUS_ENABLE},
				{Username: "secret-legacy-admin-stale", Role: model.RoleAdmin, OrganizationId: 0, OrgRole: model.OrgRoleAdmin, GroupId: defaultGroup, Status: model.COMMON_STATUS_ENABLE},
				{Username: "secret-legacy-operator-org-only", Role: model.RoleOperator, OrganizationId: defaultOrg.Id, OrgRole: "", GroupId: defaultGroup, Status: model.COMMON_STATUS_ENABLE},
			}
			for i := range staff {
				mustNoError(t, db.Create(&staff[i]).Error)
			}
			member := model.User{Username: "secret-legacy-member", Role: model.RoleSelfService, OrganizationId: disabledOrg.Id, OrgRole: model.OrgRoleAdmin, GroupId: disabledGroup, Status: model.COMMON_STATUS_ENABLE}
			mustNoError(t, db.Create(&member).Error)

			var logBuf bytes.Buffer
			previousLogger := global.Logger
			global.Logger = slog.New(slog.NewTextHandler(&logBuf, nil))
			t.Cleanup(func() { global.Logger = previousLogger })
			withOrganizationsFlag(t, true)
			mustNoError(t, DatabaseAutoUpdate())
			logged := logBuf.String()
			if !strings.Contains(logged, "normalized legacy global staff accounts") ||
				!strings.Contains(logged, fmt.Sprintf("count=%d", len(staff))) ||
				strings.Contains(strings.ToLower(logged), "secret") {
				t.Fatalf("startup normalization log invalid: %q", logged)
			}
			for _, seeded := range staff {
				got := readUserByID(t, db, seeded.Id)
				if got.OrganizationId != 0 || got.OrgRole != "" || got.GroupId != seeded.GroupId {
					t.Fatalf("normalized %s = org %d role %q group %d, want 0/''/%d",
						seeded.Username, got.OrganizationId, got.OrgRole, got.GroupId, seeded.GroupId)
				}
			}
			gotMember := readUserByID(t, db, member.Id)
			if gotMember.OrganizationId != member.OrganizationId || gotMember.OrgRole != member.OrgRole || gotMember.GroupId != member.GroupId {
				t.Fatalf("member changed = org %d role %q group %d", gotMember.OrganizationId, gotMember.OrgRole, gotMember.GroupId)
			}

			logBuf.Reset()
			mustNoError(t, DatabaseAutoUpdate())
			if strings.Contains(logBuf.String(), "normalized legacy global staff accounts") {
				t.Fatalf("second startup logged normalization again: %q", logBuf.String())
			}
		})
	}
}

func TestOrganizationStartupFlagOffPreservesLegacyGlobalStaff(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			mustNoError(t, DatabaseAutoUpdate())
			var defaultOrg model.Organization
			mustNoError(t, db.Order("id asc").First(&defaultOrg).Error)
			legacy := model.User{
				Username: "secret-flagoff-legacy-admin", Role: model.RoleAdmin,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleAdmin,
				GroupId: 777, Status: model.COMMON_STATUS_ENABLE,
			}
			mustNoError(t, db.Create(&legacy).Error)
			check := func(label string) {
				got := readUserByID(t, db, legacy.Id)
				if got.OrganizationId != legacy.OrganizationId || got.OrgRole != legacy.OrgRole || got.GroupId != legacy.GroupId {
					t.Fatalf("%s changed legacy global staff: org %d role %q group %d",
						label, got.OrganizationId, got.OrgRole, got.GroupId)
				}
			}
			mustNoError(t, DatabaseAutoUpdate())
			check("flag-off startup")
			mustNoError(t, service.BackfillOrganizationDataV314(db))
			check("flag-off v314 backfill")
		})
	}
}

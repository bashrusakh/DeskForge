package api

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestOauthCallbackRendersExpectedBoundedErrors(t *testing.T) {
	userinfo := func(sub string, verified bool) map[string]any {
		return map[string]any{
			"sub": sub, "preferred_username": "oauth-" + sub,
			"email": sub + "@example.com", "email_verified": verified, "name": "OAuth " + sub,
		}
	}
	createOrg := func(t *testing.T, fixture *oauthCallbackFixture, status int, seatLimit int) *model.Organization {
		t.Helper()
		org := &model.Organization{Name: "Default Org", Status: model.OrganizationStatusEnabled, SeatLimit: seatLimit}
		if err := fixture.db.Create(org).Error; err != nil {
			t.Fatal(err)
		}
		if status != model.OrganizationStatusEnabled {
			if err := fixture.db.Model(org).Update("status", status).Error; err != nil {
				t.Fatal(err)
			}
			org.Status = status
		}
		return org
	}
	cases := []struct {
		name      string
		userinfo  map[string]any
		setup     func(t *testing.T, fixture *oauthCallbackFixture)
		wantBody  string
		forbidden string
	}{
		{
			name:     "seat limit",
			userinfo: userinfo("seat", false),
			setup: func(t *testing.T, fixture *oauthCallbackFixture) {
				org := createOrg(t, fixture, model.OrganizationStatusEnabled, 1)
				if err := fixture.db.Create(&model.User{
					Username: "seat-existing", Role: model.RoleSelfService, OrganizationId: org.Id,
					OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
				}).Error; err != nil {
					t.Fatal(err)
				}
			},
			wantBody: service.ErrOrgSeatLimitExceeded.Error(),
		},
		{
			name:     "organization disabled",
			userinfo: userinfo("disabled", false),
			setup: func(t *testing.T, fixture *oauthCallbackFixture) {
				createOrg(t, fixture, model.OrganizationStatusDisabled, 0)
			},
			wantBody: service.ErrOrganizationDisabled.Error(),
		},
		{
			name:     "username exists",
			userinfo: userinfo("duplicate", false),
			setup: func(t *testing.T, fixture *oauthCallbackFixture) {
				org := createOrg(t, fixture, model.OrganizationStatusEnabled, 0)
				if err := fixture.db.Create(&model.Group{
					Name: "Default", OrganizationId: org.Id, Type: model.GroupTypeDefault,
				}).Error; err != nil {
					t.Fatal(err)
				}
				const callbackName = "test:controller_oauth_duplicate_username"
				if err := fixture.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
					if _, ok := tx.Statement.Dest.(*model.User); ok {
						_ = tx.AddError(gorm.ErrDuplicatedKey)
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = fixture.db.Callback().Create().Remove(callbackName) })
			},
			wantBody: service.ErrOrgUserUsernameExists.Error(),
		},
		{
			name:     "LDAP local account conflict",
			userinfo: userinfo("ldap-conflict", true),
			setup: func(t *testing.T, fixture *oauthCallbackFixture) {
				const callbackName = "test:controller_oauth_ldap_conflict"
				if err := fixture.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
					if _, ok := tx.Statement.Dest.(*[]model.User); ok {
						_ = tx.AddError(fmt.Errorf("injected internal conflict: %w", service.ErrLdapLocalAccountConflict))
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = fixture.db.Callback().Query().Remove(callbackName) })
			},
			wantBody:  service.ErrLdapLocalAccountConflict.Error(),
			forbidden: "injected internal conflict",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newOauthCallbackFixture(t, true, tc.userinfo)
			tc.setup(t, fixture)
			body := fixture.callbackBody(t)
			if body != tc.wantBody {
				t.Fatalf("callback body = %q, want %q", body, tc.wantBody)
			}
			if tc.forbidden != "" && strings.Contains(body, tc.forbidden) {
				t.Fatalf("callback body leaked internal detail %q: %q", tc.forbidden, body)
			}
			var users int64
			if err := fixture.db.Model(&model.User{}).Count(&users).Error; err != nil {
				t.Fatal(err)
			}
			if tc.name != "seat limit" && users != 0 {
				t.Fatalf("rejected callback %s created %d users", tc.name, users)
			}
			var thirds int64
			if err := fixture.db.Model(&model.UserThird{}).Count(&thirds).Error; err != nil {
				t.Fatal(err)
			}
			if thirds != 0 {
				t.Fatalf("rejected callback %s created %d UserThird rows", tc.name, thirds)
			}
		})
	}
}

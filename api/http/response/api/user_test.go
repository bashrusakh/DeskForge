package api

import (
	"testing"

	"rustdesk-server/api/model"
)

// TestUserPayloadIsAdminProjectsOnlyTheAdminRole pins the native client's
// compatibility field: the stored role is the source and is_admin is always
// present, true only for the administrator role.
func TestUserPayloadIsAdminProjectsOnlyTheAdminRole(t *testing.T) {
	for _, tc := range []struct {
		name string
		role model.Role
		want bool
	}{
		{"admin", model.RoleAdmin, true},
		{"operator", model.RoleOperator, false},
		{"auditor", model.RoleAuditor, false},
		{"self-service", model.RoleSelfService, false},
		{"empty", model.Role(""), false},
		{"unknown", model.Role("owner"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := (&UserPayload{}).FromUser(&model.User{Username: "user", Role: tc.role})
			if payload.IsAdmin == nil {
				t.Fatal("is_admin is nil; the native client expects the field")
			}
			if *payload.IsAdmin != tc.want {
				t.Fatalf("is_admin = %t for role %q, want %t", *payload.IsAdmin, tc.role, tc.want)
			}
		})
	}
}

package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

func promotionLoadUser(t *testing.T, env *orgUsersServiceEnv, id uint) model.User {
	t.Helper()
	var stored model.User
	if err := env.db.First(&stored, id).Error; err != nil {
		t.Fatalf("reload user %d: %v", id, err)
	}
	return stored
}

func promotionEligibleCount(t *testing.T, env *orgUsersServiceEnv, orgID uint, key *string) int64 {
	t.Helper()
	if key == nil {
		t.Fatal("expected canonical email key")
	}
	var count int64
	if err := env.db.Model(&model.User{}).
		Where("organization_id = ? AND email_key = ? AND email_link_eligible = ?", orgID, *key, true).
		Count(&count).Error; err != nil {
		t.Fatalf("count eligible email rows: %v", err)
	}
	return count
}

func promotionRequireMemberUnchanged(t *testing.T, env *orgUsersServiceEnv, before model.User) {
	t.Helper()
	stored := promotionLoadUser(t, env, before.Id)
	keysEqual := (stored.EmailKey == nil) == (before.EmailKey == nil) &&
		(stored.EmailKey == nil || *stored.EmailKey == *before.EmailKey)
	if stored.Role != before.Role || stored.OrganizationId != before.OrganizationId || stored.OrgRole != before.OrgRole ||
		stored.Email != before.Email || stored.EmailLinkEligible != before.EmailLinkEligible ||
		!keysEqual || stored.Username != before.Username {
		t.Fatalf("rejected promotion changed member: role=%s organization_id=%d org_role=%q email=%q eligible=%v email_key=%v username=%q; want role=%s organization_id=%d org_role=%q email=%q eligible=%v email_key=%v username=%q",
			stored.Role, stored.OrganizationId, stored.OrgRole, stored.Email, stored.EmailLinkEligible, stored.EmailKey, stored.Username,
			before.Role, before.OrganizationId, before.OrgRole, before.Email, before.EmailLinkEligible, before.EmailKey, before.Username)
	}
}

func TestOrganizationRolePromotionRejectsEligibleEmailCollisionInGlobalOrgAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			actor := env.createUser("promo-collision-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

			const sharedEmail = "promotion-shared@example.com"
			key := CanonicalIdentityKey(sharedEmail)
			if key == nil {
				t.Fatal("canonical key for shared email is nil")
			}
			globalStaff := &model.User{
				Username: "promo-collision-staff", Email: sharedEmail,
				Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE,
			}
			if err := AllService.UserService.CreateAdmin(globalStaff); err != nil {
				t.Fatalf("create existing global staff: %v", err)
			}

			for _, role := range []model.Role{model.RoleOperator, model.RoleAuditor, model.RoleAdmin} {
				role := role
				t.Run(string(role)+" via UpdateAdmin", func(t *testing.T) {
					org := env.createOrg("Promotion Collision Org "+string(role), 0)
					member, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
						Username: "promo-collision-member-" + string(role),
						Email:    sharedEmail,
					})
					if err != nil {
						t.Fatalf("create org member: %v", err)
					}
					before := promotionLoadUser(t, env, member.Id)
					err = AllService.UserService.UpdateAdmin(&model.User{
						IdModel: member.IdModel,
						Role:    role,
					}, nil, nil, nil)
					if !errors.Is(err, ErrOrgUserEmailExists) {
						eligible := promotionEligibleCount(t, env, 0, key)
						nickname := "collision follow-up"
						followErr := AllService.UserService.UpdateAdmin(&model.User{IdModel: globalStaff.IdModel}, nil, &nickname, nil)
						t.Fatalf("promotion to %s error = %v, want %q; eligible rows in org 0 with key = %d; follow-up nickname UpdateAdmin error = %v",
							role, err, ErrOrgUserEmailExists, eligible, followErr)
					}
					promotionRequireMemberUnchanged(t, env, before)
					if got := promotionEligibleCount(t, env, 0, key); got != 1 {
						t.Fatalf("eligible rows in org 0 with key = %d, want 1", got)
					}
				})
			}

			if t.Failed() {
				return
			}
			nickname := "Global Staff Renamed"
			if err := AllService.UserService.UpdateAdmin(&model.User{IdModel: globalStaff.IdModel}, nil, &nickname, nil); err != nil {
				t.Fatalf("nickname-only UpdateAdmin on existing global staff: %v", err)
			}
			if stored := promotionLoadUser(t, env, globalStaff.Id); stored.Nickname != nickname || stored.OrganizationId != 0 {
				t.Fatalf("global staff after nickname update = %+v", stored)
			}
		})
	}
}

func TestOrganizationRolePromotionAllowsUniqueEligibleEmailAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			org := env.createOrg("Promotion Unique Org", 0)
			actor := env.createUser("promo-unique-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

			existing := &model.User{
				Username: "promo-unique-staff", Email: "promo-existing@example.com",
				Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE,
			}
			if err := AllService.UserService.CreateAdmin(existing); err != nil {
				t.Fatalf("create existing global staff: %v", err)
			}
			const email = "promotion-unique@example.com"
			key := CanonicalIdentityKey(email)
			if key == nil {
				t.Fatal("canonical key for unique email is nil")
			}
			member, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
				Username: "promo-unique-member", Email: email,
			})
			if err != nil {
				t.Fatalf("create org member: %v", err)
			}
			if err := AllService.UserService.UpdateAdmin(&model.User{
				IdModel: member.IdModel,
				Role:    model.RoleOperator,
			}, nil, nil, nil); err != nil {
				t.Fatalf("promote member with unique email: %v", err)
			}
			stored := promotionLoadUser(t, env, member.Id)
			if stored.Role != model.RoleOperator || stored.OrganizationId != 0 || stored.OrgRole != "" ||
				stored.Email != email || !stored.EmailLinkEligible || stored.EmailKey == nil || *stored.EmailKey != *key {
				t.Fatalf("promoted member = role=%s organization_id=%d org_role=%q email=%q eligible=%v email_key=%v",
					stored.Role, stored.OrganizationId, stored.OrgRole, stored.Email, stored.EmailLinkEligible, stored.EmailKey)
			}
			if got := promotionEligibleCount(t, env, 0, key); got != 1 {
				t.Fatalf("eligible rows in org 0 with promoted email = %d, want 1", got)
			}
			nickname := "Promoted Renamed"
			if err := AllService.UserService.UpdateAdmin(&model.User{IdModel: member.IdModel}, nil, &nickname, nil); err != nil {
				t.Fatalf("nickname-only UpdateAdmin after promotion: %v", err)
			}
			stored = promotionLoadUser(t, env, member.Id)
			if stored.Nickname != nickname || stored.Role != model.RoleOperator || stored.OrganizationId != 0 {
				t.Fatalf("promoted member after nickname update = %+v", stored)
			}
		})
	}
}

func TestOrganizationRolePromotionEligibleEmailAcrossOrganizationsAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			orgA := env.createOrg("Promotion Across Org A", 0)
			orgB := env.createOrg("Promotion Across Org B", 0)
			actor := env.createUser("promo-across-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

			const sharedEmail = "promotion-across@example.com"
			key := CanonicalIdentityKey(sharedEmail)
			if key == nil {
				t.Fatal("canonical key for shared email is nil")
			}
			memberA, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{
				Username: "promo-across-a", Email: sharedEmail,
			})
			if err != nil {
				t.Fatalf("create org A member: %v", err)
			}
			memberB, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(orgB.Id), OrgUserCreateInput{
				Username: "promo-across-b", Email: sharedEmail,
			})
			if err != nil {
				t.Fatalf("create org B member with same email: %v", err)
			}
			for _, member := range []*model.User{memberA, memberB} {
				stored := promotionLoadUser(t, env, member.Id)
				if stored.EmailKey == nil || *stored.EmailKey != *key || !stored.EmailLinkEligible {
					t.Fatalf("org member %d email identity = %+v", member.Id, stored)
				}
			}

			if err := AllService.UserService.UpdateAdmin(&model.User{
				IdModel: memberA.IdModel,
				Role:    model.RoleOperator,
			}, nil, nil, nil); err != nil {
				t.Fatalf("promote org A member into empty global org: %v", err)
			}
			storedA := promotionLoadUser(t, env, memberA.Id)
			if storedA.Role != model.RoleOperator || storedA.OrganizationId != 0 || storedA.OrgRole != "" ||
				storedA.EmailKey == nil || *storedA.EmailKey != *key || !storedA.EmailLinkEligible {
				t.Fatalf("promoted org A member = %+v", storedA)
			}

			beforeB := promotionLoadUser(t, env, memberB.Id)
			err = AllService.UserService.UpdateAdmin(&model.User{
				IdModel: memberB.IdModel,
				Role:    model.RoleOperator,
			}, nil, nil, nil)
			if !errors.Is(err, ErrOrgUserEmailExists) {
				t.Fatalf("promote org B member error = %v, want %q; eligible rows in org 0 = %d",
					err, ErrOrgUserEmailExists, promotionEligibleCount(t, env, 0, key))
			}
			promotionRequireMemberUnchanged(t, env, beforeB)
			if got := promotionEligibleCount(t, env, 0, key); got != 1 {
				t.Fatalf("eligible rows in org 0 with key = %d, want 1", got)
			}
		})
	}
}

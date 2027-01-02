package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func org0RaceUser(t *testing.T, env *orgUsersServiceEnv, username string, role model.Role, email string) *model.User {
	t.Helper()
	user := &model.User{Username: username, Role: role, Status: model.COMMON_STATUS_ENABLE, Email: email,
		UsernameKey: CanonicalIdentityKey(username), EmailKey: CanonicalIdentityKey(email), EmailLinkEligible: email != ""}
	if err := env.db.Create(user).Error; err != nil {
		t.Fatalf("create org-0 race user %q: %v", username, err)
	}
	return user
}

func TestStage6Org0EligibleEmailPromotionRacesAcrossEngines(t *testing.T) {
	pairs := []struct {
		name                  string
		firstRole, secondRole model.Role
	}{
		{"operator-auditor", model.RoleOperator, model.RoleAuditor},
		{"admin-operator", model.RoleAdmin, model.RoleOperator},
	}
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			actor := env.createUser("s781-promo-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			for _, pair := range pairs {
				pair := pair
				t.Run(pair.name, func(t *testing.T) {
					orgA := env.createOrg("S781 Promo "+pair.name+" A", 0)
					orgB := env.createOrg("S781 Promo "+pair.name+" B", 0)
					emailA := fmt.Sprintf("s781-%s@Example.com", pair.name)
					emailB := fmt.Sprintf("s781-%s@example.com", pair.name)
					key, keyB := CanonicalIdentityKey(emailA), CanonicalIdentityKey(emailB)
					if key == nil || keyB == nil || *key != *keyB {
						t.Fatalf("canonical emails %q / %q did not match", emailA, emailB)
					}
					first, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{
						Username: "s781-" + pair.name + "-a", Email: emailA,
					})
					if err != nil {
						t.Fatalf("create first org member: %v", err)
					}
					second, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgB.Id), OrgUserCreateInput{
						Username: "s781-" + pair.name + "-b", Email: emailB,
					})
					if err != nil {
						t.Fatalf("create second org member: %v", err)
					}
					beforeFirst, beforeSecond := promotionLoadUser(t, env, first.Id), promotionLoadUser(t, env, second.Id)
					errs := runStage6Race(t, 15*time.Second,
						func() error {
							return AllService.UserService.UpdateAdmin(&model.User{IdModel: first.IdModel, Role: pair.firstRole}, nil, nil, nil)
						},
						func() error {
							return AllService.UserService.UpdateAdmin(&model.User{IdModel: second.IdModel, Role: pair.secondRole}, nil, nil, nil)
						},
					)
					winnerIndex := -1
					for i, err := range errs {
						if err == nil {
							if winnerIndex != -1 {
								t.Fatalf("both promotions succeeded: %v", errs)
							}
							winnerIndex = i
						} else if !errors.Is(err, ErrOrgUserEmailExists) {
							t.Fatalf("promotion %d error = %v, want %q (all errors: %v)", i, err, ErrOrgUserEmailExists, errs)
						}
					}
					if winnerIndex == -1 {
						t.Fatalf("both promotions were rejected: %v", errs)
					}
					winner, winnerRole, beforeLoser := first, pair.firstRole, beforeSecond
					if winnerIndex == 1 {
						winner, winnerRole, beforeLoser = second, pair.secondRole, beforeFirst
					}
					promotionRequireMemberUnchanged(t, env, beforeLoser)
					stored := promotionLoadUser(t, env, winner.Id)
					if stored.Role != winnerRole || stored.OrganizationId != 0 || stored.OrgRole != "" ||
						!stored.EmailLinkEligible || stored.EmailKey == nil || *stored.EmailKey != *key {
						t.Fatalf("winner role=%s organization_id=%d org_role=%q eligible=%v email_key=%v, want role=%s org 0 with key %q",
							stored.Role, stored.OrganizationId, stored.OrgRole, stored.EmailLinkEligible, stored.EmailKey, winnerRole, *key)
					}
					if got := promotionEligibleCount(t, env, 0, key); got != 1 {
						t.Fatalf("eligible rows in org 0 with key = %d, want 1", got)
					}
					nickname := "Winner " + pair.name
					if err := AllService.UserService.UpdateAdmin(&model.User{IdModel: winner.IdModel}, nil, &nickname, nil); err != nil {
						t.Fatalf("nickname update on winner: %v", err)
					}
					updated := promotionLoadUser(t, env, winner.Id)
					if updated.Nickname != nickname || updated.Role != winnerRole || updated.OrganizationId != 0 {
						t.Fatalf("winner after nickname update = %+v", updated)
					}
				})
			}
		})
	}
}

func runQueuedOrg0Claim(t *testing.T, env *orgUsersServiceEnv, holder *model.User, email string, key *string, run func() error) error {
	t.Helper()
	lockHeld, release := make(chan struct{}), make(chan struct{})
	holderResult := make(chan error, 1)
	go func() {
		holderResult <- env.db.Transaction(func(tx *gorm.DB) error {
			if err := LockMutationGuardGlobal(tx); err != nil {
				return err
			}
			if err := tx.Model(&model.User{}).Where("id = ?", holder.Id).Updates(map[string]any{
				"email": email, "email_link_eligible": true, "email_key": *key,
			}).Error; err != nil {
				return err
			}
			close(lockHeld)
			<-release
			return nil
		})
	}()
	<-lockHeld
	result := make(chan error, 1)
	go func() { result <- run() }()
	time.Sleep(200 * time.Millisecond)
	var earlyErr error
	early := false
	select {
	case earlyErr = <-result:
		early = true
	default:
	}
	close(release)
	holderErr := <-holderResult
	if holderErr != nil || early {
		t.Fatalf("queued org-0 write failed: holder=%v early=%t early_error=%v", holderErr, early, earlyErr)
	}
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("queued org-0 eligible-email write did not resume after guard release")
		return nil
	}
}

func requireQueuedOrg0EmailRejected(t *testing.T, env *orgUsersServiceEnv, err error, key *string) {
	t.Helper()
	if !errors.Is(err, ErrOrgUserEmailExists) {
		t.Fatalf("queued org-0 eligible-email write error = %v, want %q", err, ErrOrgUserEmailExists)
	}
	if got := promotionEligibleCount(t, env, 0, key); got != 1 {
		t.Fatalf("eligible rows in org 0 after queued write = %d, want 1", got)
	}
}

func TestOrg0EligibleEmailWritesFlagOffDoNotRequireGuard(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	if err := env.db.Where("name = ?", model.MutationGuardGlobal).Delete(&model.MutationGuard{}).Error; err != nil {
		t.Fatalf("delete global guard row: %v", err)
	}
	user := &model.User{Username: "s781-flagoff-admin", Email: "s781-flagoff@example.com", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE}
	if err := AllService.UserService.CreateAdmin(user); err != nil {
		t.Fatalf("flag-off CreateAdmin required the global guard: %v", err)
	}
	nickname := "Flag Off Updated"
	if err := AllService.UserService.UpdateAdmin(&model.User{IdModel: user.IdModel}, nil, &nickname, nil); err != nil {
		t.Fatalf("flag-off org-0 UpdateAdmin required the global guard: %v", err)
	}
	if stored := promotionLoadUser(t, env, user.Id); stored.Nickname != nickname || stored.Email != "s781-flagoff@example.com" {
		t.Fatalf("flag-off updated user = %+v", stored)
	}
}

func TestStage6Org0EligibleEmailWritersQueueOnGlobalGuardAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			actor := env.createUser("s781-queue-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			org := env.createOrg("S781 Queue Org", 0)

			t.Run("promotion", func(t *testing.T) {
				email := "s781-queue-promotion@example.com"
				key := CanonicalIdentityKey(email)
				holder := org0RaceUser(t, env, "s781-queue-promotion-holder", model.RoleOperator, "")
				member, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
					Username: "s781-queue-promotion-member", Email: email,
				})
				if err != nil {
					t.Fatalf("create promotion member: %v", err)
				}
				before := promotionLoadUser(t, env, member.Id)
				err = runQueuedOrg0Claim(t, env, holder, email, key, func() error {
					return AllService.UserService.UpdateAdmin(&model.User{IdModel: member.IdModel, Role: model.RoleOperator}, nil, nil, nil)
				})
				requireQueuedOrg0EmailRejected(t, env, err, key)
				promotionRequireMemberUnchanged(t, env, before)
			})

			t.Run("create admin", func(t *testing.T) {
				email := "s781-queue-create@example.com"
				key := CanonicalIdentityKey(email)
				holder := org0RaceUser(t, env, "s781-queue-create-holder", model.RoleOperator, "")
				const username = "s781-queue-created"
				err := runQueuedOrg0Claim(t, env, holder, email, key, func() error {
					return AllService.UserService.CreateAdmin(&model.User{Username: username, Email: email, Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE})
				})
				requireQueuedOrg0EmailRejected(t, env, err, key)
				if got := env.userCount(username); got != 0 {
					t.Fatalf("rejected CreateAdmin wrote %d rows", got)
				}
			})

			t.Run("org-0 update admin", func(t *testing.T) {
				email := "s781-queue-update@example.com"
				key := CanonicalIdentityKey(email)
				holder := org0RaceUser(t, env, "s781-queue-update-holder", model.RoleOperator, "")
				target := org0RaceUser(t, env, "s781-queue-update-target", model.RoleOperator, "s781-queue-update-other@example.com")
				before := promotionLoadUser(t, env, target.Id)
				err := runQueuedOrg0Claim(t, env, holder, email, key, func() error {
					return AllService.UserService.UpdateAdmin(&model.User{IdModel: target.IdModel}, strPtr(email), nil, nil)
				})
				requireQueuedOrg0EmailRejected(t, env, err, key)
				promotionRequireMemberUnchanged(t, env, before)
			})

			t.Run("org-0 ldap profile", func(t *testing.T) {
				email := "s781-queue-ldap@example.com"
				key := CanonicalIdentityKey(email)
				holder := org0RaceUser(t, env, "s781-queue-ldap-holder", model.RoleOperator, "")
				target := org0RaceUser(t, env, "s781-queue-ldap-target", model.RoleOperator, "s781-queue-ldap-other@example.com")
				before := promotionLoadUser(t, env, target.Id)
				err := runQueuedOrg0Claim(t, env, holder, email, key, func() error {
					return AllService.UserService.UpdateLdapProfile(target.Id, target.Username, email, "After LDAP")
				})
				requireQueuedOrg0EmailRejected(t, env, err, key)
				promotionRequireMemberUnchanged(t, env, before)
				if stored := promotionLoadUser(t, env, target.Id); stored.Nickname != before.Nickname {
					t.Fatalf("rejected UpdateLdapProfile changed nickname from %q to %q", before.Nickname, stored.Nickname)
				}
			})
		})
	}
}

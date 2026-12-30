package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestOAuthLdapCandidateDeletedDuringResolveDoesNotCreateAccount(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=alice-deleted,dc=example,dc=com", uid: "alice-deleted", mail: "alice-deleted@example.com",
		givenName: "Alice", sn: "Deleted",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	candidate := env.createUser("alice-deleted", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, candidate, "alice-deleted@example.com", "Before")
	const callbackName = "test:oauth_ldap_candidate_deleted_after_validation"
	var deleted bool
	if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table != "organizations" || deleted {
			return
		}
		deleted = true
		if err := env.db.Where("id = ?", candidate.Id).Delete(&model.User{}).Error; err != nil {
			t.Errorf("delete candidate: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	beforeSeats := countOrgSeatsMust(t, env.db, defaultOrg.Id)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
		OpenId: "open-ldap-deleted", Username: "oauth-deleted", Email: "Alice-Deleted@Example.com",
		Name: "OAuth Deleted", VerifiedEmail: true,
	}, "github")
	if !deleted {
		t.Fatal("test deletion hook did not run during resolution")
	}
	if !errors.Is(err, ErrOauthEmailLinkRejected) || linked != nil {
		t.Fatalf("deleted LDAP candidate err=%v user=%+v, want ErrOauthEmailLinkRejected", err, linked)
	}
	if env.userCount("alice-deleted") != 0 {
		t.Fatal("deleted LDAP candidate was recreated as a new account")
	}
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers-1 || afterThirds != beforeThirds ||
		countOrgSeatsMust(t, env.db, defaultOrg.Id) != beforeSeats-1 {
		t.Fatalf("deleted LDAP candidate counts users=%d->%d thirds=%d->%d seats=%d",
			beforeUsers, afterUsers, beforeThirds, afterThirds, countOrgSeatsMust(t, env.db, defaultOrg.Id))
	}
}

func TestOauthEmailLinkRejectsCandidateDeletedAfterResolveRefresh(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=alice-after,dc=example,dc=com", uid: "alice-after", mail: "alice-after@example.com",
		givenName: "Alice", sn: "After",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	candidate := env.createUser("alice-after", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, candidate, "stale-after@example.com", "Before")
	directoryUser, err := AllService.LdapService.GetUserInfoByEmailLdap("alice-after@example.com")
	if err != nil {
		t.Fatalf("load LDAP directory user: %v", err)
	}
	target, err := (&UserService{}).resolveOauthEmailTarget(env.db, directoryUser, "alice-after@example.com")
	if err != nil || target == nil || target.Id != candidate.Id {
		t.Fatalf("resolve LDAP candidate err=%v target=%+v want %d", err, target, candidate.Id)
	}
	if err := env.db.Where("id = ?", candidate.Id).Delete(&model.User{}).Error; err != nil {
		t.Fatal(err)
	}
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	linked, err := (&UserService{}).linkOauthEmailTarget(
		&model.OauthUser{OpenId: "open-ldap-deleted-after", Username: "oauth-after", Email: "Alice-After@Example.com", VerifiedEmail: true},
		"github", "github", "alice-after@example.com", directoryUser, target,
	)
	if linked != nil || !errors.Is(err, ErrOauthEmailLinkRejected) {
		t.Fatalf("link after candidate deletion err=%v user=%+v, want ErrOauthEmailLinkRejected", err, linked)
	}
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers || afterThirds != beforeThirds ||
		countOrgSeatsMust(t, env.db, defaultOrg.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-ldap-deleted-after") != 0 {
		t.Fatal("link after candidate deletion created a user, seat or UserThird")
	}
}

func TestOauthEmailLinkRechecksLdapUsernamePredicateOnLockedCandidate(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice-recheck@example.com",
		givenName: "Alice", sn: "Recheck",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	candidate := env.createUser("local-before", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, candidate, "alice-recheck@example.com", "Local Before")
	directoryUser, err := AllService.LdapService.GetUserInfoByEmailLdap("alice-recheck@example.com")
	if err != nil {
		t.Fatalf("load LDAP directory user: %v", err)
	}
	target, err := (&UserService{}).resolveOauthEmailTarget(env.db, directoryUser, "alice-recheck@example.com")
	if err != nil || target == nil || target.Id != candidate.Id || target.Nickname != "Local Before" {
		t.Fatalf("resolve email-only candidate err=%v target=%+v want %d unchanged", err, target, candidate.Id)
	}
	if err := env.db.Model(&model.User{}).Where("id = ?", candidate.Id).Updates(map[string]any{
		"username": "Alice", "password": "local-password-hash",
	}).Error; err != nil {
		t.Fatal(err)
	}
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	linked, err := (&UserService{}).linkOauthEmailTarget(
		&model.OauthUser{OpenId: "open-ldap-recheck-pw", Username: "oauth-recheck", Email: "Alice-Recheck@Example.com", VerifiedEmail: true},
		"github", "github", "alice-recheck@example.com", directoryUser, target,
	)
	if linked != nil || !errors.Is(err, ErrLdapLocalAccountConflict) {
		t.Fatalf("link after candidate became LDAP-mapped err=%v user=%+v, want ErrLdapLocalAccountConflict", err, linked)
	}
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers || afterThirds != beforeThirds ||
		orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-ldap-recheck-pw") != 0 {
		t.Fatal("LDAP-mapped password conflict link wrote UserThird or changed users")
	}
}

func TestOauthEmailLinkAllowsPasswordOnEmailOnlyCandidateWithoutLdapMapping(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice-email-only@example.com",
		givenName: "Alice", sn: "Directory",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	candidate := env.createUser("local-email-owner", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, candidate, "alice-email-only@example.com", "Local Owner")
	if err := env.db.Model(candidate).Update("password", "local-password-hash").Error; err != nil {
		t.Fatal(err)
	}
	beforeUsers := countAllOrgUsers(t, env.db)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
		OpenId: "open-email-only-password", Username: "oauth-email-only",
		Email: "Alice-Email-Only@Example.com", Name: "OAuth Email Only", VerifiedEmail: true,
	}, "github")
	if err != nil || linked == nil || linked.Id != candidate.Id {
		t.Fatalf("email-only password link err=%v user=%+v want %d", err, linked, candidate.Id)
	}
	var stored model.User
	if err := env.db.First(&stored, candidate.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Nickname != "Local Owner" || stored.Username != "local-email-owner" ||
		stored.Email != "alice-email-only@example.com" {
		t.Fatalf("email-only password link changed local profile: %+v", stored)
	}
	if countAllOrgUsers(t, env.db) != beforeUsers {
		t.Fatal("email-only password link created a duplicate user")
	}
	requireOauthUserThird(t, env, "open-email-only-password", candidate.Id)
}

func TestOauthEmailLinkRejectsPasswordAssignedAfterResolve(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=alice-pw,dc=example,dc=com", uid: "alice-pw", mail: "alice-pw@example.com",
		givenName: "Alice", sn: "Password",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	candidate := env.createUser("alice-pw", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, candidate, "stale-pw@example.com", "Before")
	directoryUser, err := AllService.LdapService.GetUserInfoByEmailLdap("alice-pw@example.com")
	if err != nil {
		t.Fatalf("load LDAP directory user: %v", err)
	}
	target, err := (&UserService{}).resolveOauthEmailTarget(env.db, directoryUser, "alice-pw@example.com")
	if err != nil || target == nil || target.Id != candidate.Id {
		t.Fatalf("resolve LDAP candidate err=%v target=%+v want %d", err, target, candidate.Id)
	}
	requireOAuthLDAPUserUnchanged(t, env, candidate)
	if err := env.db.Model(&model.User{}).Where("id = ?", candidate.Id).
		Update("password", "local-password-hash").Error; err != nil {
		t.Fatal(err)
	}
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	linked, err := (&UserService{}).linkOauthEmailTarget(
		&model.OauthUser{OpenId: "open-ldap-pw-race", Username: "oauth-pw", Email: "Alice-PW@Example.com", VerifiedEmail: true},
		"github", "github", "alice-pw@example.com", directoryUser, target,
	)
	if linked != nil || !errors.Is(err, ErrLdapLocalAccountConflict) {
		t.Fatalf("link after password assignment err=%v user=%+v, want ErrLdapLocalAccountConflict", err, linked)
	}
	requireOAuthLDAPUserUnchanged(t, env, candidate)
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers || afterThirds != beforeThirds ||
		orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-ldap-pw-race") != 0 {
		t.Fatal("password-conflict link rejection wrote UserThird or changed users")
	}
}

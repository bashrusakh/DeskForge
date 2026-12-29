package service

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"testing"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"

	"rustdesk-server/api/model"
)

type fakeLDAPUser struct {
	dn, uid, mail, givenName, sn string
	emptyMailAttr                bool
}

type fakeLDAPServer struct {
	addr       string
	users      []fakeLDAPUser
	failSearch bool
}

func newFakeLDAPServer(t *testing.T, failSearch bool, users ...fakeLDAPUser) *fakeLDAPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	s := &fakeLDAPServer{addr: ln.Addr().String(), users: users, failSearch: failSearch}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				s.serve(conn)
			}()
		}
	}()
	return s
}

func (s *fakeLDAPServer) serve(conn net.Conn) {
	send := func(msgID int64, op *ber.Packet) bool {
		msg := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "LDAP Message")
		msg.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, msgID, "MessageID"))
		msg.AppendChild(op)
		_, err := conn.Write(msg.Bytes())
		return err == nil
	}
	r := bufio.NewReader(conn)
	for {
		packet, err := ber.ReadPacket(r)
		if err != nil || len(packet.Children) < 2 {
			return
		}
		msgID, ok := packet.Children[0].Value.(int64)
		if !ok {
			return
		}
		op := packet.Children[1]
		switch op.Tag {
		case ldap.ApplicationBindRequest:
			if !send(msgID, fakeLDAPResult(ldap.ApplicationBindResponse, 0, "")) {
				return
			}
		case ldap.ApplicationSearchRequest:
			filter, err := ldap.DecompileFilter(op.Children[6])
			if err != nil {
				return
			}
			if s.failSearch {
				if !send(msgID, fakeLDAPResult(ldap.ApplicationSearchResultDone, ldap.LDAPResultUnavailable, "directory unavailable")) {
					return
				}
				continue
			}
			for _, user := range s.users {
				if fakeLDAPUserMatches(filter, user) && !send(msgID, fakeLDAPSearchEntry(user)) {
					return
				}
			}
			if !send(msgID, fakeLDAPResult(ldap.ApplicationSearchResultDone, 0, "")) {
				return
			}
		default:
			return
		}
	}
}

func fakeLDAPResult(tag ber.Tag, resultCode int64, diagnostic string) *ber.Packet {
	op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, "LDAP Result")
	op.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, resultCode, "Result Code"))
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", "Matched DN"))
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, diagnostic, "Diagnostic Message"))
	return op
}

func fakeLDAPSearchEntry(u fakeLDAPUser) *ber.Packet {
	entry := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationSearchResultEntry, nil, "Search Result Entry")
	entry.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, u.dn, "Object Name"))
	attrs := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "Attributes")
	mail := u.mail
	if u.emptyMailAttr {
		mail = ""
	}
	for _, kv := range [][2]string{{"uid", u.uid}, {"mail", mail}, {"givenName", u.givenName}, {"sn", u.sn}} {
		attr := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "PartialAttribute")
		attr.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, kv[0], "Attribute Name"))
		vals := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "Attribute Values")
		vals.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, kv[1], "Attribute Value"))
		attr.AppendChild(vals)
		attrs.AppendChild(attr)
	}
	entry.AppendChild(attrs)
	return entry
}

func fakeLDAPUserMatches(filter string, u fakeLDAPUser) bool {
	return (u.uid != "" && strings.Contains(filter, "(uid="+ldap.EscapeFilter(u.uid)+")")) ||
		(u.mail != "" && strings.Contains(filter, "(mail="+ldap.EscapeFilter(u.mail)+")"))
}

func newOAuthLDAPEnv(t *testing.T, srv *fakeLDAPServer) (*orgUsersServiceEnv, *model.Organization) {
	t.Helper()
	return newOAuthLDAPEnvWithFlag(t, srv, true)
}

func newOAuthLDAPEnvWithFlag(t *testing.T, srv *fakeLDAPServer, organizationsEnabled bool) (*orgUsersServiceEnv, *model.Organization) {
	t.Helper()
	env, defaultOrg := newOrgUsersProvisioningEnv(t, organizationsEnabled)
	if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
		t.Fatal(err)
	}
	AllService.LdapService = nil
	env.cfg.Ldap.Enable = true
	env.cfg.Ldap.Url = "ldap://" + srv.addr
	env.cfg.Ldap.BaseDn = "dc=example,dc=com"
	env.cfg.Ldap.BindDn = "cn=service,dc=example,dc=com"
	env.cfg.Ldap.BindPassword = "bind-secret"
	env.cfg.Ldap.User.Sync = true
	return env, defaultOrg
}

func setOAuthLDAPUserProfile(t *testing.T, env *orgUsersServiceEnv, user *model.User, email, nickname string) {
	t.Helper()
	if err := env.db.Model(user).Updates(map[string]any{"email": email, "nickname": nickname}).Error; err != nil {
		t.Fatal(err)
	}
	user.Email, user.Nickname = email, nickname
}

func oauthLDAPCounts(t *testing.T, env *orgUsersServiceEnv) (int64, int64) {
	t.Helper()
	return countAllOrgUsers(t, env.db), orgUsersCountRows(t, env.db, &model.UserThird{}, "")
}

func requireOAuthLDAPUserUnchanged(t *testing.T, env *orgUsersServiceEnv, target *model.User) {
	t.Helper()
	var stored model.User
	if err := env.db.First(&stored, target.Id).Error; err != nil ||
		stored.Username != target.Username || stored.Email != target.Email ||
		stored.Nickname != target.Nickname ||
		stored.Role != target.Role || stored.OrganizationId != target.OrganizationId ||
		stored.OrgRole != target.OrgRole || stored.Status != target.Status {
		t.Fatalf("OAuth LDAP rejection changed user=%+v stored=%+v err=%v", target, stored, err)
	}
}

func TestOAuthFlagOnLDAPDirectoryWithNilLdapService(t *testing.T) {
	t.Run("refreshes and links existing LDAP member", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{dn: "uid=alice-ldap,dc=example,dc=com", uid: "alice-ldap", mail: "alice@example.com", givenName: "Alice", sn: "Updated"})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("alice-ldap", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "stale@example.com", "Before")
		beforeUsers := countAllOrgUsers(t, env.db)

		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-ldap-refresh", Username: "oauth-alice", Email: "Alice@Example.com", Name: "OAuth Alice", VerifiedEmail: true}, "github")
		if err != nil || linked == nil || linked.Id != existing.Id {
			t.Fatalf("OAuth LDAP refresh link err=%v user=%+v existing=%+v", err, linked, existing)
		}
		var stored model.User
		if err := env.db.First(&stored, existing.Id).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Email != "alice@example.com" || stored.Nickname != "Alice Updated" ||
			stored.Username != "alice-ldap" || stored.OrganizationId != defaultOrg.Id ||
			stored.OrgRole != model.OrgRoleMember || stored.Role != model.RoleSelfService ||
			stored.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("OAuth LDAP refreshed profile=%+v", stored)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount("oauth-alice") != 0 {
			t.Fatal("OAuth LDAP refresh created a duplicate user")
		}
		var third model.UserThird
		if err := env.db.Where("op = ? AND open_id = ?", "github", "open-ldap-refresh").First(&third).Error; err != nil || third.UserId != existing.Id {
			t.Fatalf("OAuth LDAP refresh UserThird=%+v err=%v", third, err)
		}
	})

	rejectCases := []struct {
		name          string
		email         string
		directoryUser *fakeLDAPUser
		searchFailure bool
		users         [][3]string
		wantErr       error
	}{
		{
			name:  "rejects LDAP username and local email overlap",
			email: "shared@example.com",
			directoryUser: &fakeLDAPUser{
				dn: "uid=ldap-overlap,dc=example,dc=com", uid: "ldap-overlap", mail: "shared@example.com",
				givenName: "Ldap", sn: "Overlap",
			},
			users: [][3]string{
				{"ldap-overlap", "old-username@example.com", "UsernameBefore"},
				{"local-email-owner", "shared@example.com", "EmailBefore"},
			},
			wantErr: ErrOauthEmailLinkRejected,
		},
		{
			name:          "propagates directory search error without writes",
			email:         "lookup-error@example.com",
			searchFailure: true,
			users: [][3]string{
				{"ldap-error-member", "lookup-error@example.com", "Before"},
			},
			wantErr: ErrLdapSearchFailed,
		},
		{
			name:  "rejects ambiguous local email",
			email: "ambiguous-local@example.com",
			users: [][3]string{
				{"ambiguous-local-a", "ambiguous-local@example.com", "First"},
				{"ambiguous-local-b", "ambiguous-local@example.com", "Second"},
			},
			wantErr: ErrOauthEmailLinkRejected,
		},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			var directoryUsers []fakeLDAPUser
			if tc.directoryUser != nil {
				directoryUsers = append(directoryUsers, *tc.directoryUser)
			}
			srv := newFakeLDAPServer(t, tc.searchFailure, directoryUsers...)
			env, defaultOrg := newOAuthLDAPEnv(t, srv)
			targets := make([]*model.User, 0, len(tc.users))
			for _, spec := range tc.users {
				u := env.createUser(spec[0], model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				setOAuthLDAPUserProfile(t, env, u, spec[1], spec[2])
				targets = append(targets, u)
			}
			beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
			err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-" + tc.users[0][0], Username: "oauth-" + tc.users[0][0], Email: tc.email, VerifiedEmail: true}, "github")
			if !errors.Is(err, tc.wantErr) || user != nil {
				t.Fatalf("OAuth LDAP rejection err=%v user=%+v want %v", err, user, tc.wantErr)
			}
			afterUsers, afterThirds := oauthLDAPCounts(t, env)
			if afterUsers != beforeUsers || afterThirds != beforeThirds {
				t.Fatal("OAuth LDAP rejection wrote users or UserThird")
			}
			for _, target := range targets {
				requireOAuthLDAPUserUnchanged(t, env, target)
			}
		})
	}
}

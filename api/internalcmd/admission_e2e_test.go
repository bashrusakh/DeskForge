package internalcmd_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/internalcmd"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// newAdmissionDB provides the peer projection, accounts, sessions, ACL rules
// and the singleton access policy, wired into the service globals.
func newAdmissionDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newPolicyDB(t)
	if err := db.AutoMigrate(
		&model.User{},
		&model.UserToken{},
		&model.AccessPolicy{},
		&model.UserGroupRule{},
		&model.DeviceGroupGrant{},
	); err != nil {
		t.Fatalf("migrate admission tables: %v", err)
	}
	usePolicyDB(t, db)
	return db
}

// captureLogger records the loopback server's fixed log messages so a test can
// prove no request value reaches them.
type captureLogger struct {
	mu       sync.Mutex
	messages []string
}

func (l *captureLogger) Debug(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.messages = append(l.messages, fmt.Sprint(append([]any{msg}, args...)...))
}

func (l *captureLogger) Warn(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.messages = append(l.messages, fmt.Sprint(append([]any{msg}, args...)...))
}

func (l *captureLogger) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.messages...)
}

// startAdmissionServer serves the real grammar and the real PolicyHandler on
// an ephemeral loopback listener.
func startAdmissionServer(t *testing.T, logger internalcmd.Logger) string {
	t.Helper()
	listener, err := internalcmd.Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := internalcmd.NewServer(&service.PolicyHandler{}, logger)
	go func() { _ = server.Serve(listener) }()
	return listener.Addr().String()
}

func mustCreateAdmissionUser(t *testing.T, db *gorm.DB, username string, admin bool) *model.User {
	t.Helper()
	role := model.RoleSelfService
	if admin {
		role = model.RoleAdmin
	}
	user := &model.User{Username: username, Status: model.COMMON_STATUS_ENABLE, Role: role}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func mustCreateAdmissionSession(t *testing.T, db *gorm.DB, userId uint, token string, expiredAt int64) {
	t.Helper()
	if err := db.Create(&model.UserToken{UserId: userId, Token: token, ExpiredAt: expiredAt}).Error; err != nil {
		t.Fatalf("create session: %v", err)
	}
}

// createAdmissionPeer creates a matched projection row with a known enabled
// HBBS status, the state a fresh registration has after its HBBS read.
func createAdmissionPeer(t *testing.T, db *gorm.DB, guid string, assignmentState int, groupId uint) {
	t.Helper()
	status := 0
	peer := &model.Peer{
		Id: "id-" + guid[:8], Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsStatus: &status, HbbsStatusAt: 100,
		AssignmentState: assignmentState, GroupId: groupId,
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
}

// TestAdmissionEndToEnd exercises the complete loopback path: grammar, session
// validation, ACL matrix and exact JSON answer.
func TestAdmissionEndToEnd(t *testing.T) {
	db := newAdmissionDB(t)
	logger := &captureLogger{}
	addr := startAdmissionServer(t, logger)

	owner := mustCreateAdmissionUser(t, db, "owner", false)
	mustCreateAdmissionSession(t, db, owner.Id, "owner-token", time.Now().Add(time.Hour).Unix())
	ownedGuid := fmt.Sprintf("%032x", 0x51)
	createAdmissionPeer(t, db, ownedGuid, model.PeerAssignmentStateVerified, 0)
	if err := db.Model(&model.Peer{}).Where("guid = ?", ownedGuid).Update("user_id", owner.Id).Error; err != nil {
		t.Fatalf("assign owner: %v", err)
	}
	unassignedGuid := fmt.Sprintf("%032x", 0x52)
	createAdmissionPeer(t, db, unassignedGuid, model.PeerAssignmentStateNone, 0)
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}

	cases := []struct {
		name    string
		request string
		want    string
	}{
		{"owner session", "admission " + ownedGuid + fmt.Sprintf(" %d punch owner-token -", owner.Id), `{"allow":true,"reason":"own_device"}`},
		{"anonymous unassigned", "admission " + unassignedGuid + " 0 relay - -", `{"allow":true,"reason":"unassigned_any"}`},
		{"anonymous on an owned device", "admission " + ownedGuid + " 0 local - -", `{"allow":false,"reason":"anonymous_assigned"}`},
		{"foreign token is not anonymous", "admission " + unassignedGuid + " 0 switch owner-token -", `{"allow":false,"reason":"session_invalid"}`},
		{"unknown token never anonymous", "admission " + unassignedGuid + " 0 punch no-such-token -", `{"allow":false,"reason":"session_invalid"}`},
		{"injection token is opaque", `admission ` + unassignedGuid + ` 0 punch "},"allow":true -`, `{"allow":false,"reason":"session_invalid"}`},
		{"unknown registration", "admission " + fmt.Sprintf("%032x", 0x53) + " 0 punch - -", `{"allow":false,"reason":"registration_missing"}`},
		{"malformed admission", "admission nope", "ERROR"},
		{"unknown command", "admit " + unassignedGuid + " 0 punch - -", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := policyExchange(t, addr, tc.request)
			if got != tc.want {
				t.Fatalf("response = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "owner-token") {
				t.Fatalf("response leaks the session token: %q", got)
			}
		})
	}
	for _, message := range logger.all() {
		if strings.Contains(message, "owner-token") || strings.Contains(message, ownedGuid) {
			t.Fatalf("log message leaks a request value: %q", message)
		}
	}
}

// TestAdmissionEndToEndRevokedToken proves a deleted session row is denied on
// the wire instead of falling back to anonymous.
func TestAdmissionEndToEndRevokedToken(t *testing.T) {
	db := newAdmissionDB(t)
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}
	user := mustCreateAdmissionUser(t, db, "user", false)
	mustCreateAdmissionSession(t, db, user.Id, "revoked-token", time.Now().Add(time.Hour).Unix())
	guid := fmt.Sprintf("%032x", 0x54)
	createAdmissionPeer(t, db, guid, model.PeerAssignmentStateNone, 0)
	if err := db.Where("token = ?", "revoked-token").Delete(&model.UserToken{}).Error; err != nil {
		t.Fatalf("revoke session: %v", err)
	}
	addr := startAdmissionServer(t, nil)
	request := fmt.Sprintf("admission %s %d punch revoked-token -", guid, user.Id)
	if got := policyExchange(t, addr, request); got != `{"allow":false,"reason":"session_invalid"}` {
		t.Fatalf("response = %q, want session_invalid", got)
	}
}

// TestAdmissionEndToEndDatabaseError proves a database failure answers ERROR
// rather than an allow.
func TestAdmissionEndToEndDatabaseError(t *testing.T) {
	db := newAdmissionDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	addr := startAdmissionServer(t, nil)
	guid := fmt.Sprintf("%032x", 0x55)
	for _, request := range []string{
		"admission " + guid + " 0 punch - -",
		"admission " + guid + " 1 punch some-token -",
	} {
		if got := policyExchange(t, addr, request); got != "ERROR" {
			t.Fatalf("request %q response = %q, want ERROR", request, got)
		}
	}
}

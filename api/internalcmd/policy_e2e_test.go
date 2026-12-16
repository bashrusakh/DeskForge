package internalcmd_test

import (
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/internalcmd"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func newPolicyDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "policy.db")+"?_txlock=immediate&_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Peer{}); err != nil {
		t.Fatalf("migrate peer table: %v", err)
	}
	return db
}

func usePolicyDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	previous := service.DB
	service.DB = db
	t.Cleanup(func() { service.DB = previous })
}

func createPolicyPeer(t *testing.T, db *gorm.DB, guid string, matchState, assignmentState int, groupId uint) {
	t.Helper()
	peer := &model.Peer{
		Id:              "id-" + guid[:8],
		Guid:            &guid,
		MatchState:      matchState,
		AssignmentState: assignmentState,
		GroupId:         groupId,
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
}

// startPolicyServer serves the real command grammar and the real service
// handler on an ephemeral loopback listener.
func startPolicyServer(t *testing.T) string {
	t.Helper()
	listener, err := internalcmd.Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := internalcmd.NewServer(&service.PolicyHandler{}, nil)
	go func() { _ = server.Serve(listener) }()
	return listener.Addr().String()
}

func policyExchange(t *testing.T, addr, request string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := io.WriteString(conn, request+"\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(response)
}

func TestPeerPolicyEndToEnd(t *testing.T) {
	cases := []struct {
		name            string
		matchState      int
		assignmentState int
		groupId         uint
		want            string
	}{
		{"managed verified", model.PeerMatchStateMatched, model.PeerAssignmentStateVerified, 0, `{"managed":true}`},
		{"managed unverified", model.PeerMatchStateMatched, model.PeerAssignmentStateUnverified, 0, `{"managed":true}`},
		{"managed grouped", model.PeerMatchStateMatched, model.PeerAssignmentStateNone, 3, `{"managed":true}`},
		{"unmanaged unassigned", model.PeerMatchStateMatched, model.PeerAssignmentStateNone, 0, `{"managed":false}`},
		{"quarantined never managed", model.PeerMatchStateQuarantined, model.PeerAssignmentStateVerified, 3, `{"managed":false}`},
		{"registration gone never managed", model.PeerMatchStateRegistrationGone, model.PeerAssignmentStateUnverified, 0, `{"managed":false}`},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newPolicyDB(t)
			usePolicyDB(t, db)
			guid := fmt.Sprintf("%032x", i+1)
			createPolicyPeer(t, db, guid, tc.matchState, tc.assignmentState, tc.groupId)
			addr := startPolicyServer(t)
			if got := policyExchange(t, addr, "peer-policy "+guid+" -"); got != tc.want {
				t.Fatalf("response = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPeerPolicyEndToEndUnknownGuid(t *testing.T) {
	db := newPolicyDB(t)
	usePolicyDB(t, db)
	addr := startPolicyServer(t)
	guid := fmt.Sprintf("%032x", 0xff)
	if got := policyExchange(t, addr, "peer-policy "+guid+" -"); got != `{"managed":false}` {
		t.Fatalf("response = %q, want unmanaged", got)
	}
}

func TestPeerPolicyEndToEndMalformedRequest(t *testing.T) {
	db := newPolicyDB(t)
	usePolicyDB(t, db)
	addr := startPolicyServer(t)
	cases := []struct {
		request string
		want    string
	}{
		{"peer-policy", "ERROR"},
		{"peer-policy nothex -", "ERROR"},
		{"peer-policy " + fmt.Sprintf("%032x", 1) + " zz", "ERROR"},
		{"unknown command", ""},
		{"peer-policyx " + fmt.Sprintf("%032x", 1) + " -", ""},
	}
	for _, tc := range cases {
		if got := policyExchange(t, addr, tc.request); got != tc.want {
			t.Fatalf("request %q response = %q, want %q", tc.request, got, tc.want)
		}
	}
}

func TestPeerPolicyEndToEndDatabaseError(t *testing.T) {
	db := newPolicyDB(t)
	usePolicyDB(t, db)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	addr := startPolicyServer(t)
	guid := fmt.Sprintf("%032x", 1)
	if got := policyExchange(t, addr, "peer-policy "+guid+" -"); got != "ERROR" {
		t.Fatalf("response = %q, want ERROR", got)
	}
}

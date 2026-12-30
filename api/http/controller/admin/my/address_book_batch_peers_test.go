package my

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// failPeerFind fails only peer-slice reads, leaving the count query of the same
// endpoint working, so the case isolates the Find error path.
func failPeerFind(t *testing.T, db *gorm.DB) {
	t.Helper()
	name := "test:my_peer_find_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]*model.Peer); ok {
			_ = tx.AddError(errors.New("peer find failed"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func callMyBatchCreateFromPeers(t *testing.T, caller *model.User, body string) (int, int) {
	t.Helper()
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Set("curUser", caller)
	(&AddressBook{}).BatchCreateFromPeers(context)
	var payload struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return recorder.Code, payload.Code
}

// newMyBatchCreatePeersTest extends the peer fixture with the address-book table
// and service so the batch-create success and quota paths can run.
func newMyBatchCreatePeersTest(t *testing.T) (*gorm.DB, *model.User) {
	t.Helper()
	db, caller := newMyPeerTest(t)
	if err := db.AutoMigrate(&model.AddressBook{}); err != nil {
		t.Fatalf("migrate address book: %v", err)
	}
	service.AllService.AddressBookService = &service.AddressBookService{}
	previousLogger := global.Logger
	global.Logger = apilogger.Discard()
	t.Cleanup(func() { global.Logger = previousLogger })
	return db, caller
}

// TestMyAddressBookBatchCreateFromPeersRequiresVerifiedOwnedCatalogPeers pins
// the personal batch-create catalog scope: only matched registrations with a
// verified assignment owned by the caller may become address-book entries.
func TestMyAddressBookBatchCreateFromPeersRequiresVerifiedOwnedCatalogPeers(t *testing.T) {
	cases := []struct {
		name        string
		peers       []*model.Peer
		wantCode    int
		wantCreated []string
	}{
		{
			name: "verified owned peer creates entry",
			peers: []*model.Peer{{
				Id: "verified-owned", UserId: 1, MatchState: model.PeerMatchStateMatched,
				AssignmentState: model.PeerAssignmentStateVerified,
			}},
			wantCode:    0,
			wantCreated: []string{"verified-owned"},
		},
		{
			name: "unverified owned peer is rejected",
			peers: []*model.Peer{{
				Id: "unverified-owned", UserId: 1, MatchState: model.PeerMatchStateMatched,
				AssignmentState: model.PeerAssignmentStateUnverified,
			}},
			wantCode: 101,
		},
		{
			name: "quarantined owned peer is rejected",
			peers: []*model.Peer{{
				Id: "quarantined-owned", UserId: 1, MatchState: model.PeerMatchStateQuarantined,
				AssignmentState: model.PeerAssignmentStateVerified,
			}},
			wantCode: 101,
		},
		{
			name: "unreconciled owned peer is rejected",
			peers: []*model.Peer{{
				Id: "unreconciled-owned", UserId: 1,
				AssignmentState: model.PeerAssignmentStateVerified,
			}},
			wantCode: 101,
		},
		{
			name: "foreign verified peer is rejected",
			peers: []*model.Peer{{
				Id: "foreign-verified", UserId: 2, MatchState: model.PeerMatchStateMatched,
				AssignmentState: model.PeerAssignmentStateVerified,
			}},
			wantCode: 101,
		},
		{
			name: "mixed verified and unverified batch creates nothing",
			peers: []*model.Peer{
				{
					Id: "mixed-verified", UserId: 1, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified,
				},
				{
					Id: "mixed-unverified", UserId: 1, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateUnverified,
				},
			},
			wantCode: 101,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, caller := newMyBatchCreatePeersTest(t)
			peerIds := make([]uint, 0, len(tc.peers))
			for _, peer := range tc.peers {
				if err := db.Create(peer).Error; err != nil {
					t.Fatalf("create peer: %v", err)
				}
				peerIds = append(peerIds, peer.RowId)
			}
			body, err := json.Marshal(map[string]any{"peer_ids": peerIds})
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			status, code := callMyBatchCreateFromPeers(t, caller, string(body))
			if status != http.StatusOK || code != tc.wantCode {
				t.Fatalf("HTTP %d code %d, want 200/%d", status, code, tc.wantCode)
			}
			var entries []model.AddressBook
			if err := db.Order("id ASC").Find(&entries).Error; err != nil {
				t.Fatalf("load address book: %v", err)
			}
			var created []string
			for _, entry := range entries {
				if entry.UserId != caller.Id {
					t.Errorf("entry %q user_id = %d, want caller %d", entry.Id, entry.UserId, caller.Id)
				}
				created = append(created, entry.Id)
			}
			if !reflect.DeepEqual(created, tc.wantCreated) {
				t.Fatalf("created entries = %v, want %v", created, tc.wantCreated)
			}
		})
	}
}

// TestMyAddressBookBatchCreateFromPeersPreservesQuotaRejection pins the quota
// pre-check: an over-quota verified batch is rejected in full and writes
// nothing.
func TestMyAddressBookBatchCreateFromPeersPreservesQuotaRejection(t *testing.T) {
	db, caller := newMyBatchCreatePeersTest(t)
	if err := db.AutoMigrate(&model.License{}, &model.LicenseActivation{}, &model.MutationGuard{}); err != nil {
		t.Fatalf("migrate license: %v", err)
	}
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatalf("seed global mutation guard: %v", err)
	}
	previousConfig, previousLogger := service.Config, service.Logger
	t.Cleanup(func() { service.Config, service.Logger = previousConfig, previousLogger })
	service.Config = &config.Config{}
	service.Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaAddressBookEntries: 1}
	service.Logger = apilogger.Discard()
	licenseService := &service.LicenseService{}
	service.AllService.LicenseService = licenseService
	if err := licenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("enable license profile: %v", err)
	}
	peers := []*model.Peer{
		{
			Id: "quota-1", UserId: caller.Id, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified,
		},
		{
			Id: "quota-2", UserId: caller.Id, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified,
		},
	}
	for _, peer := range peers {
		if err := db.Create(peer).Error; err != nil {
			t.Fatalf("create peer: %v", err)
		}
	}
	body, err := json.Marshal(map[string]any{"peer_ids": []uint{peers[0].RowId, peers[1].RowId}})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	status, code := callMyBatchCreateFromPeers(t, caller, string(body))
	if status != http.StatusOK || code != 409 {
		t.Fatalf("HTTP %d code %d, want 200/409", status, code)
	}
	var count int64
	if err := db.Model(&model.AddressBook{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("address book rows = %d (err %v), want none", count, err)
	}
}

// A peer read failure in my batch-create is an internal error (the 500
// envelope), while a peer the caller does not own keeps the not-found contract.
func TestMyAddressBookBatchCreateFromPeersReportsDatabaseErrors(t *testing.T) {
	cases := []struct {
		name       string
		prepare    func(t *testing.T, db *gorm.DB) string
		wantStatus int
		wantCode   int
	}{
		{
			name: "peer owned by another user stays not found",
			prepare: func(t *testing.T, db *gorm.DB) string {
				peer := &model.Peer{
					Id: "peer-1", UserId: 2, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified,
				}
				if err := db.Create(peer).Error; err != nil {
					t.Fatalf("create peer: %v", err)
				}
				return fmt.Sprintf(`{"peer_ids":[%d]}`, peer.RowId)
			},
			wantStatus: http.StatusOK,
			wantCode:   101,
		},
		{
			name: "count failure",
			prepare: func(t *testing.T, db *gorm.DB) string {
				if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
					t.Fatalf("drop peers: %v", err)
				}
				return `{"peer_ids":[1]}`
			},
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
		{
			name: "find failure",
			prepare: func(t *testing.T, db *gorm.DB) string {
				peer := &model.Peer{Id: "peer-1", UserId: 1}
				if err := db.Create(peer).Error; err != nil {
					t.Fatalf("create peer: %v", err)
				}
				failPeerFind(t, db)
				return fmt.Sprintf(`{"peer_ids":[%d]}`, peer.RowId)
			},
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, caller := newMyPeerTest(t)
			previousLogger := global.Logger
			global.Logger = apilogger.Discard()
			t.Cleanup(func() { global.Logger = previousLogger })
			body := tc.prepare(t, db)
			status, code := callMyBatchCreateFromPeers(t, caller, body)
			if status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("HTTP %d code %d, want %d/%d", status, code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

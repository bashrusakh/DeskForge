package my

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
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
				peer := &model.Peer{Id: "peer-1", UserId: 2}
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

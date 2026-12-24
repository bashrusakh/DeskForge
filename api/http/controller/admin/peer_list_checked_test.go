package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// failPeerFind fails only peer-slice reads, leaving the count query of the same
// endpoint working, so the case isolates the Find error path.
func failPeerFind(t *testing.T, db *gorm.DB) {
	t.Helper()
	name := "test:peer_find_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]*model.Peer); ok {
			_ = tx.AddError(errors.New("peer find failed"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func dropPeerTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatalf("drop peers: %v", err)
	}
}

type peerListErrorCase struct {
	name       string
	caller     *model.User
	prepare    func(t *testing.T, db *gorm.DB) string
	verify     func(t *testing.T, data json.RawMessage)
	wantStatus int
	wantCode   int
}

func runPeerListErrorCases(t *testing.T, handler func(*gin.Context), cases []peerListErrorCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := setupPeerAdminController(t)
			body := tc.prepare(t, db)
			var w *httptest.ResponseRecorder
			if tc.caller != nil {
				w = callPeerHandlerAs(t, tc.caller, handler, http.MethodPost, "/", body)
			} else {
				w = callPeerHandler(t, handler, http.MethodPost, "/", body)
			}
			var payload peerEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode response %q: %v", w.Body.String(), err)
			}
			if w.Code != tc.wantStatus || payload.Code != tc.wantCode {
				t.Fatalf("HTTP %d code %d, want %d/%d; body=%s",
					w.Code, payload.Code, tc.wantStatus, tc.wantCode, w.Body.String())
			}
			if tc.verify != nil {
				tc.verify(t, payload.Data)
			}
		})
	}
}

// SimpleData is a checked peer read: a count or find failure is an HTTP 500
// with the 500 envelope, never an empty success.
func TestPeerSimpleDataReportsDatabaseErrors(t *testing.T) {
	runPeerListErrorCases(t, (&Peer{}).SimpleData, []peerListErrorCase{
		{
			name: "returns requested rows",
			prepare: func(t *testing.T, db *gorm.DB) string {
				createPeer(t, db, model.Peer{Id: "peer-1", Version: "1.2.3"})
				return `{"ids":["peer-1"]}`
			},
			verify: func(t *testing.T, data json.RawMessage) {
				var list struct {
					List []struct {
						Id      string `json:"id"`
						Version string `json:"version"`
					} `json:"list"`
				}
				if err := json.Unmarshal(data, &list); err != nil || len(list.List) != 1 ||
					list.List[0].Id != "peer-1" || list.List[0].Version != "1.2.3" {
					t.Fatalf("list = %+v (%v), want the requested version", list.List, err)
				}
			},
			wantStatus: http.StatusOK,
		},
		{
			// No matching row is an empty directory, not a failure: zero rows
			// must stay HTTP 200/code 0 with an empty list and total 0.
			name: "no matching rows stays an empty success",
			prepare: func(_ *testing.T, _ *gorm.DB) string {
				return `{"ids":["missing-peer"]}`
			},
			verify: func(t *testing.T, data json.RawMessage) {
				var list struct {
					List  []json.RawMessage `json:"list"`
					Total int64             `json:"total"`
				}
				if err := json.Unmarshal(data, &list); err != nil || len(list.List) != 0 || list.Total != 0 {
					t.Fatalf("list = %v total = %d (%v), want an empty list and total 0", list.List, list.Total, err)
				}
			},
			wantStatus: http.StatusOK,
			wantCode:   0,
		},
		{
			name: "count failure",
			prepare: func(t *testing.T, db *gorm.DB) string {
				dropPeerTable(t, db)
				return `{"ids":["peer-1"]}`
			},
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
		{
			name: "find failure",
			prepare: func(t *testing.T, db *gorm.DB) string {
				failPeerFind(t, db)
				return `{"ids":["peer-1"]}`
			},
			verify:     verifyPeerErrorHasNoData,
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
		{
			name:   "ownership filter failure",
			caller: peerCaller(7, model.RoleSelfService),
			prepare: func(t *testing.T, db *gorm.DB) string {
				if err := db.Migrator().DropTable(&model.AddressBook{}); err != nil {
					t.Fatalf("drop address books: %v", err)
				}
				return `{"ids":["peer-1"]}`
			},
			verify:     verifyPeerErrorHasNoData,
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
		{
			name:   "non-operator list failure",
			caller: peerCaller(7, model.RoleSelfService),
			prepare: func(t *testing.T, db *gorm.DB) string {
				if err := db.Create(&model.AddressBook{Id: "peer-1", UserId: 7}).Error; err != nil {
					t.Fatalf("create address book entry: %v", err)
				}
				dropPeerTable(t, db)
				return `{"ids":["peer-1"]}`
			},
			verify:     verifyPeerErrorHasNoData,
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
		{
			name:   "presence query failure",
			caller: peerCaller(7, model.RoleSelfService),
			prepare: func(t *testing.T, db *gorm.DB) string {
				createPeer(t, db, model.Peer{Id: "peer-1", Version: "1.2.3"})
				if err := db.Create(&model.AddressBook{Id: "peer-1", UserId: 7}).Error; err != nil {
					t.Fatalf("create address book entry: %v", err)
				}
				failPresenceCount(t, db)
				return `{"ids":["peer-1"]}`
			},
			verify:     verifyPeerErrorHasNoData,
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
	})
}

func verifyPeerErrorHasNoData(t *testing.T, data json.RawMessage) {
	t.Helper()
	if string(data) != "null" {
		t.Fatalf("error data = %s, want null (no partial rows)", data)
	}
}

func failPresenceCount(t *testing.T, db *gorm.DB) {
	t.Helper()
	name := "test:presence_count_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if typ := reflect.TypeOf(tx.Statement.Dest); typ != nil && typ.Kind() == reflect.Ptr &&
			typ.Elem().Kind() == reflect.Slice && typ.Elem().Elem().Name() == "matchedPeerCount" {
			_ = tx.AddError(errors.New("presence count failed"))
		}
	}); err != nil {
		t.Fatalf("register presence callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

// A peer read failure in the admin batch-create is an internal error (the 500
// envelope), while an unknown row id keeps the not-found contract.
func TestAddressBookBatchCreateFromPeersReportsDatabaseErrors(t *testing.T) {
	runPeerListErrorCases(t, (&AddressBook{}).BatchCreateFromPeers, []peerListErrorCase{
		{
			name: "unknown row id stays not found",
			prepare: func(t *testing.T, db *gorm.DB) string {
				return `{"user_id":1,"peer_ids":[99]}`
			},
			wantStatus: http.StatusOK,
			wantCode:   101,
		},
		{
			name: "count failure",
			prepare: func(t *testing.T, db *gorm.DB) string {
				dropPeerTable(t, db)
				return `{"user_id":1,"peer_ids":[1]}`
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
				return fmt.Sprintf(`{"user_id":1,"peer_ids":[%d]}`, peer.RowId)
			},
			wantStatus: http.StatusInternalServerError,
			wantCode:   500,
		},
	})
}

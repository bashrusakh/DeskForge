package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const peerLifecycleSecretMarker = "SECRET-DRIVER-DETAIL-9f3a"

type adminPeerLifecycleFake struct {
	statusResult service.PeerMutationResult
	deleteResult service.PeerMutationResult
	registration *service.PeerRegistration
}

func (f *adminPeerLifecycleFake) PeerStatus(string, bool) (service.PeerMutationResult, error) {
	return f.statusResult, nil
}
func (f *adminPeerLifecycleFake) PeerDelete(string) (service.PeerMutationResult, error) {
	return f.deleteResult, nil
}
func (f *adminPeerLifecycleFake) PeerGetByGuid(string) (*service.PeerRegistration, error) {
	if f.registration != nil {
		return f.registration, nil
	}
	return nil, service.ErrPeerNotFound
}

type peerLifecycleEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func adminRequire(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatal(fmt.Sprintf(format, args...))
	}
}

func adminNoErr(t *testing.T, err error, l string) { adminRequire(t, err == nil, "%s: %v", l, err) }

func setupPeerLifecycleController(t *testing.T) (*gorm.DB, *adminPeerLifecycleFake, *bytes.Buffer) {
	db, _ := setupPeerAdminController(t)
	adminNoErr(t, db.AutoMigrate(&model.ServerAudit{}), "migrate server audit")
	previousServiceConfig := service.Config
	service.Config = &config.Config{App: config.App{OrganizationsEnabled: true}}
	t.Cleanup(func() { service.Config = previousServiceConfig })
	bundle := i18n.NewBundle(language.English)
	bundle.AddMessages(language.English, &i18n.Message{ID: "ItemNotFound", Other: "Item not found"}, &i18n.Message{ID: "OperationFailed", Other: "Operation failed."})
	previousLocalizer := global.Localizer
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	t.Cleanup(func() { global.Localizer = previousLocalizer })
	var logBuf bytes.Buffer
	previousLogger := global.Logger
	global.Logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { global.Logger = previousLogger })
	fake := &adminPeerLifecycleFake{}
	service.AllService.PeerService.Lifecycle = fake
	return db, fake, &logBuf
}

func seedPeerLifecycleController(t *testing.T, db *gorm.DB, ownerName string, orgID uint, peerID string, seed byte) model.Peer {
	owner := model.User{Username: ownerName, Role: model.RoleSelfService, OrganizationId: orgID, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	adminNoErr(t, db.Create(&owner).Error, "create owner")
	guid := adminGuid(seed)
	peer := model.Peer{Id: peerID, Uuid: adminBase64Uuid(t, adminHexUuid(seed)), Guid: &guid, MatchState: model.PeerMatchStateMatched, UserId: owner.Id, AssignmentState: model.PeerAssignmentStateVerified}
	adminNoErr(t, db.Create(&peer).Error, "create peer")
	return peer
}

func armAdminPeerAttributionFailure(t *testing.T, db *gorm.DB) {
	const name = "test:admin_peer_attribution_failure"
	adminNoErr(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if table := adminABTable(tx); table == "users" || table == "device_groups" {
			_ = tx.AddError(errors.New("pq: password authentication failed for secret " + peerLifecycleSecretMarker))
		}
	}), "register attribution failure")
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func decodePeerLifecycleEnvelope(t *testing.T, w *httptest.ResponseRecorder) peerLifecycleEnvelope {
	var env peerLifecycleEnvelope
	adminNoErr(t, json.Unmarshal(w.Body.Bytes(), &env), "decode response "+w.Body.String())
	return env
}

func TestPeerLifecycleControllerErrorsAreBounded(t *testing.T) {
	cases := []struct {
		name           string
		delete         bool
		status         service.PeerMutationResult
		armAttribution bool
		leaks          []string
	}{
		{"status attribution error", false, service.PeerMutationApplied, true, []string{peerLifecycleSecretMarker, "pq:"}},
		{"delete attribution error", true, "", true, []string{peerLifecycleSecretMarker, "pq:"}},
		{"status unconfirmed", false, service.PeerMutationServerError, false, []string{"hbbs answered", "peer lifecycle outcome unconfirmed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, fake, logBuf := setupPeerLifecycleController(t)
			peer := seedPeerLifecycleController(t, db, "bounded-owner", 11, "bounded-peer", 0xa4)
			fake.statusResult = tc.status
			fake.registration = &service.PeerRegistration{Guid: *peer.Guid, Id: peer.Id, Uuid: adminHexUuid(0xa4), Status: 1}
			if tc.armAttribution {
				armAdminPeerAttributionFailure(t, db)
			}
			var w *httptest.ResponseRecorder
			if tc.delete {
				w = callPeerHandler(t, (&Peer{}).Delete, http.MethodPost, "/", fmt.Sprintf(`{"row_id":%d}`, peer.RowId))
			} else {
				w = callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/", fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId))
			}
			env := decodePeerLifecycleEnvelope(t, w)
			adminRequire(t, env.Code != 0 && env.Message == "Operation failed.", "response = %+v, want bounded Operation failed", env)
			body := w.Body.String()
			for _, leak := range tc.leaks {
				adminRequire(t, !strings.Contains(body, leak), "response leaked %q: %s", leak, body)
			}
			if tc.armAttribution {
				adminRequire(t, strings.Contains(logBuf.String(), peerLifecycleSecretMarker), "server log lost attribution detail: %q", logBuf.String())
			}
		})
	}
}

func TestPeerLifecycleControllerPreservesNotFoundAndSuccess(t *testing.T) {
	db, fake, _ := setupPeerLifecycleController(t)
	peer := seedPeerLifecycleController(t, db, "preserved-owner", 11, "preserved-peer", 0xa8)
	requireNotFound := func(w *httptest.ResponseRecorder, label string) {
		env := decodePeerLifecycleEnvelope(t, w)
		adminRequire(t, env.Code != 0 && env.Message == "Item not found", "%s response = %+v, want Item not found", label, env)
	}
	requireNotFound(callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/", `{"row_id":9999,"status":1}`), "missing status")
	quarantinedGuid := adminGuid(0xa9)
	quarantined := model.Peer{Id: "quarantined-status-peer", Uuid: adminBase64Uuid(t, adminHexUuid(0xa9)), Guid: &quarantinedGuid, MatchState: model.PeerMatchStateQuarantined}
	adminNoErr(t, db.Create(&quarantined).Error, "create quarantined peer")
	requireNotFound(callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/", fmt.Sprintf(`{"row_id":%d,"status":1}`, quarantined.RowId)), "unmatched status")
	requireNotFound(callPeerHandler(t, (&Peer{}).Delete, http.MethodPost, "/", `{"row_id":9999}`), "missing delete")
	fake.statusResult = service.PeerMutationApplied
	fake.registration = &service.PeerRegistration{Guid: *peer.Guid, Id: peer.Id, Uuid: adminHexUuid(0xa8), Status: 1}
	adminRequire(t, decodePeerEnvelope(t, callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/", fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId))).Code == 0, "status success response")
	fake.registration = nil
	fake.deleteResult = service.PeerMutationApplied
	w := callPeerHandler(t, (&Peer{}).Delete, http.MethodPost, "/", fmt.Sprintf(`{"row_id":%d}`, peer.RowId))
	deleteEnvelope := decodePeerEnvelope(t, w)
	adminRequire(t, deleteEnvelope.Code == 0, "delete success response = %s", w.Body.String())
	var outcome service.PeerDeleteOutcome
	err := json.Unmarshal(deleteEnvelope.Data, &outcome)
	adminRequire(t, err == nil && outcome.Result == service.PeerDeleteResultDeleted, "delete outcome = %+v err=%v, want deleted", outcome, err)
}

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
	statusErr    error
	deleteResult service.PeerMutationResult
	deleteErr    error
	registration *service.PeerRegistration
	getErr       error
	deleteCalls  int
}

func (f *adminPeerLifecycleFake) PeerStatus(string, bool) (service.PeerMutationResult, error) {
	return f.statusResult, f.statusErr
}

func (f *adminPeerLifecycleFake) PeerDelete(string) (service.PeerMutationResult, error) {
	f.deleteCalls++
	return f.deleteResult, f.deleteErr
}

func (f *adminPeerLifecycleFake) PeerGetByGuid(string) (*service.PeerRegistration, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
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

func setupPeerLifecycleController(t *testing.T) (*gorm.DB, *adminPeerLifecycleFake, *bytes.Buffer) {
	t.Helper()
	db, _ := setupPeerAdminController(t)
	if err := db.AutoMigrate(&model.ServerAudit{}); err != nil {
		t.Fatalf("migrate server audit: %v", err)
	}
	previousServiceConfig := service.Config
	service.Config = &config.Config{App: config.App{OrganizationsEnabled: true}}
	t.Cleanup(func() { service.Config = previousServiceConfig })

	bundle := i18n.NewBundle(language.English)
	bundle.AddMessages(language.English,
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed."},
	)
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

func createPeerLifecycleOwner(t *testing.T, db *gorm.DB, name string, orgID uint) *model.User {
	t.Helper()
	user := &model.User{
		Username: name, Role: model.RoleSelfService, OrganizationId: orgID,
		OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create owner: %v", err)
	}
	return user
}

func createPeerLifecycleControllerPeer(t *testing.T, db *gorm.DB, id string, seed byte, ownerID uint) model.Peer {
	t.Helper()
	guid := adminGuid(seed)
	peer := model.Peer{
		Id: id, Uuid: adminBase64Uuid(t, adminHexUuid(seed)), Guid: &guid,
		MatchState: model.PeerMatchStateMatched,
		UserId:     ownerID, AssignmentState: model.PeerAssignmentStateVerified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
	return peer
}

func armAdminPeerAttributionFailure(t *testing.T, db *gorm.DB, armed *bool) {
	t.Helper()
	const name = "test:admin_peer_attribution_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if !*armed {
			return
		}
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "users" || table == "device_groups" {
			_ = tx.AddError(errors.New("pq: password authentication failed for secret " + peerLifecycleSecretMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func decodePeerLifecycleEnvelope(t *testing.T, w *httptest.ResponseRecorder) peerLifecycleEnvelope {
	t.Helper()
	var env peerLifecycleEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return env
}

func TestPeerLifecycleControllerErrorsAreBounded(t *testing.T) {
	t.Run("status attribution error", func(t *testing.T) {
		db, fake, logBuf := setupPeerLifecycleController(t)
		owner := createPeerLifecycleOwner(t, db, "bounded-status-owner", 11)
		peer := createPeerLifecycleControllerPeer(t, db, "bounded-status-peer", 0xa4, owner.Id)
		fake.statusResult = service.PeerMutationApplied
		fake.registration = &service.PeerRegistration{
			Guid: *peer.Guid, Id: peer.Id, Uuid: adminHexUuid(0xa4), Status: 1,
		}
		armed := true
		armAdminPeerAttributionFailure(t, db, &armed)

		w := callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/",
			fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId))
		env := decodePeerLifecycleEnvelope(t, w)
		if env.Code == 0 || env.Message != "Operation failed." {
			t.Fatalf("status response = %+v, want bounded Operation failed", env)
		}
		body := w.Body.String()
		if strings.Contains(body, peerLifecycleSecretMarker) || strings.Contains(body, "pq:") {
			t.Fatalf("status response leaked driver detail: %s", body)
		}
		if !strings.Contains(logBuf.String(), peerLifecycleSecretMarker) {
			t.Fatalf("server log lost attribution detail: %q", logBuf.String())
		}
	})

	t.Run("delete attribution error", func(t *testing.T) {
		db, _, logBuf := setupPeerLifecycleController(t)
		owner := createPeerLifecycleOwner(t, db, "bounded-delete-owner", 11)
		peer := createPeerLifecycleControllerPeer(t, db, "bounded-delete-peer", 0xa5, owner.Id)
		armed := true
		armAdminPeerAttributionFailure(t, db, &armed)

		w := callPeerHandler(t, (&Peer{}).Delete, http.MethodPost, "/",
			fmt.Sprintf(`{"row_id":%d}`, peer.RowId))
		env := decodePeerLifecycleEnvelope(t, w)
		if env.Code == 0 || env.Message != "Operation failed." {
			t.Fatalf("delete response = %+v, want bounded Operation failed", env)
		}
		body := w.Body.String()
		if strings.Contains(body, peerLifecycleSecretMarker) || strings.Contains(body, "pq:") {
			t.Fatalf("delete response leaked driver detail: %s", body)
		}
		if !strings.Contains(logBuf.String(), peerLifecycleSecretMarker) {
			t.Fatalf("server log lost attribution detail: %q", logBuf.String())
		}
	})

	t.Run("status unconfirmed", func(t *testing.T) {
		db, fake, _ := setupPeerLifecycleController(t)
		owner := createPeerLifecycleOwner(t, db, "unconfirmed-status-owner", 11)
		peer := createPeerLifecycleControllerPeer(t, db, "unconfirmed-status-peer", 0xa6, owner.Id)
		fake.statusResult = service.PeerMutationServerError

		w := callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/",
			fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId))
		env := decodePeerLifecycleEnvelope(t, w)
		if env.Code == 0 || env.Message != "Operation failed." {
			t.Fatalf("unconfirmed status response = %+v, want bounded Operation failed", env)
		}
		if body := w.Body.String(); strings.Contains(body, "hbbs answered") ||
			strings.Contains(body, "peer lifecycle outcome unconfirmed") {
			t.Fatalf("unconfirmed status response leaked internal detail: %s", body)
		}
	})
}

func TestPeerLifecycleControllerPreservesNotFoundAndSuccess(t *testing.T) {
	db, fake, _ := setupPeerLifecycleController(t)
	owner := createPeerLifecycleOwner(t, db, "preserved-owner", 11)
	peer := createPeerLifecycleControllerPeer(t, db, "preserved-peer", 0xa8, owner.Id)

	w := callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/", `{"row_id":9999,"status":1}`)
	if env := decodePeerLifecycleEnvelope(t, w); env.Code == 0 || env.Message != "Item not found" {
		t.Fatalf("missing status response = %+v, want Item not found", env)
	}
	quarantinedGuid := adminGuid(0xa9)
	quarantined := model.Peer{
		Id: "quarantined-status-peer", Uuid: adminBase64Uuid(t, adminHexUuid(0xa9)),
		Guid: &quarantinedGuid, MatchState: model.PeerMatchStateQuarantined,
	}
	if err := db.Create(&quarantined).Error; err != nil {
		t.Fatalf("create quarantined peer: %v", err)
	}
	w = callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/",
		fmt.Sprintf(`{"row_id":%d,"status":1}`, quarantined.RowId))
	if env := decodePeerLifecycleEnvelope(t, w); env.Code == 0 || env.Message != "Item not found" {
		t.Fatalf("unmatched status response = %+v, want Item not found", env)
	}
	w = callPeerHandler(t, (&Peer{}).Delete, http.MethodPost, "/", `{"row_id":9999}`)
	if env := decodePeerLifecycleEnvelope(t, w); env.Code == 0 || env.Message != "Item not found" {
		t.Fatalf("missing delete response = %+v, want Item not found", env)
	}

	fake.statusResult = service.PeerMutationApplied
	fake.registration = &service.PeerRegistration{
		Guid: *peer.Guid, Id: peer.Id, Uuid: adminHexUuid(0xa8), Status: 1,
	}
	w = callPeerHandler(t, (&Peer{}).Status, http.MethodPost, "/",
		fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId))
	if env := decodePeerLifecycleEnvelope(t, w); env.Code != 0 {
		t.Fatalf("status success response = %+v", env)
	}
	fake.registration = nil
	fake.deleteResult = service.PeerMutationApplied
	w = callPeerHandler(t, (&Peer{}).Delete, http.MethodPost, "/",
		fmt.Sprintf(`{"row_id":%d}`, peer.RowId))
	env := decodePeerLifecycleEnvelope(t, w)
	if env.Code != 0 {
		t.Fatalf("delete success response = %+v", env)
	}
	var outcome service.PeerDeleteOutcome
	if err := json.Unmarshal(env.Data, &outcome); err != nil || outcome.Result != service.PeerDeleteResultDeleted {
		t.Fatalf("delete outcome = %+v err=%v, want deleted", outcome, err)
	}
}

package router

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

	"rustdesk-server/api/http/controller/admin"
	adminmy "rustdesk-server/api/http/controller/admin/my"
	controllerapi "rustdesk-server/api/http/controller/api"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
)

func TestStage4StoredPrincipalReuseAndDatabaseAvailability(t *testing.T) {
	h := newOrgHarness(t, true)
	org := h.createOrg("Stage4 Scope Reuse Org", 0)
	defaultGroup, _ := h.orgGroups(org.Id)
	user := h.createUserInGroup("scope-reuse-user", model.RoleSelfService, org.Id, model.OrgRoleMember, defaultGroup.Id)
	userToken := h.nativeToken(user)
	adminToken := "scope-reuse-admin-token"
	h.grantToken(user, adminToken)

	peerOne := &model.Peer{
		Id: "scope-reuse-peer-1", Uuid: deployTestUuid(0x31),
		Guid: strPtr(fmt.Sprintf("%032x", 0x9101)), MatchState: model.PeerMatchStateMatched,
		UserId: user.Id, GroupId: defaultGroup.Id, AssignmentState: model.PeerAssignmentStateVerified,
	}
	peerTwo := &model.Peer{
		Id: "scope-reuse-peer-2", Uuid: deployTestUuid(0x32),
		Guid: strPtr(fmt.Sprintf("%032x", 0x9102)), MatchState: model.PeerMatchStateMatched,
		UserId: user.Id, GroupId: defaultGroup.Id, AssignmentState: model.PeerAssignmentStateVerified,
	}
	for _, peer := range []*model.Peer{peerOne, peerTwo} {
		if err := h.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.db.Create(&model.UserToken{
			UserId: user.Id, Token: "session-" + peer.Id, DeviceUuid: peer.Uuid,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	armed := false
	failing := false
	singleUserQueries := 0
	singleOrgQueries := 0
	const queryCallback = "test:stage4_scope_route_query_guard"
	if err := h.db.Callback().Query().Before("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if failing {
			_ = tx.AddError(errors.New("injected query failure"))
		}
		if !armed {
			return
		}
		sqlText := tx.Statement.SQL.String()
		if !strings.Contains(sqlText, "SELECT *") {
			return
		}
		switch tx.Statement.Dest.(type) {
		case *model.User:
			singleUserQueries++
		case *model.Organization:
			singleOrgQueries++
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.db.Callback().Query().Remove(queryCallback) })

	armWith := func(c *gin.Context) {
		armed = true
		failing = false
		c.Next()
	}
	failAfter := func(c *gin.Context) {
		armed = true
		failing = true
		c.Next()
	}

	engine := gin.New()
	engine.POST("/api/ab/shared/profiles",
		middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(), armWith, (&controllerapi.Ab{}).SharedProfiles)
	engine.POST("/api/ab/peers",
		middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(), armWith, (&controllerapi.Ab{}).Peers)
	engine.POST("/api/admin/my/groupUsers",
		middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), armWith, (&admin.User{}).GroupUsersForShare)
	engine.POST("/api/admin/my/peer/delete",
		middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), armWith, (&adminmy.Peer{}).Delete)
	engine.POST("/api/admin/my/peer/batchDelete",
		middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), armWith, (&adminmy.Peer{}).BatchDelete)

	failEngine := gin.New()
	failEngine.POST("/api/ab/shared/profiles",
		middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(), failAfter, (&controllerapi.Ab{}).SharedProfiles)
	failEngine.POST("/api/ab/peers",
		middleware.RustAuth(), middleware.OrgShadow(), middleware.OrgScopeNative(), failAfter, (&controllerapi.Ab{}).Peers)
	failEngine.POST("/api/admin/my/groupUsers",
		middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), failAfter, (&admin.User{}).GroupUsersForShare)
	failEngine.POST("/api/admin/my/peer/delete",
		middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), failAfter, (&adminmy.Peer{}).Delete)
	failEngine.POST("/api/admin/my/peer/batchDelete",
		middleware.BackendUserAuth(), middleware.OrgShadow(), middleware.OrgScopeAdmin(), failAfter, (&adminmy.Peer{}).BatchDelete)

	request := func(t *testing.T, engine *gin.Engine, method, path, body string, headers map[string]string) (int, string) {
		t.Helper()
		armed = false
		failing = false
		singleUserQueries = 0
		singleOrgQueries = 0
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "203.0.113.99:4567"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, req)
		return recorder.Code, recorder.Body.String()
	}

	nativeHeaders := map[string]string{"Authorization": "Bearer " + userToken}
	adminHeaders := map[string]string{"api-token": adminToken}
	ownGuid := fmt.Sprintf("%d-%d-0", user.GroupId, user.Id)

	t.Run("stored principal reused without resolution query", func(t *testing.T) {
		status, body := request(t, engine, http.MethodPost, "/api/ab/shared/profiles", "", nativeHeaders)
		if status != http.StatusOK || singleUserQueries != 0 || singleOrgQueries != 0 {
			t.Fatalf("shared profiles status=%d queries user=%d org=%d body=%s",
				status, singleUserQueries, singleOrgQueries, body)
		}
		status, body = request(t, engine, http.MethodPost, "/api/ab/peers?ab="+ownGuid, "", nativeHeaders)
		if status != http.StatusOK || singleUserQueries != 0 || singleOrgQueries != 0 {
			t.Fatalf("peers status=%d queries user=%d org=%d body=%s",
				status, singleUserQueries, singleOrgQueries, body)
		}
		status, body = request(t, engine, http.MethodPost, "/api/admin/my/groupUsers", "", adminHeaders)
		if status != http.StatusOK || singleUserQueries != 0 || singleOrgQueries != 0 {
			t.Fatalf("my groupUsers status=%d queries user=%d org=%d body=%s",
				status, singleUserQueries, singleOrgQueries, body)
		}
		deleteBody := fmt.Sprintf(`{"row_id":%d}`, peerOne.RowId)
		status, body = request(t, engine, http.MethodPost, "/api/admin/my/peer/delete", deleteBody, adminHeaders)
		if status != http.StatusOK || singleUserQueries != 0 || singleOrgQueries != 0 {
			t.Fatalf("my peer delete status=%d queries user=%d org=%d body=%s",
				status, singleUserQueries, singleOrgQueries, body)
		}
		batchBody := fmt.Sprintf(`{"row_ids":[%d]}`, peerTwo.RowId)
		status, body = request(t, engine, http.MethodPost, "/api/admin/my/peer/batchDelete", batchBody, adminHeaders)
		if status != http.StatusOK || singleUserQueries != 0 || singleOrgQueries != 0 {
			t.Fatalf("my peer batchDelete status=%d queries user=%d org=%d body=%s",
				status, singleUserQueries, singleOrgQueries, body)
		}
	})

	t.Run("database failure after middleware returns availability", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			method  string
			path    string
			body    string
			headers map[string]string
			native  bool
		}{
			{"native shared profiles", http.MethodPost, "/api/ab/shared/profiles", "", nativeHeaders, true},
			{"native peers", http.MethodPost, "/api/ab/peers?ab=" + ownGuid, "", nativeHeaders, true},
			{"admin my group users", http.MethodPost, "/api/admin/my/groupUsers", "", adminHeaders, false},
			{"admin my peer delete", http.MethodPost, "/api/admin/my/peer/delete",
				fmt.Sprintf(`{"row_id":%d}`, peerOne.RowId), adminHeaders, false},
			{"admin my peer batch delete", http.MethodPost, "/api/admin/my/peer/batchDelete",
				fmt.Sprintf(`{"row_ids":[%d]}`, peerTwo.RowId), adminHeaders, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				status, body := request(t, failEngine, tc.method, tc.path, tc.body, tc.headers)
				if status < 500 || status > 599 || strings.Contains(body, "injected") {
					t.Fatalf("status=%d body=%s, want bounded 5xx availability", status, body)
				}
				if tc.native {
					if status != http.StatusServiceUnavailable || body != `{"error":"AuthDatabaseUnavailable"}` {
						t.Fatalf("native availability status=%d body=%s", status, body)
					}
					return
				}
				var payload struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}
				if err := json.Unmarshal([]byte(body), &payload); err != nil {
					t.Fatalf("decode admin availability %q: %v", body, err)
				}
				if payload.Code < 500 || payload.Message == "NoAccess" || payload.Message == "Operation failed" {
					t.Fatalf("admin availability = %+v body=%s", payload, body)
				}
			})
		}
	})
}

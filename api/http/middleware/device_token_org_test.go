package middleware

import (
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestDeviceTokenAuthOrganizationIsolation(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	if err := db.AutoMigrate(&model.Organization{}); err != nil {
		t.Fatalf("migrate organizations: %v", err)
	}
	service.Config.App.OrganizationsEnabled = true
	org := &model.Organization{Name: "Middleware Org"}
	disabledOrg := &model.Organization{Name: "Disabled Org"}
	for _, row := range []*model.Organization{org, disabledOrg} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}

	token, secret, err := service.AllService.DeviceTokenService.CreateInScope(
		service.Scope{OrgId: org.Id}, org.Id, "org-read",
		[]string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create org token: %v", err)
	}
	_, writeSecret, err := service.AllService.DeviceTokenService.CreateInScope(
		service.Scope{OrgId: org.Id}, org.Id, "org-write",
		[]string{model.DeviceTokenScopeDevicesWrite}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create write token: %v", err)
	}
	seedRaw := func(name string, orgID uint, revokedAt, expiresAt int64) string {
		t.Helper()
		rawSecret := model.DeviceTokenPrefix + name
		row := &model.DeviceApiToken{
			OrganizationId: orgID, Name: name,
			TokenHash: service.HashDeviceTokenSecret(rawSecret),
			Scopes:    model.DeviceTokenScopeDevicesRead,
			RevokedAt: revokedAt, ExpiresAt: expiresAt,
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed token %s: %v", name, err)
		}
		return rawSecret
	}
	now := time.Now().Unix()
	orgZeroSecret := seedRaw("org-zero", 0, 0, 0)
	disabledSecret := seedRaw("disabled-org", disabledOrg.Id, 0, 0)
	revokedSecret := seedRaw("revoked", org.Id, now, 0)
	expiredSecret := seedRaw("expired", org.Id, 0, now-1)
	missingOrgSecret := seedRaw("missing-org", 999999, 0, 0)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/device", DeviceTokenAuth(model.DeviceTokenScopeDevicesRead), func(c *gin.Context) {
		cur := service.AllService.DeviceTokenService.CurDeviceToken(c)
		scope, scopeErr := service.AllService.DeviceTokenService.CurDeviceTokenScope(c)
		reqScope, reqErr := RequestScope(c)
		if cur == nil || scopeErr != nil || reqErr != nil ||
			scope.OrgId != org.Id || reqScope.OrgId != org.Id || cur.OrganizationId != org.Id {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusOK)
	})
	engine.GET("/write", DeviceTokenAuth(model.DeviceTokenScopeDevicesWrite), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	for _, tc := range []struct {
		name   string
		header string
		value  string
		path   string
		want   int
	}{
		{"org token", "Authorization", "Bearer " + secret, "/device", http.StatusOK},
		{"org zero token", "Authorization", "Bearer " + orgZeroSecret, "/device", http.StatusUnauthorized},
		{"disabled org token", "Authorization", "Bearer " + disabledSecret, "/device", http.StatusUnauthorized},
		{"missing org token", "Authorization", "Bearer " + missingOrgSecret, "/device", http.StatusUnauthorized},
		{"revoked token", "Authorization", "Bearer " + revokedSecret, "/device", http.StatusUnauthorized},
		{"expired token", "Authorization", "Bearer " + expiredSecret, "/device", http.StatusUnauthorized},
		{"unknown token", "Authorization", "Bearer " + model.DeviceTokenPrefix + "unknown", "/device", http.StatusUnauthorized},
		{"read scope on write", "Authorization", "Bearer " + secret, "/write", http.StatusForbidden},
		{"write scope on write", "Authorization", "Bearer " + writeSecret, "/write", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := serveAuthRequest(engine, tc.path, tc.header, tc.value)
			if recorder.Code != tc.want {
				t.Fatalf("status = %d, want %d body=%s", recorder.Code, tc.want, recorder.Body.String())
			}
			if tc.want == http.StatusUnauthorized && recorder.Body.String() != `{"error":"Unauthorized"}` {
				t.Fatalf("unauthorized body = %q", recorder.Body.String())
			}
		})
	}
	var stored model.DeviceApiToken
	if err := db.First(&stored, token.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.LastUsedAt == 0 {
		t.Fatal("valid org token did not update last_used_at")
	}
	for _, name := range []string{"org-zero", "disabled-org", "missing-org", "revoked", "expired"} {
		var row model.DeviceApiToken
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.LastUsedAt != 0 {
			t.Fatalf("rejected token %s updated last_used_at: %+v", name, row)
		}
	}
}

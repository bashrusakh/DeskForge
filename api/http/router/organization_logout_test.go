package router

import (
	"net/http"
	"testing"

	"rustdesk-server/api/model"
)

func TestOrgZeroSelfServiceLogoutIgnoresOrganizationScope(t *testing.T) {
	h := newOrgStage4Harness(t, true)

	t.Run("admin", func(t *testing.T) {
		user := h.createUser("logout-admin-zero", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		const token = "org-zero-admin-logout-token"
		h.grantToken(user, token)
		status, envelope, raw := h.request(token, http.MethodPost, "/api/admin/logout", "", nil)
		if status != http.StatusOK || envelope.Code != 0 {
			t.Fatalf("admin logout status=%d code=%d raw=%s", status, envelope.Code, raw)
		}
		var remaining int64
		if err := h.db.Model(&model.UserToken{}).Where("token = ?", token).Count(&remaining).Error; err != nil || remaining != 0 {
			t.Fatalf("admin logout token rows=%d err=%v, want 0", remaining, err)
		}
	})

	t.Run("native", func(t *testing.T) {
		user := h.createUser("logout-native-zero", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		token := h.nativeToken(user)
		status, raw, _ := h.callNative(token, http.MethodPost, "/api/logout", "", nil)
		if status != http.StatusOK {
			t.Fatalf("native logout status=%d raw=%s", status, raw)
		}
		var remaining int64
		if err := h.db.Model(&model.UserToken{}).Where("token = ?", token).Count(&remaining).Error; err != nil || remaining != 0 {
			t.Fatalf("native logout token rows=%d err=%v, want 0", remaining, err)
		}
	})

	// Keep the authenticated boundary intact: both routes still require a valid
	// token and are not public.
	if status, _, _ := h.callNative("", http.MethodPost, "/api/logout", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated native logout status=%d, want 401", status)
	}
	status, envelope, raw := h.request("", http.MethodPost, "/api/admin/logout", "", nil)
	if status != http.StatusOK || envelope.Code != 403 {
		t.Fatalf("unauthenticated admin logout status=%d code=%d raw=%s", status, envelope.Code, raw)
	}
}

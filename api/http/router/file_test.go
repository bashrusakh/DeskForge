package router

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestFileBindLocalUploadOnly keeps the removed OSS routes absent and pins the
// PNG upload guard: only the administrator role reaches the handler, which
// writes into the public upload directory.
func TestFileBindLocalUploadOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldPath := global.Config.Gin.ResourcesPath
	t.Cleanup(func() { global.Config.Gin.ResourcesPath = oldPath })
	oldServices := service.AllService
	t.Cleanup(func() { service.AllService = oldServices })
	service.AllService = &service.Service{UserService: &service.UserService{}}
	oldLocalizer, oldLogger := global.Localizer, global.Logger
	t.Cleanup(func() { global.Localizer, global.Logger = oldLocalizer, oldLogger })
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English, &i18n.Message{ID: "NoAccess", Other: "No access"}); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	global.Logger = slog.New(slog.DiscardHandler)

	router := gin.New()
	FileBind(router.Group("/api/admin"))
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/admin/file/oss_token"},
		{http.MethodPost, "/api/admin/file/notify"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: status = %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	var asset bytes.Buffer
	if err := png.Encode(&asset, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	upload := func(t *testing.T, role model.Role) (int, string, string) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", "branding.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(asset.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}

		engine := gin.New()
		engine.Use(func(c *gin.Context) {
			c.Set("curUser", &model.User{Id: 1, Role: role, Status: model.COMMON_STATUS_ENABLE})
			c.Next()
		})
		FileBind(engine.Group("/api/admin"))
		req := httptest.NewRequest(http.MethodPost, "/api/admin/file/upload", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		var result struct {
			Code int `json:"code"`
			Data struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatalf("role %q: invalid envelope %q: %v", role, rec.Body.String(), err)
		}
		return result.Code, result.Data.URL, rec.Body.String()
	}

	for _, tc := range []struct {
		role    model.Role
		allowed bool
	}{
		{model.RoleAdmin, true},
		{model.RoleOperator, false},
		{model.RoleAuditor, false},
		{model.RoleSelfService, false},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			root := t.TempDir()
			global.Config.Gin.ResourcesPath = root
			code, url, body := upload(t, tc.role)
			if !tc.allowed {
				if code != 403 {
					t.Fatalf("role %q upload code = %d, want the 403 guard (%s)", tc.role, code, body)
				}
				if stored, _ := filepath.Glob(filepath.Join(root, "public", "upload", "*", "*.png")); len(stored) != 0 {
					t.Fatalf("role %q wrote an upload: %v", tc.role, stored)
				}
				return
			}
			if code != 0 || !strings.HasPrefix(url, "/upload/") || !strings.HasSuffix(url, ".png") {
				t.Fatalf("unexpected upload response: %s", body)
			}
			stored, err := os.ReadFile(filepath.Join(root, "public", strings.TrimPrefix(url, "/")))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(stored, asset.Bytes()) {
				t.Fatal("stored PNG differs from uploaded asset")
			}
		})
	}
}

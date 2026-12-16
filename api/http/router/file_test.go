package router

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
)

func TestFileBindLocalUploadOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	old := global.Config.Gin.ResourcesPath
	global.Config.Gin.ResourcesPath = root
	t.Cleanup(func() { global.Config.Gin.ResourcesPath = old })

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
	req := httptest.NewRequest(http.MethodPost, "/api/admin/file/upload", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var result struct {
		Code int `json:"code"`
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || result.Code != 0 ||
		!strings.HasPrefix(result.Data.URL, "/upload/") || !strings.HasSuffix(result.Data.URL, ".png") {
		t.Fatalf("unexpected upload response: %s", rec.Body.String())
	}
	stored, err := os.ReadFile(filepath.Join(root, "public", strings.TrimPrefix(result.Data.URL, "/")))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, asset.Bytes()) {
		t.Fatal("stored PNG differs from uploaded asset")
	}
}

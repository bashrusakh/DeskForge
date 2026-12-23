package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

// TestDoctorEndpointReportsTheDeploymentWithoutSecrets proves the admin
// endpoint returns the doctor report and never an environment value.
func TestDoctorEndpointReportsTheDeploymentWithoutSecrets(t *testing.T) {
	const secretValue = "an-environment-value-that-must-not-leak"
	t.Setenv("RUSTDESK_API_JWT_KEY", secretValue)
	t.Setenv("SECRET_ENCRYPTION_KEY", secretValue)

	previousConfig := global.Config
	previousServices := service.AllService
	t.Cleanup(func() {
		global.Config = previousConfig
		service.AllService = previousServices
	})
	global.Config.App.WebClient = 1
	global.Config.Jwt.Key = secretValue
	service.AllService = &service.Service{AppService: &service.AppService{}}

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/admin/config/doctor", nil)
	(&Config{}).Doctor(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if strings.Contains(body, secretValue) {
		t.Fatalf("the doctor response leaked an environment value: %s", body)
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Environment []struct {
				Name string `json:"name"`
				Set  bool   `json:"set"`
			} `json:"environment"`
			Features []struct {
				ID       string `json:"id"`
				Severity string `json:"severity"`
			} `json:"features"`
			Summary struct {
				Errors int `json:"errors"`
			} `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid response: %v", err)
	}
	if payload.Code != 0 {
		t.Fatalf("envelope code = %d, want 0", payload.Code)
	}
	if len(payload.Data.Environment) == 0 {
		t.Fatal("the report has no environment section")
	}
	found := false
	for _, entry := range payload.Data.Environment {
		if entry.Name == "RUSTDESK_API_JWT_KEY" {
			found = true
			if !entry.Set {
				t.Fatal("the JWT key setting was not reported as set")
			}
		}
	}
	if !found {
		t.Fatal("the JWT key setting is missing from the environment section")
	}
}

// TestUpdateCheckEndpointUsesTheInjectedFetcher proves the explicit update
// check reads the published manifest through the injected fetch layer and
// answers with the release identity.
func TestUpdateCheckEndpointUsesTheInjectedFetcher(t *testing.T) {
	previous := releaseManifestFetcher
	t.Cleanup(func() { releaseManifestFetcher = previous })
	releaseManifestFetcher = func(context.Context, string) ([]byte, error) {
		return []byte(`{
			"manifest_version": 1,
			"release": {
				"tag": "v9.9.9",
				"version": "9.9.9",
				"commit": "1111111111111111111111111111111111111111",
				"channel": "stable",
				"release_notes_url": "https://github.com/bashrusakh/DeskForge/releases/tag/v9.9.9"
			},
			"database": {"schema_version": 310, "irreversible_migrations": []},
			"env_schema": [],
			"compose": {},
			"advisories": []
		}`), nil
	}

	previousServices := service.AllService
	t.Cleanup(func() { service.AllService = previousServices })
	service.AllService = &service.Service{AppService: &service.AppService{}}

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/admin/config/update_check", nil)
	(&Config{}).UpdateCheck(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Data struct {
			Status          string `json:"status"`
			Available       bool   `json:"available"`
			ReleaseNotesURL string `json:"release_notes_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid response: %v", err)
	}
	if payload.Data.Status == "" {
		t.Fatal("the update check returned no status")
	}
	if payload.Data.ReleaseNotesURL != "https://github.com/bashrusakh/DeskForge/releases/tag/v9.9.9" {
		t.Fatalf("release notes url = %q", payload.Data.ReleaseNotesURL)
	}
}

package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMFAOpenAPIContract(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	type spec struct {
		Paths      map[string]any `json:"paths" yaml:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas" yaml:"schemas"`
		} `json:"components" yaml:"components"`
	}
	var document, embedded, yamlDoc spec
	var generated *spec
	if root := os.Getenv("DESKFORGE_OPENAPI_GENERATED"); root != "" {
		data, err := os.ReadFile(filepath.Join(root, "admin", "admin_openapi.json"))
		if err != nil {
			t.Fatal(err)
		}
		generated = new(spec)
		if err := json.Unmarshal(data, generated); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.Unmarshal(read("admin_openapi.json"), &document); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(OpenAPIDoc, &embedded); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(read("admin_openapi.yaml"), &yamlDoc); err != nil {
		t.Fatal(err)
	}
	compare := func(name string, want, goDoc, yamlDoc any) {
		t.Helper()
		if want == nil || !reflect.DeepEqual(want, goDoc) || !reflect.DeepEqual(want, yamlDoc) {
			t.Errorf("missing or inconsistent OpenAPI entry %s", name)
		}
	}
	for _, path := range []string{
		"/admin/login", "/admin/oidc/auth-query", "/admin/login/2fa",
		"/admin/user/2fa", "/admin/user/2fa/setup", "/admin/user/2fa/enable",
		"/admin/user/2fa/disable", "/admin/user/2fa/recovery",
	} {
		compare(path, document.Paths[path], embedded.Paths[path], yamlDoc.Paths[path])
		if generated != nil && !reflect.DeepEqual(document.Paths[path], generated.Paths[path]) {
			t.Errorf("generated OpenAPI path %s differs: checked in=%v generated=%v", path, document.Paths[path], generated.Paths[path])
		}
	}
	for _, name := range []string{
		"admin.LoginResult", "admin.MFAVerifyForm", "admin.MFAEnableForm",
		"admin.MFAStatusPayload", "admin.MFARecoveryPayload", "service.MFAEnrollment",
		"admin.MFAEnrollmentPayload", "admin.MFAVerifyResult",
	} {
		compare(name, document.Components.Schemas[name], embedded.Components.Schemas[name], yamlDoc.Components.Schemas[name])
		if generated != nil && !reflect.DeepEqual(document.Components.Schemas[name], generated.Components.Schemas[name]) {
			t.Errorf("generated OpenAPI schema %s differs: checked in=%v generated=%v", name, document.Components.Schemas[name], generated.Components.Schemas[name])
		}
	}
}

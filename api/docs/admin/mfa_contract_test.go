package admin

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMFASwaggerContract(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	type spec struct {
		Paths       map[string]any `json:"paths" yaml:"paths"`
		Definitions map[string]any `json:"definitions" yaml:"definitions"`
	}
	var document, embedded, yamlDoc spec
	if err := json.Unmarshal(read("admin_swagger.json"), &document); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(SwaggerInfoadmin.ReadDoc()), &embedded); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(read("admin_swagger.yaml"), &yamlDoc); err != nil {
		t.Fatal(err)
	}
	compare := func(name string, want, goDoc, yamlDoc any) {
		t.Helper()
		if want == nil || !reflect.DeepEqual(want, goDoc) || !reflect.DeepEqual(want, yamlDoc) {
			t.Errorf("missing or inconsistent Swagger entry %s", name)
		}
	}
	for _, path := range []string{
		"/admin/login", "/admin/oidc/auth-query", "/admin/login/2fa",
		"/admin/user/2fa", "/admin/user/2fa/setup", "/admin/user/2fa/enable",
		"/admin/user/2fa/disable", "/admin/user/2fa/recovery",
	} {
		compare(path, document.Paths[path], embedded.Paths[path], yamlDoc.Paths[path])
	}
	for _, name := range []string{
		"admin.LoginResult", "admin.MFAVerifyForm", "admin.MFAEnableForm",
		"admin.MFAStatusPayload", "admin.MFARecoveryPayload", "service.MFAEnrollment",
		"admin.MFAEnrollmentPayload", "admin.MFAVerifyResult",
	} {
		compare(name, document.Definitions[name], embedded.Definitions[name], yamlDoc.Definitions[name])
	}
}

package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNativeMFASwaggerContract(t *testing.T) {
	type spec struct {
		Paths       map[string]any `json:"paths" yaml:"paths"`
		Definitions map[string]any `json:"definitions" yaml:"definitions"`
	}
	var document, embedded, yamlDoc spec
	var generated *spec
	if root := os.Getenv("DESKFORGE_SWAGGER_GENERATED"); root != "" {
		data, err := os.ReadFile(filepath.Join(root, "api", "api_swagger.json"))
		if err != nil {
			t.Fatal(err)
		}
		generated = new(spec)
		if err := json.Unmarshal(data, generated); err != nil {
			t.Fatal(err)
		}
	}
	j, err := os.ReadFile("api_swagger.json")
	if err != nil {
		t.Fatal(err)
	}
	y, err := os.ReadFile("api_swagger.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(j, &document); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(SwaggerInfoapi.ReadDoc()), &embedded); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(y, &yamlDoc); err != nil {
		t.Fatal(err)
	}
	for _, values := range [][3]any{
		{document.Paths["/login"], embedded.Paths["/login"], yamlDoc.Paths["/login"]},
		{document.Definitions["api.LoginRequest"], embedded.Definitions["api.LoginRequest"], yamlDoc.Definitions["api.LoginRequest"]},
	} {
		if values[0] == nil || !reflect.DeepEqual(values[0], values[1]) || !reflect.DeepEqual(values[0], values[2]) {
			// JSON and YAML decode numeric constraints into different Go types.
			a, _ := json.Marshal(values[0])
			b, _ := json.Marshal(values[1])
			c, _ := json.Marshal(values[2])
			if values[0] == nil || string(a) != string(b) || string(a) != string(c) {
				t.Fatal("inconsistent native login Swagger contract")
			}
		}
	}
	if generated != nil {
		for _, pair := range [][2]any{
			{document.Paths["/login"], generated.Paths["/login"]},
			{document.Definitions["api.LoginRequest"], generated.Definitions["api.LoginRequest"]},
			{document.Definitions["api.LoginRes"], generated.Definitions["api.LoginRes"]},
		} {
			if pair[0] == nil || !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("generated native MFA Swagger contract differs: checked in=%v generated=%v", pair[0], pair[1])
			}
		}
	}
	schema := document.Definitions["api.LoginRequest"].(map[string]any)
	if _, exists := schema["required"]; exists {
		t.Fatal("MFA completion must not require password credentials")
	}
	properties := schema["properties"].(map[string]any)
	for _, name := range []string{"type", "secret", "tfaCode", "username", "password"} {
		if properties[name] == nil {
			t.Fatalf("missing property %s", name)
		}
	}
}

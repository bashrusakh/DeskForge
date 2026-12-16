package api

import (
	"encoding/json"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNativeEndpointSwaggerContract(t *testing.T) {
	type spec struct {
		Paths map[string]map[string]any `json:"paths" yaml:"paths"`
	}
	var document, embedded, yamlDoc spec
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

	for name, doc := range map[string]spec{"JSON": document, "embedded": embedded, "YAML": yamlDoc} {
		for _, path := range []string{
			"/user/info", "/oauth/callback", "/oauth/login", "/oauth/msg",
			"/oidc/login", "/server-config-v2",
		} {
			if _, exists := doc.Paths[path]; exists {
				t.Errorf("%s still documents retired path %s", name, path)
			}
		}
		for path, method := range map[string]string{
			"/currentUser": "post", "/login": "post", "/logout": "post",
			"/oidc/auth": "post", "/oidc/auth-query": "get",
			"/oidc/callback": "get", "/oidc/msg": "get",
			"/server-config": "post", "/shared-peer": "post",
			"/": "get", "/version": "get",
		} {
			if doc.Paths[path][method] == nil {
				t.Errorf("%s missing %s %s", name, method, path)
			}
		}
	}
}

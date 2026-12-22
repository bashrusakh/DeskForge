package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestModernAddressBookOpenAPIContract(t *testing.T) {
	type spec struct {
		Paths      map[string]map[string]any `json:"paths" yaml:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas" yaml:"schemas"`
		} `json:"components" yaml:"components"`
	}
	j, err := os.ReadFile("api_openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	y, err := os.ReadFile("api_openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file, embedded, yamlDoc spec
	if err := json.Unmarshal(j, &file); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(OpenAPIDoc, &embedded); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(y, &yamlDoc); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []spec{file, embedded, yamlDoc} {
		for path, fields := range map[string][]string{
			"/ab/peers":    {"hash", "password", "HTTP 500"},
			"/shared-peer": {"peer.tmppwd", "nonzero response code"},
		} {
			operation, ok := doc.Paths[path]["post"].(map[string]any)
			if !ok {
				t.Fatalf("missing credential handoff operation %s", path)
			}
			description, _ := operation["description"].(string)
			for _, field := range fields {
				if !strings.Contains(description, field) {
					t.Fatalf("missing credential handoff documentation %s: %s", path, field)
				}
			}
		}
		if _, ok := doc.Paths["/ab"]; ok {
			t.Fatal("legacy snapshot route is documented")
		}
		if _, ok := doc.Components.Schemas["api.AddressBookForm"]; ok {
			t.Fatal("legacy snapshot form is documented")
		}
		for path, method := range map[string]string{
			"/ab/personal":           "post",
			"/ab/settings":           "post",
			"/ab/shared/profiles":    "post",
			"/ab/peers":              "post",
			"/ab/tags/{guid}":        "post",
			"/ab/peer/add/{guid}":    "post",
			"/ab/peer/update/{guid}": "put",
			"/ab/peer/{guid}":        "delete",
			"/ab/tag/add/{guid}":     "post",
			"/ab/tag/rename/{guid}":  "put",
			"/ab/tag/update/{guid}":  "put",
			"/ab/tag/{guid}":         "delete",
		} {
			if doc.Paths[path][method] == nil {
				t.Fatalf("missing modern route %s %s", method, path)
			}
		}
	}
}

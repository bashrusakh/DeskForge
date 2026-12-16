package api

import (
	"encoding/json"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestModernAddressBookSwaggerContract(t *testing.T) {
	type spec struct {
		Paths       map[string]map[string]any `json:"paths" yaml:"paths"`
		Definitions map[string]any            `json:"definitions" yaml:"definitions"`
	}
	j, err := os.ReadFile("api_swagger.json")
	if err != nil {
		t.Fatal(err)
	}
	y, err := os.ReadFile("api_swagger.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file, embedded, yamlDoc spec
	if err := json.Unmarshal(j, &file); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(SwaggerInfoapi.ReadDoc()), &embedded); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(y, &yamlDoc); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []spec{file, embedded, yamlDoc} {
		if _, ok := doc.Paths["/ab"]; ok {
			t.Fatal("legacy snapshot route is documented")
		}
		if _, ok := doc.Definitions["api.AddressBookForm"]; ok {
			t.Fatal("legacy snapshot form is documented")
		}
		for path, method := range map[string]string{
			"/ab/personal":              "post",
			"/ab/settings":              "post",
			"/ab/shared/profiles":       "post",
			"/ab/peers":                 "post",
			"/ab/tags/{guid}":           "post",
			"/ab/peer/add/{guid}":       "post",
			"/ab/peer/update/{guid}":    "put",
			"/ab/peer/{guid}":           "delete",
			"/ab/tag/add/{guid}":        "post",
			"/ab/tag/rename/{guid}":     "put",
			"/ab/tag/update/{guid}":     "put",
			"/ab/tag/{guid}":            "delete",
		} {
			if doc.Paths[path][method] == nil {
				t.Fatalf("missing modern route %s %s", method, path)
			}
		}
	}
}

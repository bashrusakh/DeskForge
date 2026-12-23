package main

import (
	"path/filepath"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func TestDeriveOperationID(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "/", want: "Root"},
		{path: "", want: "Root"},
		{path: "/{id}", want: "Root"},
		{path: "/shared-peer", want: "SharedPeer"},
		{path: "/admin/address_book/list", want: "AdminAddressBookList"},
		{path: "/ab/peer/add/{guid}", want: "AbPeerAdd"},
		{path: "/admin/user/detail/{id}", want: "AdminUserDetail"},
		{path: "/admin/custom_build/public/download/{key}", want: "AdminCustomBuildPublicDownload"},
		{path: "/admin/user/2fa", want: "AdminUser2fa"},
		{path: "/admin/login-options", want: "AdminLoginOptions"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			if got := deriveOperationID(test.path); got != test.want {
				t.Errorf("deriveOperationID(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}

type operationSpec struct {
	method string
	path   string
	id     string
}

func buildDocument(specs []operationSpec) *openapi3.T {
	document := &openapi3.T{OpenAPI: "3.0.3", Paths: openapi3.NewPaths()}
	for _, spec := range specs {
		item := document.Paths.Value(spec.path)
		if item == nil {
			item = &openapi3.PathItem{}
			document.Paths.Set(spec.path, item)
		}
		item.SetOperation(spec.method, &openapi3.Operation{OperationID: spec.id})
	}
	return document
}

func operationIDs(document *openapi3.T) map[string]string {
	ids := make(map[string]string)
	for path, item := range document.Paths.Map() {
		for method, operation := range item.Operations() {
			ids[method+" "+path] = operation.OperationID
		}
	}
	return ids
}

func TestAssignOperationIDs(t *testing.T) {
	tests := []struct {
		name    string
		specs   []operationSpec
		wantIDs map[string]string
		wantErr string
	}{
		{
			name: "preserves explicit IDs and derives the rest",
			specs: []operationSpec{
				{method: "GET", path: "/users", id: "ListUsers"},
				{method: "POST", path: "/users"},
				{method: "GET", path: "/ab/peer/{guid}"},
				{method: "GET", path: "/"},
			},
			wantIDs: map[string]string{
				"GET /users":          "ListUsers",
				"POST /users":         "Users",
				"GET /ab/peer/{guid}": "AbPeer",
				"GET /":               "Root",
			},
		},
		{
			name: "same path with different methods collides",
			specs: []operationSpec{
				{method: "GET", path: "/admin/user/list"},
				{method: "POST", path: "/admin/user/list"},
			},
			wantErr: `duplicate operationId: "AdminUserList" (GET /admin/user/list, POST /admin/user/list)`,
		},
		{
			name: "path parameters collapse into one ID",
			specs: []operationSpec{
				{method: "GET", path: "/admin/user/detail/{id}"},
				{method: "POST", path: "/admin/user/detail/{guid}"},
			},
			wantErr: `duplicate operationId: "AdminUserDetail" (GET /admin/user/detail/{id}, POST /admin/user/detail/{guid})`,
		},
		{
			name: "explicit IDs collide",
			specs: []operationSpec{
				{method: "GET", path: "/a", id: "Shared"},
				{method: "POST", path: "/b", id: "Shared"},
			},
			wantErr: `duplicate operationId: "Shared" (GET /a, POST /b)`,
		},
		{
			name: "explicit ID collides with derived ID",
			specs: []operationSpec{
				{method: "GET", path: "/users", id: "Users"},
				{method: "POST", path: "/users"},
			},
			wantErr: `duplicate operationId: "Users" (GET /users, POST /users)`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := buildDocument(test.specs)
			err := assignOperationIDs(document)
			if test.wantErr != "" {
				if err == nil {
					t.Fatalf("assignOperationIDs() = nil, want error %q", test.wantErr)
				}
				if err.Error() != test.wantErr {
					t.Fatalf("assignOperationIDs() error = %q, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("assignOperationIDs() error = %v", err)
			}
			got := operationIDs(document)
			for endpoint, want := range test.wantIDs {
				if got[endpoint] != want {
					t.Errorf("%s operationId = %q, want %q", endpoint, got[endpoint], want)
				}
			}
		})
	}
}

func TestNormalizeBinaryErrorResponses(t *testing.T) {
	binarySchema := openapi3.NewSchemaRef("", openapi3.NewStringSchema().WithFormat("binary"))
	objectSchema := openapi3.NewSchemaRef("", openapi3.NewObjectSchema())
	jsonSchema := openapi3.NewSchemaRef("", openapi3.NewStringSchema())
	download := &openapi3.Operation{Responses: openapi3.NewResponsesWithCapacity(4)}
	download.AddResponse(200, &openapi3.Response{
		Content: openapi3.Content{"application/zip": {Schema: binarySchema}},
	})
	download.AddResponse(400, &openapi3.Response{
		Content: openapi3.Content{
			"application/json": {Schema: jsonSchema},
			"application/zip":  {Schema: objectSchema},
		},
	})
	download.AddResponse(409, &openapi3.Response{
		Content: openapi3.Content{"application/zip": {Schema: objectSchema}},
	})
	download.AddResponse(416, &openapi3.Response{
		Content: openapi3.Content{"application/zip": {Schema: objectSchema}},
	})
	script := &openapi3.Operation{Responses: openapi3.NewResponsesWithCapacity(1)}
	script.AddResponse(200, &openapi3.Response{
		Content: openapi3.Content{"application/javascript": {Schema: openapi3.NewSchemaRef("", openapi3.NewStringSchema())}},
	})
	document := &openapi3.T{OpenAPI: "3.0.3", Paths: openapi3.NewPaths()}
	document.Paths.Set("/download/{id}", &openapi3.PathItem{Get: download})
	document.Paths.Set("/msg", &openapi3.PathItem{Get: script})

	normalizeBinaryErrorResponses(document)

	if got := download.Responses.Value("200").Value.Content; got["application/zip"] == nil || got["application/json"] != nil {
		t.Errorf("success content = %v, want the ZIP body unchanged", got)
	}
	for _, code := range []string{"409", "416"} {
		got := download.Responses.Value(code).Value.Content
		if got["application/json"] == nil || got["application/zip"] != nil {
			t.Errorf("%s content = %v, want JSON error envelope", code, got)
		}
	}
	if got := download.Responses.Value("400").Value.Content; got["application/json"].Schema != jsonSchema {
		t.Errorf("400 content = %v, want the existing JSON media type preserved", got)
	}
	if got := script.Responses.Value("200").Value.Content; got["application/javascript"] == nil || got["application/json"] != nil {
		t.Errorf("script content = %v, want the success media type unchanged", got)
	}
}

// TestNormalizeTimestampFormats proves that the generator publishes the
// timestamp contract on the model timestamp properties.
func TestNormalizeTimestampFormats(t *testing.T) {
	stamp := openapi3.NewStringSchema()
	other := openapi3.NewStringSchema()
	number := openapi3.NewIntegerSchema()
	model := openapi3.NewObjectSchema()
	model.Properties = map[string]*openapi3.SchemaRef{
		"created_at": {Value: stamp},
		"updated_at": {Value: other},
		"expires_at": {Value: number},
	}
	document := &openapi3.T{
		OpenAPI: "3.0.3",
		Paths:   openapi3.NewPaths(),
		Components: &openapi3.Components{Schemas: openapi3.Schemas{
			"model.LoginLog": {Value: model},
		}},
	}

	normalizeTimestampFormats(document)

	for _, name := range []string{"created_at", "updated_at"} {
		property := model.Properties[name].Value
		if property.Format != "date-time" {
			t.Errorf("%s format = %q, want date-time", name, property.Format)
		}
	}
	if format := model.Properties["expires_at"].Value.Format; format != "" {
		t.Errorf("expires_at format = %q, want it left alone", format)
	}
}

// TestCheckedInDocumentsDeclareTimestampFormat guards the generated documents
// that the TypeScript client is built from: the model timestamps are
// RFC3339 date-time strings.
func TestCheckedInDocumentsDeclareTimestampFormat(t *testing.T) {
	for _, name := range []string{"api", "admin"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "..", "docs", name, name+"_openapi.json")
			document, err := openapi3.NewLoader().LoadFromFile(path)
			if err != nil {
				t.Fatalf("load %s: %v", path, err)
			}
			timestamps := 0
			for schemaName, schema := range document.Components.Schemas {
				for property, value := range schema.Value.Properties {
					if property != "created_at" && property != "updated_at" {
						continue
					}
					if !value.Value.Type.Is("string") {
						continue
					}
					timestamps++
					if value.Value.Format != "date-time" {
						t.Errorf("%s.%s format = %q, want date-time", schemaName, property, value.Value.Format)
					}
				}
			}
			if timestamps == 0 {
				t.Fatalf("%s declares no timestamp properties", path)
			}
		})
	}
}

// TestCheckedInDocumentsHaveOperationIDs guards the generated documents that
// the TypeScript client is built from.
func TestCheckedInDocumentsHaveOperationIDs(t *testing.T) {
	for _, name := range []string{"api", "admin"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "..", "docs", name, name+"_openapi.json")
			document, err := openapi3.NewLoader().LoadFromFile(path)
			if err != nil {
				t.Fatalf("load %s: %v", path, err)
			}
			operations := 0
			owners := make(map[string]string)
			for path, item := range document.Paths.Map() {
				for method, operation := range item.Operations() {
					operations++
					endpoint := method + " " + path
					if operation.OperationID == "" {
						t.Errorf("%s has no operationId", endpoint)
						continue
					}
					if other, ok := owners[operation.OperationID]; ok {
						t.Errorf("%s and %s share operationId %q", other, endpoint, operation.OperationID)
					}
					owners[operation.OperationID] = endpoint
				}
			}
			if operations == 0 {
				t.Fatal("document has no operations")
			}
		})
	}
}

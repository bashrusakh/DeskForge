package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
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

// modelDefinitions holds the parsed api/model package: the declared types and
// the struct definitions whose custom_types.AutoTime fields publish the
// timestamp contract.
type modelDefinitions struct {
	types   map[string]bool
	structs map[string]*ast.StructType
}

// parseModelDefinitions parses the api/model package next to the api module.
// The generator publishes the timestamp contract by property name, so the
// generated documents are cross-checked against these definitions instead of
// a hand-maintained list of schema names.
func parseModelDefinitions(t *testing.T) modelDefinitions {
	t.Helper()
	directory := filepath.Join("..", "..", "model")
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read %s: %v", directory, err)
	}
	definitions := modelDefinitions{types: map[string]bool{}, structs: map[string]*ast.StructType{}}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(directory, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, declaration := range file.Decls {
			generic, ok := declaration.(*ast.GenDecl)
			if !ok || generic.Tok != token.TYPE {
				continue
			}
			for _, spec := range generic.Specs {
				typeSpec, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				definitions.types[typeSpec.Name.Name] = true
				if structure, ok := typeSpec.Type.(*ast.StructType); ok {
					definitions.structs[typeSpec.Name.Name] = structure
				}
			}
		}
	}
	return definitions
}

// timestampProperties returns the JSON names of the custom_types.AutoTime
// fields of a model struct. Embedded structs of the same package are
// followed, so a model that embeds TimeModel inherits its timestamps.
func (d modelDefinitions) timestampProperties(typeName string) map[string]bool {
	names := map[string]bool{}
	d.collectTimestampProperties(typeName, names, map[string]bool{})
	return names
}

func (d modelDefinitions) collectTimestampProperties(typeName string, names, visiting map[string]bool) {
	if visiting[typeName] {
		return
	}
	visiting[typeName] = true
	structure, ok := d.structs[typeName]
	if !ok {
		return
	}
	for _, field := range structure.Fields.List {
		if len(field.Names) == 0 {
			// An embedded struct contributes its own timestamp fields.
			d.collectTimestampProperties(embeddedTypeName(field.Type), names, visiting)
			continue
		}
		if !isAutoTimeType(field.Type) {
			continue
		}
		for _, fieldName := range field.Names {
			if name, published := jsonFieldName(fieldName, field.Tag); published {
				names[name] = true
			}
		}
	}
}

// embeddedTypeName returns the type name of an embedded field, or an empty
// name when the field is not an embedded struct of the model package.
func embeddedTypeName(expression ast.Expr) string {
	switch embedded := expression.(type) {
	case *ast.Ident:
		return embedded.Name
	case *ast.StarExpr:
		if pointer, ok := embedded.X.(*ast.Ident); ok {
			return pointer.Name
		}
	}
	return ""
}

// isAutoTimeType reports whether the field type is custom_types.AutoTime.
func isAutoTimeType(expression ast.Expr) bool {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	packageName, ok := selector.X.(*ast.Ident)
	return ok && packageName.Name == "custom_types" && selector.Sel.Name == "AutoTime"
}

// jsonFieldName returns the name a model field is published under, and
// whether it is published at all.
func jsonFieldName(field *ast.Ident, tag *ast.BasicLit) (string, bool) {
	if tag == nil {
		return field.Name, true
	}
	value, err := strconv.Unquote(tag.Value)
	if err != nil {
		return field.Name, true
	}
	published, ok := reflect.StructTag(value).Lookup("json")
	if !ok {
		return field.Name, true
	}
	name, _, _ := strings.Cut(published, ",")
	switch name {
	case "-":
		return "", false
	case "":
		return field.Name, true
	}
	return name, true
}

// TestGeneratedTimestampFormatsMatchTheModelDefinitions guards the published
// timestamp contract in both directions: every property published as
// format: date-time must be a custom_types.AutoTime field of its model, and
// every custom_types.AutoTime field must be published as such. The generator
// applies the format by property name, so a model that adds a plain string
// field named like a timestamp would otherwise be published with a wrong
// contract.
func TestGeneratedTimestampFormatsMatchTheModelDefinitions(t *testing.T) {
	definitions := parseModelDefinitions(t)
	declared := map[string]bool{}
	for typeName := range definitions.structs {
		for name := range definitions.timestampProperties(typeName) {
			declared[name] = true
		}
	}
	for name := range declared {
		if !timestampProperties[name] {
			t.Errorf("the generator does not publish the model timestamp property %q as date-time", name)
		}
	}
	for name := range timestampProperties {
		if !declared[name] {
			t.Errorf("the generator publishes %q as date-time, but no model field declares it as a timestamp", name)
		}
	}

	for _, instance := range []string{"api", "admin"} {
		t.Run(instance, func(t *testing.T) {
			path := filepath.Join("..", "..", "docs", instance, instance+"_openapi.json")
			document, err := openapi3.NewLoader().LoadFromFile(path)
			if err != nil {
				t.Fatalf("load %s: %v", path, err)
			}
			for schemaName, schema := range document.Components.Schemas {
				expected := map[string]bool{}
				known := false
				if strings.HasPrefix(schemaName, "model.") {
					typeName := strings.TrimPrefix(schemaName, "model.")
					if !definitions.types[typeName] {
						t.Errorf("%s is published but api/model declares no such type", schemaName)
						continue
					}
					expected = definitions.timestampProperties(typeName)
					known = true
				}
				for property, value := range schema.Value.Properties {
					if value.Value == nil {
						continue
					}
					want := ""
					if known && expected[property] {
						want = "date-time"
					}
					if value.Value.Format != want {
						t.Errorf("%s.%s is published with format %q, want %q",
							schemaName, property, value.Value.Format, want)
					}
				}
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

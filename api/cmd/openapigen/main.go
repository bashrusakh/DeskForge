// Command openapigen regenerates the checked-in OpenAPI 3.0.3 documents for
// the native-client and administration APIs.
//
// It parses the Swagger annotations in the Go sources with the swag library,
// converts each resulting Swagger 2.0 document to OpenAPI 3.0.3, validates the
// result and writes <output>/<instance>/<instance>_openapi.json and .yaml.
// The checked-in copies under docs/ are the documentation served at runtime;
// run this command from the api directory after changing annotations:
//
//	go run ./cmd/openapigen
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/swaggo/swag"
	"github.com/swaggo/swag/gen"
	"gopkg.in/yaml.v3"
)

// instances are the two documentation sets served at /swagger and
// /admin/swagger. Each parser run excludes the other API's controllers.
var instances = []struct {
	name    string
	exclude string
}{
	{name: "api", exclude: "http/controller/admin"},
	{name: "admin", exclude: "http/controller/api"},
}

func main() {
	output := flag.String("output", "docs", "directory receiving <instance>/<instance>_openapi.{json,yaml}")
	verbose := flag.Bool("v", false, "print swag parser diagnostics")
	flag.Parse()
	if err := run(*output, *verbose); err != nil {
		log.Fatal(err)
	}
}

func run(output string, verbose bool) error {
	for _, instance := range instances {
		if err := generate(output, instance.name, instance.exclude, verbose); err != nil {
			return fmt.Errorf("generate %s documentation: %w", instance.name, err)
		}
	}
	return nil
}

// generate runs swag for one instance, converts and validates the document,
// and writes the JSON and YAML artifacts.
func generate(output, name, exclude string, verbose bool) error {
	tmp, err := os.MkdirTemp("", "deskforge-openapi-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	debugger := log.New(io.Discard, "", 0)
	if verbose {
		debugger = log.New(os.Stderr, "swag: ", 0)
	}
	// These are the defaults of `swag init`; only the JSON artifact is needed
	// because the conversion below produces the checked-in documents.
	err = gen.New().Build(&gen.Config{
		SearchDir:          "./",
		Excludes:           exclude,
		MainAPIFile:        "cmd/apimain.go",
		OutputDir:          tmp,
		OutputTypes:        []string{"json"},
		InstanceName:       name,
		PropNamingStrategy: swag.CamelCase,
		ParseDepth:         100,
		ParseGoList:        true,
		OverridesFile:      gen.DefaultOverridesFile,
		CollectionFormat:   "csv",
		Debugger:           debugger,
	})
	if err != nil {
		return fmt.Errorf("parse annotations: %w", err)
	}

	raw, err := os.ReadFile(filepath.Join(tmp, name+"_swagger.json"))
	if err != nil {
		return err
	}
	var swagger openapi2.T
	if err := json.Unmarshal(raw, &swagger); err != nil {
		return fmt.Errorf("decode Swagger 2.0 document: %w", err)
	}
	document, err := openapi2conv.ToV3(&swagger)
	if err != nil {
		return fmt.Errorf("convert to OpenAPI 3: %w", err)
	}
	if err := assignOperationIDs(document); err != nil {
		return err
	}
	normalizeBinaryErrorResponses(document)
	normalizeTimestampFormats(document)
	if err := document.Validate(context.Background()); err != nil {
		return fmt.Errorf("validate OpenAPI 3 document: %w", err)
	}

	j, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	j = append(j, '\n')
	y, err := toYAML(j)
	if err != nil {
		return err
	}

	dir := filepath.Join(output, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, name+"_openapi.json"), j, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, name+"_openapi.yaml"), y, 0o644); err != nil {
		return err
	}
	return nil
}

// assignOperationIDs gives every operation in document a unique operationId.
// IDs from swag @ID annotations are preserved; the remaining operations get a
// deterministic ID derived from their path. Duplicates fail generation rather
// than being silently suffixed, so a collision is resolved by annotating one
// of the handlers with an explicit @ID.
func assignOperationIDs(document *openapi3.T) error {
	type operation struct {
		id       string
		endpoint string
		value    *openapi3.Operation
	}
	var operations []operation
	if document.Paths != nil {
		for _, path := range document.Paths.Keys() {
			item := document.Paths.Value(path)
			if item == nil {
				continue
			}
			for method, value := range item.Operations() {
				if value == nil {
					continue
				}
				id := value.OperationID
				if id == "" {
					id = deriveOperationID(path)
				}
				operations = append(operations, operation{
					id:       id,
					endpoint: method + " " + path,
					value:    value,
				})
			}
		}
	}

	owners := make(map[string][]string, len(operations))
	for _, op := range operations {
		owners[op.id] = append(owners[op.id], op.endpoint)
	}
	var duplicates []string
	for id, endpoints := range owners {
		if len(endpoints) < 2 {
			continue
		}
		sort.Strings(endpoints)
		duplicates = append(duplicates, fmt.Sprintf("%q (%s)", id, strings.Join(endpoints, ", ")))
	}
	if len(duplicates) > 0 {
		sort.Strings(duplicates)
		return fmt.Errorf("duplicate operationId: %s", strings.Join(duplicates, "; "))
	}

	for _, op := range operations {
		op.value.OperationID = op.id
	}
	return nil
}

// binaryMediaTypes are the response media types used for file downloads.
var binaryMediaTypes = map[string]bool{
	"application/octet-stream": true,
	"application/zip":          true,
}

// normalizeBinaryErrorResponses documents error responses as JSON. swag
// applies an operation's @Produce media types to every response that has a
// schema, so a download producing application/zip also declares its JSON error
// envelopes as ZIP. A binary media type only describes the file success body;
// an error response whose schema is not a binary string carries a JSON
// envelope.
func normalizeBinaryErrorResponses(document *openapi3.T) {
	if document.Paths == nil {
		return
	}
	for _, item := range document.Paths.Map() {
		for _, operation := range item.Operations() {
			if operation == nil || operation.Responses == nil {
				continue
			}
			for code, response := range operation.Responses.Map() {
				status, err := strconv.Atoi(code)
				if err != nil || status < 400 || response == nil || response.Value == nil {
					continue
				}
				if response.Value.Content["application/json"] != nil {
					continue
				}
				for mediaType, media := range response.Value.Content {
					if !binaryMediaTypes[mediaType] || isBinarySchema(media.Schema) {
						continue
					}
					response.Value.Content["application/json"] = media
					delete(response.Value.Content, mediaType)
				}
			}
		}
	}
}

// isBinarySchema reports whether ref is the raw file body schema
// ({type: string, format: binary}) rather than a JSON envelope.
func isBinarySchema(ref *openapi3.SchemaRef) bool {
	if ref == nil || ref.Value == nil {
		return false
	}
	return ref.Value.Type.Is("string") && ref.Value.Format == "binary"
}

// timestampProperties are the model timestamp properties of the API
// contract, declared by custom_types.AutoTime in api/model/model.go
// (TimeModel) and api/model/server_audit.go. swag resolves that type to a
// plain string and drops the format, so the RFC3339 date-time format of the
// stored-value contract is applied here instead.
var timestampProperties = map[string]bool{
	"created_at": true,
	"updated_at": true,
}

// normalizeTimestampFormats publishes the timestamp contract in the generated
// documents: created_at and updated_at are RFC3339 date-time strings.
func normalizeTimestampFormats(document *openapi3.T) {
	if document.Components == nil {
		return
	}
	for _, schema := range document.Components.Schemas {
		if schema.Value == nil {
			continue
		}
		for name, property := range schema.Value.Properties {
			if property.Value == nil || !timestampProperties[name] {
				continue
			}
			if !property.Value.Type.Is("string") {
				continue
			}
			property.Value.WithFormat("date-time")
		}
	}
}

// deriveOperationID builds a deterministic identifier from an OpenAPI path by
// dropping path-parameter segments and PascalCasing the remaining ones:
// /admin/address_book/list becomes AdminAddressBookList and / becomes Root.
func deriveOperationID(path string) string {
	var id strings.Builder
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || isPathParameter(segment) {
			continue
		}
		id.WriteString(pascalCase(segment))
	}
	if id.Len() == 0 {
		return "Root"
	}
	return id.String()
}

// isPathParameter reports whether segment is a templated path parameter such
// as {guid} or {id}.
func isPathParameter(segment string) bool {
	return strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")
}

// pascalCase capitalizes the first letter of every alphanumeric run in
// segment, so address_book and shared-peer become AddressBook and SharedPeer.
func pascalCase(segment string) string {
	var out strings.Builder
	capitalize := true
	for _, r := range segment {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			capitalize = true
			continue
		}
		if capitalize {
			r = unicode.ToUpper(r)
			capitalize = false
		}
		out.WriteRune(r)
	}
	return out.String()
}

// toYAML re-encodes the canonical OpenAPI JSON as block-style YAML. Decoding
// with json.Number keeps integer constraints exact before normalizeNumbers
// turns them into YAML scalars.
func toYAML(document []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON for YAML: %w", err)
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(normalizeNumbers(value)); err != nil {
		return nil, fmt.Errorf("encode YAML: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("close YAML encoder: %w", err)
	}
	return out.Bytes(), nil
}

// normalizeNumbers converts json.Number values into the numeric Go types
// yaml.v3 emits as plain scalars, preserving the original digits for integers.
func normalizeNumbers(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			typed[key] = normalizeNumbers(item)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = normalizeNumbers(item)
		}
		return typed
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer
		}
		if number, err := typed.Float64(); err == nil {
			return number
		}
		return typed.String()
	default:
		return value
	}
}

// Package api exposes the checked-in native-client OpenAPI document.
package api

import _ "embed"

// OpenAPIDoc is the OpenAPI 3.0.3 document served at /swagger/doc.json.
//
//go:embed api_openapi.json
var OpenAPIDoc []byte

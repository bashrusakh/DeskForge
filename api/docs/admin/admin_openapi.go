// Package admin exposes the checked-in administration OpenAPI document.
package admin

import _ "embed"

// OpenAPIDoc is the OpenAPI 3.0.3 document served at /admin/swagger/doc.json.
//
//go:embed admin_openapi.json
var OpenAPIDoc []byte

package response

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
)

// Commercial entitlement envelope codes. They are deliberately distinct from
// authentication (403), ACL (101 / "NoAccess") and generic validation (400)
// codes so a client can tell "buy a license" from "you may not do this".
const (
	// CodeFeatureNotIncluded rejects a feature that the current license does
	// not include, and license_expired rejections use the same 402 mapping.
	CodeFeatureNotIncluded = 402
	// CodeQuotaExceeded rejects a new operation that would exceed a quota.
	CodeQuotaExceeded = 409
)

// EntitlementRejection is implemented by a commercial rejection error without
// coupling this package to the service layer.
type EntitlementRejection interface {
	error
	EntitlementCode() string
	EntitlementMessage() string
}

// FailEntitlement writes the standard envelope for a commercial rejection.
// It reports false (and writes nothing) when err is not an entitlement
// rejection, so a controller can fall through to its existing error handling.
func FailEntitlement(c *gin.Context, err error) bool {
	var rejection EntitlementRejection
	if !errors.As(err, &rejection) {
		return false
	}
	code := CodeFeatureNotIncluded
	if rejection.EntitlementCode() == "quota_exceeded" {
		code = CodeQuotaExceeded
	}
	Fail(c, code, rejection.EntitlementMessage())
	return true
}

// ErrorEntitlement writes the legacy {"error": ...} shape used by native
// client routes for a commercial rejection. It reports false (and writes
// nothing) when err is not an entitlement rejection.
func ErrorEntitlement(c *gin.Context, err error) bool {
	var rejection EntitlementRejection
	if !errors.As(err, &rejection) {
		return false
	}
	Error(c, rejection.EntitlementMessage())
	return true
}

// FailEntitlementOrInternal writes the standard envelope for a commercial
// rejection and a 500 envelope for any other error, such as a database failure
// during a quota pre-check. It never leaves the response empty.
func FailEntitlementOrInternal(c *gin.Context, err error) {
	if FailEntitlement(c, err) {
		return
	}
	if global.Logger != nil {
		global.Logger.Error("entitlement check failed", "error", err)
	}
	FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "entitlement check failed")
}

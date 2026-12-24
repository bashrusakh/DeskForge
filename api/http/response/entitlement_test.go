package response

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// testRejection implements EntitlementRejection without the service package.
type testRejection struct {
	code    string
	message string
}

func (e testRejection) Error() string              { return e.message }
func (e testRejection) EntitlementCode() string    { return e.code }
func (e testRejection) EntitlementMessage() string { return e.message }

// The quota code must map to 409, not to the feature 402: this is a mapping,
// not a rename of one shared string.
func TestFailEntitlementMapsQuotaTo409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		code string
		want int
	}{
		{"feature_not_included", CodeFeatureNotIncluded},
		{"quota_exceeded", CodeQuotaExceeded},
		{"license_expired", CodeFeatureNotIncluded},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		if !FailEntitlement(c, testRejection{code: tc.code, message: "bounded message"}) {
			t.Fatalf("%s: rejection was not handled", tc.code)
		}
		var envelope Response
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s: invalid envelope %q: %v", tc.code, w.Body.String(), err)
		}
		if envelope.Code != tc.want || envelope.Message != "bounded message" {
			t.Fatalf("%s: envelope = %+v, want code %d", tc.code, envelope, tc.want)
		}
	}
	if CodeFeatureNotIncluded == CodeQuotaExceeded {
		t.Fatal("feature and quota share one code")
	}
}

// A non-entitlement error must write nothing (the caller decides), which is
// exactly why a pre-check site has to handle it explicitly.
func TestFailEntitlementIgnoresPlainError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if FailEntitlement(c, errors.New("database is down")) {
		t.Fatal("plain error reported as an entitlement rejection")
	}
	if w.Body.Len() != 0 {
		t.Fatalf("plain error wrote a body: %q", w.Body.String())
	}
}

// The combined helper never leaves the response empty: a database failure
// becomes a 500 envelope.
func TestFailEntitlementOrInternalWrites500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	FailEntitlementOrInternal(c, errors.New("database is down"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	var envelope Response
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("invalid envelope %q: %v", w.Body.String(), err)
	}
	if envelope.Code != http.StatusInternalServerError {
		t.Fatalf("envelope = %+v, want code 500", envelope)
	}

	// An entitlement rejection keeps its own envelope instead.
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	FailEntitlementOrInternal(c, testRejection{code: "quota_exceeded", message: "quota exceeded"})
	var quota Response
	if err := json.Unmarshal(w.Body.Bytes(), &quota); err != nil || quota.Code != CodeQuotaExceeded {
		t.Fatalf("quota envelope = %+v (%v)", quota, err)
	}
}

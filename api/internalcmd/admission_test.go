package internalcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

func TestParseAdmissionValid(t *testing.T) {
	maxToken := strings.Repeat("Ab09~", 51) + "z"
	if len(maxToken) != maxAdmissionTokenBytes {
		t.Fatalf("test token is %d bytes, want %d", len(maxToken), maxAdmissionTokenBytes)
	}
	printable := "aZ09~!@#$%^&*()_+-=[]{}|;:'\",.<>/?"
	cases := []struct {
		name       string
		line       string
		guid       string
		operatorId uint
		route      model.AccessRoute
		token      string
		switchCode string
	}{
		{"no token", "admission " + testGuid + " 0 punch - -", testGuid, 0, model.AccessRoutePunch, "", ""},
		{"relay token", "admission " + testGuid + " 42 relay deadbeef -", testGuid, 42, model.AccessRouteRelay, "deadbeef", ""},
		{"local max operator", "admission " + testGuid + " 4294967295 local " + maxToken + " -", testGuid, 4294967295, model.AccessRouteLocal, maxToken, ""},
		{"switch printable token", "admission " + testGuid + " 7 switch " + printable + " -", testGuid, 7, model.AccessRouteSwitch, printable, ""},
		{"switch code", "admission " + testGuid + " 7 switch - c3dpdGNoLWNvZGU=", testGuid, 7, model.AccessRouteSwitch, "", "c3dpdGNoLWNvZGU="},
		{"max switch code", "admission " + testGuid + " 1 punch - " + strings.Repeat("A", maxAdmissionSwitchCodeBytes), testGuid, 1, model.AccessRoutePunch, "", strings.Repeat("A", maxAdmissionSwitchCodeBytes)},
		{"double dash is a token", "admission " + testGuid + " 1 punch -- -", testGuid, 1, model.AccessRoutePunch, "--", ""},
		{"single character token", "admission " + testGuid + " 1 punch x -", testGuid, 1, model.AccessRoutePunch, "x", ""},
		{"all digit guid", "admission 00000000000000000000000000000000 0 punch - -", "00000000000000000000000000000000", 0, model.AccessRoutePunch, "", ""},
		{"leading zero operator", "admission " + testGuid + " 007 punch - -", testGuid, 7, model.AccessRoutePunch, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admission, token, switchCode, ok := ParseAdmission(tc.line)
			if !ok {
				t.Fatalf("ParseAdmission(%q) rejected, want accepted", tc.line)
			}
			if admission.Guid != tc.guid {
				t.Fatalf("guid = %q, want %q", admission.Guid, tc.guid)
			}
			if admission.OperatorId != tc.operatorId {
				t.Fatalf("operator = %d, want %d", admission.OperatorId, tc.operatorId)
			}
			if admission.Route != tc.route {
				t.Fatalf("route = %q, want %q", admission.Route, tc.route)
			}
			if token != tc.token {
				t.Fatalf("token = %q, want %q", token, tc.token)
			}
			if switchCode != tc.switchCode {
				t.Fatalf("switch code = %q, want %q", switchCode, tc.switchCode)
			}
		})
	}
}

func TestParseAdmissionInvalid(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"empty line", ""},
		{"command only", "admission"},
		{"missing token", "admission " + testGuid + " 0 punch"},
		{"missing switch code", "admission " + testGuid + " 0 punch -"},
		{"extra token", "admission " + testGuid + " 0 punch - - extra"},
		{"empty token", "admission " + testGuid + " 0 punch "},
		{"empty switch code", "admission " + testGuid + " 0 punch - "},
		{"double space", "admission  " + testGuid + " 0 punch - -"},
		{"leading space", " admission " + testGuid + " 0 punch - -"},
		{"tab separator", "admission\t" + testGuid + " 0 punch - -"},
		{"newline in line", "admission " + testGuid + " 0 punch - -\n"},
		{"carriage return", "admission " + testGuid + " 0 punch - -\r"},
		{"NUL in token", "admission " + testGuid + " 0 punch 00\x00 -"},
		{"DEL in token", "admission " + testGuid + " 0 punch 00\x7f -"},
		{"NUL in switch code", "admission " + testGuid + " 0 punch - 00\x00"},
		{"DEL in switch code", "admission " + testGuid + " 0 punch - 00\x7f"},
		{"dash inside switch code", "admission " + testGuid + " 0 punch - a-b"},
		{"underscore switch code", "admission " + testGuid + " 0 punch - a_b"},
		{"non-ascii switch code", "admission " + testGuid + " 0 punch - é"},
		{"oversized switch code", "admission " + testGuid + " 0 punch - " + strings.Repeat("A", maxAdmissionSwitchCodeBytes+1)},
		{"short guid", "admission " + testGuid[:31] + " 0 punch - -"},
		{"long guid", "admission " + testGuid + "0 0 punch - -"},
		{"non-hex guid", "admission g123456789abcdef0123456789abcdef 0 punch - -"},
		{"uppercase guid", "admission " + strings.ToUpper(testGuid) + " 0 punch - -"},
		{"negative operator", "admission " + testGuid + " -1 punch - -"},
		{"signed operator", "admission " + testGuid + " +1 punch - -"},
		{"operator overflow", "admission " + testGuid + " 4294967296 punch - -"},
		{"operator prefix", "admission " + testGuid + " 0x10 punch - -"},
		{"operator underscore", "admission " + testGuid + " 1_0 punch - -"},
		{"operator float", "admission " + testGuid + " 1.0 punch - -"},
		{"non-numeric operator", "admission " + testGuid + " one punch - -"},
		{"unknown route", "admission " + testGuid + " 0 dial - -"},
		{"uppercase route", "admission " + testGuid + " 0 PUNCH - -"},
		{"empty route", "admission " + testGuid + " 0  - -"},
		{"oversized token", "admission " + testGuid + " 0 punch " + strings.Repeat("a", maxAdmissionTokenBytes+1) + " -"},
		{"non-ascii token", "admission " + testGuid + " 0 punch é -"},
		{"unknown command", "admissions " + testGuid + " 0 punch - -"},
		{"command prefix", "admissionx " + testGuid + " 0 punch - -"},
		{"oversized line", "admission " + testGuid + " 0 punch - " + strings.Repeat("a", MaxRequestBytes)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if admission, token, switchCode, ok := ParseAdmission(tc.line); ok {
				t.Fatalf("ParseAdmission(%q) = %v/%q/%q, want rejected", tc.line, admission, token, switchCode)
			}
		})
	}
}

// TestAdmissionNeverFormatsToken proves the parsed request carries no token:
// every fmt verb, including the erroring forms that bypass formatting methods,
// nested structs and JSON never contain the secret.
func TestAdmissionNeverFormatsToken(t *testing.T) {
	const token = `S3cr3t-T0ken/with+chars"`
	const switchCode = "c3dpdGNoLXNlY3JldA=="
	admission, parsedToken, parsedSwitch, ok := ParseAdmission(
		"admission " + testGuid + " 5 relay " + token + " " + switchCode,
	)
	if !ok {
		t.Fatal("valid admission request was rejected")
	}
	if parsedToken != token {
		t.Fatalf("token = %q, want the parsed token", parsedToken)
	}
	if parsedSwitch != switchCode {
		t.Fatalf("switch code = %q, want the parsed switch code", parsedSwitch)
	}
	nested := struct{ Request Admission }{admission}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%c", "%U", "%w", "%p"} {
		for _, value := range []any{admission, &admission, nested} {
			if got := fmt.Sprintf(verb, value); strings.Contains(got, token) {
				t.Fatalf("fmt %q of %T leaked the token: %q", verb, value, got)
			}
		}
	}
	data, err := json.Marshal(admission)
	if err != nil {
		t.Fatalf("marshal admission: %v", err)
	}
	if strings.Contains(string(data), token) {
		t.Fatalf("JSON leaked the token: %s", data)
	}
}

func TestIsAdmissionCommand(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"admission", true},
		{"admission ", true},
		{"admission " + testGuid + " 0 punch -", true},
		{"admission nope", true},
		{"admissions " + testGuid + " 0 punch -", false},
		{"admissionx " + testGuid + " 0 punch -", false},
		{" admission " + testGuid + " 0 punch -", false},
		{"peer-policy " + testGuid + " -", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isAdmissionCommand(tc.line); got != tc.want {
			t.Fatalf("isAdmissionCommand(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

// fakeAdmissionHandler records every parsed request, token and switch code and
// answers a configurable decision.
type fakeAdmissionHandler struct {
	mu          sync.Mutex
	decision    model.AccessDecision
	commercial  model.RelayCommercialContext
	err         error
	block       bool
	requests    []Admission
	tokens      []string
	switchCodes []string
}

func (f *fakeAdmissionHandler) ManagedRegistration(_ context.Context, _ string) (bool, error) {
	return false, nil
}

func (f *fakeAdmissionHandler) Admission(ctx context.Context, guid string, operatorId uint, route model.AccessRoute, token, switchCode string) (model.AdmissionAnswer, error) {
	f.mu.Lock()
	f.requests = append(f.requests, Admission{Guid: guid, OperatorId: operatorId, Route: route})
	f.tokens = append(f.tokens, token)
	f.switchCodes = append(f.switchCodes, switchCode)
	block, decision, commercial, err := f.block, f.decision, f.commercial, f.err
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return model.AdmissionAnswer{}, ctx.Err()
	}
	return model.AdmissionAnswer{AccessDecision: decision, RelayCommercialContext: commercial}, err
}

func (f *fakeAdmissionHandler) DeployPolicy(_ context.Context, _, _, _ string) (bool, error) {
	return false, nil
}

func (f *fakeAdmissionHandler) DeployConsume(_ context.Context, _, _, _ string) (model.DeployConsumeAnswer, error) {
	return model.DeployConsumeAnswer{Version: 1, Allow: false}, nil
}

func (f *fakeAdmissionHandler) set(decision model.AccessDecision, err error, block bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decision, f.err, f.block = decision, err, block
}

func (f *fakeAdmissionHandler) setCommercial(commercial model.RelayCommercialContext) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commercial = commercial
}

func (f *fakeAdmissionHandler) last() (Admission, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return Admission{}, "", ""
	}
	return f.requests[len(f.requests)-1], f.tokens[len(f.tokens)-1], f.switchCodes[len(f.switchCodes)-1]
}

func TestServerAdmissionResponses(t *testing.T) {
	handler := &fakeAdmissionHandler{}
	logger := &recordingLogger{}
	addr := startTestServer(t, handler, logger)
	const token = "tok3n-secret-value"
	const switchCode = "c3dpdGNoLXNlY3JldA=="
	valid := "admission " + testGuid + " 9 relay " + token + " " + switchCode
	cases := []struct {
		name     string
		request  string
		decision model.AccessDecision
		err      error
		want     string
	}{
		{"allow", valid, model.AccessDecision{Allow: true, Reason: model.AccessReasonOwnDevice}, nil, `{"allow":true,"reason":"own_device"}`},
		{"deny", valid, model.AccessDecision{Reason: model.AccessReasonSessionInvalid}, nil, `{"allow":false,"reason":"session_invalid"}`},
		{"handler error", valid, model.AccessDecision{Reason: model.AccessReasonEvaluationError}, fmt.Errorf("database unavailable for %s", token), responseError},
		{"unknown command", "admit " + testGuid + " 0 punch - -", model.AccessDecision{}, nil, ""},
		{"command prefix", "admissions " + testGuid + " 0 punch - -", model.AccessDecision{}, nil, ""},
		{"command only", "admission", model.AccessDecision{}, nil, responseError},
		{"missing token", "admission " + testGuid + " 0 punch", model.AccessDecision{}, nil, responseError},
		{"missing switch code", "admission " + testGuid + " 0 punch -", model.AccessDecision{}, nil, responseError},
		{"bad switch code", "admission " + testGuid + " 0 punch - a-b", model.AccessDecision{}, nil, responseError},
		{"bad route", "admission " + testGuid + " 0 dial - -", model.AccessDecision{}, nil, responseError},
		{"bad operator", "admission " + testGuid + " x punch - -", model.AccessDecision{}, nil, responseError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler.set(tc.decision, tc.err, false)
			if got := exchange(t, addr, tc.request); got != tc.want {
				t.Fatalf("response = %q, want %q", got, tc.want)
			}
		})
	}
	last, lastToken, lastSwitch := handler.last()
	if last.Guid != testGuid || last.OperatorId != 9 || last.Route != model.AccessRouteRelay ||
		lastToken != token || lastSwitch != switchCode {
		t.Fatalf("handler saw %v/%q/%q, want guid %s operator 9 route relay with the presented token and switch code", last, lastToken, lastSwitch, testGuid)
	}
	for _, message := range logger.all() {
		if strings.Contains(message, token) || strings.Contains(message, switchCode) || strings.Contains(message, testGuid) {
			t.Fatalf("log message leaks a request value: %q", message)
		}
	}
}

// TestServerAdmissionNilHandlerFailsClosed proves a missing handler answers
// ERROR instead of an admission.
func TestServerAdmissionNilHandlerFailsClosed(t *testing.T) {
	addr := startTestServer(t, nil, nil)
	if got := exchange(t, addr, "admission "+testGuid+" 0 punch -"); got != responseError {
		t.Fatalf("response = %q, want %q", got, responseError)
	}
}

// TestServerAdmissionTimeout proves the admission handler is bounded by the
// same deadline as the peer-policy handler.
func TestServerAdmissionTimeout(t *testing.T) {
	handler := &fakeAdmissionHandler{}
	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	server := NewServer(handler, nil)
	server.timeout = 50 * time.Millisecond
	go func() { _ = server.Serve(listener) }()
	handler.set(model.AccessDecision{}, nil, true)
	start := time.Now()
	if got := exchange(t, listener.Addr().String(), "admission "+testGuid+" 0 punch -"); got != responseError {
		t.Fatalf("response = %q, want %q", got, responseError)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %v, want about 50ms", elapsed)
	}
}

// TestAdmissionResponseBounded proves an oversized reason is not echoed.
func TestAdmissionResponseBounded(t *testing.T) {
	long := model.AccessReason(strings.Repeat("a", maxAdmissionResponseBytes))
	if got := admissionResponse(model.AdmissionAnswer{
		AccessDecision: model.AccessDecision{Reason: long},
	}); got != responseError {
		t.Fatalf("response = %q, want %q", got, responseError)
	}
	if got := admissionResponse(model.AdmissionAnswer{
		AccessDecision: model.AccessDecision{Allow: true, Reason: model.AccessReasonUnassignedAdminOnly},
	}); got != `{"allow":true,"reason":"unassigned_admin_only"}` {
		t.Fatalf("response = %q", got)
	}
}

// TestServerAdmissionCommercialContext pins the extended answer: the existing
// allow/reason fields stay first and byte-compatible, and the bounded
// commercial context is appended for a relay admission. The exact JSON is the
// shared fixture also parsed by server/src/api_policy.rs.
func TestServerAdmissionCommercialContext(t *testing.T) {
	handler := &fakeAdmissionHandler{}
	addr := startTestServer(t, handler, nil)
	handler.set(model.AccessDecision{Allow: true, Reason: model.AccessReasonUnassignedAny}, nil, false)
	handler.setCommercial(model.RelayCommercialContext{
		Class:         model.RelayClassPro,
		Scope:         "license:0123456789abcdef",
		Channels:      10,
		BandwidthKbps: 32768,
	})
	want := `{"allow":true,"reason":"unassigned_any","class":"pro","scope":"license:0123456789abcdef","channels":10,"bandwidth_kbps":32768}`
	if got := exchange(t, addr, "admission "+testGuid+" 0 relay - -"); got != want {
		t.Fatalf("response = %q, want %q", got, want)
	}

	// Profile off / no context: exactly the old answer.
	handler.setCommercial(model.RelayCommercialContext{})
	if got := exchange(t, addr, "admission "+testGuid+" 0 relay - -"); got != `{"allow":true,"reason":"unassigned_any"}` {
		t.Fatalf("legacy response = %q", got)
	}
}

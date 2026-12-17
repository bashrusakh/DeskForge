package internalcmd

import (
	"errors"
	"strings"
	"testing"
)

func (f *fakeHandler) setDeploy(allow bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deployAllow, f.err = allow, err
}

func (f *fakeHandler) lastDeploy() (DeployPolicy, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.deployCalls) == 0 {
		return DeployPolicy{}, false
	}
	return f.deployCalls[len(f.deployCalls)-1], true
}

func TestParseDeployPolicyValid(t *testing.T) {
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	cases := []struct {
		name string
		line string
		want DeployPolicy
	}{
		{"hex uuid", "deploy-policy peer-1 " + uuid + " " + pk, DeployPolicy{Id: "peer-1", UuidHex: uuid, PkHex: pk}},
		{"empty uuid", "deploy-policy A.b_c-9 - " + pk, DeployPolicy{Id: "A.b_c-9", PkHex: pk}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseDeployPolicy(tc.line)
			if !ok {
				t.Fatalf("ParseDeployPolicy(%q) rejected a valid line", tc.line)
			}
			if got != tc.want {
				t.Fatalf("ParseDeployPolicy(%q) = %+v, want %+v", tc.line, got, tc.want)
			}
		})
	}
}

func TestParseDeployPolicyInvalid(t *testing.T) {
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	cases := []struct {
		name string
		line string
	}{
		{"command only", "deploy-policy"},
		{"missing pk", "deploy-policy peer-1 " + uuid},
		{"extra token", "deploy-policy peer-1 " + uuid + " " + pk + " extra"},
		{"double space", "deploy-policy  peer-1 " + uuid + " " + pk},
		{"empty id", "deploy-policy  " + uuid + " " + pk},
		{"id with a slash", "deploy-policy peer/1 " + uuid + " " + pk},
		{"overlong id", "deploy-policy " + strings.Repeat("a", 129) + " " + uuid + " " + pk},
		{"upper uuid", "deploy-policy peer-1 " + strings.ToUpper(uuid) + " " + pk},
		{"odd uuid", "deploy-policy peer-1 abc " + pk},
		{"short pk", "deploy-policy peer-1 " + uuid + " " + pk[:62]},
		{"upper pk", "deploy-policy peer-1 " + uuid + " " + strings.ToUpper(pk)},
		{"non-hex pk", "deploy-policy peer-1 " + uuid + " " + strings.Repeat("zz", 32)},
		{"control character", "deploy-policy peer-1 " + uuid + " " + pk + "\t"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := ParseDeployPolicy(tc.line); ok {
				t.Fatalf("ParseDeployPolicy(%q) = %+v, want rejection", tc.line, got)
			}
		})
	}
}

func TestIsDeployPolicyCommand(t *testing.T) {
	if !isDeployPolicyCommand("deploy-policy peer-1 - " + strings.Repeat("cd", 32)) {
		t.Fatal("deploy-policy line not recognized")
	}
	if !isDeployPolicyCommand("deploy-policy") {
		t.Fatal("command word alone not recognized")
	}
	for _, line := range []string{"deploy-policyx peer-1 - " + strings.Repeat("cd", 32), "deploy peer-1", ""} {
		if isDeployPolicyCommand(line) {
			t.Fatalf("line %q recognized as deploy-policy", line)
		}
	}
}

// TestServerDeployPolicyResponses pins the exact wire answers: allow/deny JSON,
// ERROR for a handler failure, ERROR for a malformed recognized request and no
// answer for an unknown command.
func TestServerDeployPolicyResponses(t *testing.T) {
	handler := &fakeHandler{}
	addr := startTestServer(t, handler, nil)
	id := "peer-1"
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	valid := "deploy-policy " + id + " " + uuid + " " + pk

	cases := []struct {
		name  string
		allow bool
		err   error
		want  string
	}{
		{"allow", true, nil, responseDeployAllow},
		{"deny", false, nil, responseDeployDeny},
		{"handler error", false, errors.New("database unavailable"), responseError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler.setDeploy(tc.allow, tc.err)
			if got := exchange(t, addr, valid); got != tc.want {
				t.Fatalf("response = %q, want %q", got, tc.want)
			}
		})
	}
	handler.setDeploy(true, nil)
	if got := exchange(t, addr, "deploy-policy "+id+" - "+pk); got != responseDeployAllow {
		t.Fatalf("response = %q, want an allow", got)
	}
	if last, ok := handler.lastDeploy(); !ok || last.Id != id || last.UuidHex != "" || last.PkHex != pk {
		t.Fatalf("handler saw %+v, want the id with an empty uuid", last)
	}

	for _, request := range []string{
		"deploy-policy",
		"deploy-policy " + id + " " + uuid,
		"deploy-policy " + id + " " + strings.ToUpper(uuid) + " " + pk,
	} {
		if got := exchange(t, addr, request); got != responseError {
			t.Fatalf("malformed %q response = %q, want ERROR", request, got)
		}
	}
	if got := exchange(t, addr, "deploy-policyx "+id+" "+uuid+" "+pk); got != "" {
		t.Fatalf("unknown command response = %q, want none", got)
	}
}

package internalcmd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"rustdesk-server/api/model"
)

func (f *fakeHandler) setDeployConsume(answer model.DeployConsumeAnswer, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consumeAnswer, f.consumeErr = answer, err
}

func (f *fakeHandler) lastDeployConsume() (DeployConsume, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.consumeCalls) == 0 {
		return DeployConsume{}, false
	}
	return f.consumeCalls[len(f.consumeCalls)-1], true
}

func TestParseDeployConsumeValid(t *testing.T) {
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	cases := []struct {
		name string
		line string
		want DeployConsume
	}{
		{"hex uuid", "deploy-consume 1 peer-1 " + uuid + " " + pk, DeployConsume{Id: "peer-1", UuidHex: uuid, PkHex: pk}},
		{"empty uuid", "deploy-consume 1 A.b_c-9 - " + pk, DeployConsume{Id: "A.b_c-9", PkHex: pk}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseDeployConsume(tc.line)
			if !ok {
				t.Fatalf("ParseDeployConsume(%q) rejected a valid line", tc.line)
			}
			if got != tc.want {
				t.Fatalf("ParseDeployConsume(%q) = %+v, want %+v", tc.line, got, tc.want)
			}
		})
	}
}

func TestParseDeployConsumeInvalid(t *testing.T) {
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	cases := []struct {
		name string
		line string
	}{
		{"command only", "deploy-consume"},
		{"version only", "deploy-consume 1"},
		{"missing pk", "deploy-consume 1 peer-1 " + uuid},
		{"missing uuid", "deploy-consume 1 peer-1 " + pk},
		{"extra token", "deploy-consume 1 peer-1 " + uuid + " " + pk + " extra"},
		{"double space", "deploy-consume 1  peer-1 " + uuid + " " + pk},
		{"wrong version", "deploy-consume 2 peer-1 " + uuid + " " + pk},
		{"leading zero version", "deploy-consume 01 peer-1 " + uuid + " " + pk},
		{"empty id", "deploy-consume 1  " + uuid + " " + pk},
		{"id with a slash", "deploy-consume 1 peer/1 " + uuid + " " + pk},
		{"overlong id", "deploy-consume 1 " + strings.Repeat("a", 129) + " " + uuid + " " + pk},
		{"upper uuid", "deploy-consume 1 peer-1 " + strings.ToUpper(uuid) + " " + pk},
		{"odd uuid", "deploy-consume 1 peer-1 abc " + pk},
		{"short pk", "deploy-consume 1 peer-1 " + uuid + " " + pk[:62]},
		{"upper pk", "deploy-consume 1 peer-1 " + uuid + " " + strings.ToUpper(pk)},
		{"non-hex pk", "deploy-consume 1 peer-1 " + uuid + " " + strings.Repeat("zz", 32)},
		{"control character", "deploy-consume 1 peer-1 " + uuid + " " + pk + "\t"},
		{"over max request", "deploy-consume 1 peer-1 " + uuid + " " + pk + strings.Repeat(" ", MaxRequestBytes)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := ParseDeployConsume(tc.line); ok {
				t.Fatalf("ParseDeployConsume(%q) = %+v, want rejection", tc.line, got)
			}
		})
	}
}

func TestIsDeployConsumeCommand(t *testing.T) {
	if !isDeployConsumeCommand("deploy-consume 1 peer-1 - " + strings.Repeat("cd", 32)) {
		t.Fatal("deploy-consume line not recognized")
	}
	if !isDeployConsumeCommand("deploy-consume") {
		t.Fatal("command word alone not recognized")
	}
	for _, line := range []string{
		"deploy-consume-x 1 peer-1",
		"deploy-consume2 1 peer-1",
		"deploy-policy peer-1 - " + strings.Repeat("cd", 32),
		"",
	} {
		if isDeployConsumeCommand(line) {
			t.Fatalf("line %q recognized as deploy-consume", line)
		}
	}
}

func TestServerDeployConsumeResponses(t *testing.T) {
	handler := &fakeHandler{}
	addr := startTestServer(t, handler, nil)
	id := "peer-1"
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	guid := strings.Repeat("0a", 16)
	receipt := "v1:" + guid + ":7:9:" + strings.Repeat("b", 64)
	valid := "deploy-consume 1 " + id + " " + uuid + " " + pk

	cases := []struct {
		name    string
		answer  model.DeployConsumeAnswer
		err     error
		want    string
		request string
	}{
		{"deny", model.DeployConsumeAnswer{Version: 1, Allow: false}, nil, `{"v":1,"allow":false}`, valid},
		{"allow no grant", model.DeployConsumeAnswer{Version: 1, Allow: true}, nil, `{"v":1,"allow":true}`, valid},
		{
			"allow with grant",
			model.DeployConsumeAnswer{Version: 1, Allow: true, Guid: guid, Receipt: receipt},
			nil,
			fmt.Sprintf(`{"v":1,"allow":true,"guid":%q,"receipt":%q}`, guid, receipt),
			valid,
		},
		{"empty uuid request", model.DeployConsumeAnswer{Version: 1, Allow: true}, nil, `{"v":1,"allow":true}`,
			"deploy-consume 1 " + id + " - " + pk},
		{"handler error", model.DeployConsumeAnswer{}, errors.New("database unavailable"), responseError, valid},
		{"wrong answer version", model.DeployConsumeAnswer{Version: 2, Allow: true}, nil, responseError, valid},
		{"deny with grant", model.DeployConsumeAnswer{Version: 1, Guid: guid, Receipt: receipt}, nil, responseError, valid},
		{"allow partial grant", model.DeployConsumeAnswer{Version: 1, Allow: true, Guid: guid}, nil, responseError, valid},
		{"allow bad guid", model.DeployConsumeAnswer{Version: 1, Allow: true, Guid: "short", Receipt: receipt}, nil, responseError, valid},
		{"allow oversized receipt", model.DeployConsumeAnswer{Version: 1, Allow: true, Guid: guid, Receipt: strings.Repeat("a", 143)}, nil, responseError, valid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler.setDeployConsume(tc.answer, tc.err)
			if got := exchange(t, addr, tc.request); got != tc.want {
				t.Fatalf("response = %q, want %q", got, tc.want)
			}
		})
	}

	handler.setDeployConsume(model.DeployConsumeAnswer{Version: 1, Allow: true}, nil)
	if got := exchange(t, addr, valid); got != `{"v":1,"allow":true}` {
		t.Fatalf("response = %q, want an allow", got)
	}
	if last, ok := handler.lastDeployConsume(); !ok || last.Id != id || last.UuidHex != uuid || last.PkHex != pk {
		t.Fatalf("handler saw %+v, want %q with the tuple", last, id)
	}
	if got := exchange(t, addr, "deploy-consume 1 "+id+" - "+pk); got != `{"v":1,"allow":true}` {
		t.Fatalf("empty uuid response = %q, want allow", got)
	}
	if last, ok := handler.lastDeployConsume(); !ok || last.Id != id || last.UuidHex != "" || last.PkHex != pk {
		t.Fatalf("handler saw %+v, want the id with an empty uuid", last)
	}

	for _, request := range []string{
		"deploy-consume",
		"deploy-consume 1 " + id + " " + uuid,
		"deploy-consume 2 " + id + " " + uuid + " " + pk,
		"deploy-consume 1 " + id + " " + strings.ToUpper(uuid) + " " + pk,
		"deploy-consume 1 " + id + " - " + pk + " extra",
	} {
		if got := exchange(t, addr, request); got != responseError {
			t.Fatalf("malformed %q response = %q, want ERROR", request, got)
		}
	}

	handler.setDeploy(true, nil)
	if got := exchange(t, addr, "deploy-policy "+id+" "+uuid+" "+pk); got != responseDeployAllow {
		t.Fatalf("old deploy-policy response = %q, want %q", got, responseDeployAllow)
	}
	if got := exchange(t, addr, "deploy-consume-x 1 "+id+" "+uuid+" "+pk); got != "" {
		t.Fatalf("unknown command response = %q, want none", got)
	}
}

func TestServerDeployConsumeNilHandlerFailsClosed(t *testing.T) {
	addr := startTestServer(t, nil, nil)
	request := "deploy-consume 1 peer-1 " + strings.Repeat("ab", 16) + " " + strings.Repeat("cd", 32)
	if got := exchange(t, addr, request); got != responseError {
		t.Fatalf("nil handler response = %q, want ERROR", got)
	}
}

package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestPeerDeployReceiptCommandGrammar(t *testing.T) {
	guid := "0123456789abcdef0123456789abcdef"
	command, err := PeerDeployReceiptCommand(guid)
	if err != nil {
		t.Fatalf("PeerDeployReceiptCommand: %v", err)
	}
	if command.Target() != idTarget || command.Cmd() != "peer-deploy-receipt" ||
		command.Option() != "1 "+guid || command.Wire() != "peer-deploy-receipt 1 "+guid {
		t.Fatalf("command = %+v wire=%q", command, command.Wire())
	}
	parsed, err := ParseServerCommand(idTarget, "peer-deploy-receipt", "1 "+guid)
	if err != nil || parsed != command {
		t.Fatalf("ParseServerCommand = %+v, %v want %+v", parsed, err, command)
	}
	for _, tc := range []struct{ name, option string }{
		{"missing version and guid", ""},
		{"missing guid", "1"},
		{"wrong version", "2 " + guid},
		{"leading zero version", "01 " + guid},
		{"short guid", "1 " + guid[:31]},
		{"long guid", "1 " + guid + "0"},
		{"non hex guid", "1 " + strings.Repeat("g", 32)},
		{"extra argument", "1 " + guid + " extra"},
		{"double space", "1  " + guid},
		{"tab", "1 " + guid + "\t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseServerCommand(idTarget, "peer-deploy-receipt", tc.option); err == nil {
				t.Fatalf("option %q accepted", tc.option)
			}
		})
	}
	if _, err := PeerDeployReceiptCommand("bad"); err == nil {
		t.Fatal("invalid guid accepted by command constructor")
	}
	if _, err := (&ServerCmdService{}).GetPeerDeployReceipt("bad"); err == nil {
		t.Fatal("invalid guid accepted by GetPeerDeployReceipt")
	}
}

func TestPeerDeployReceiptResponses(t *testing.T) {
	guid := "0123456789abcdef0123456789abcdef"
	receipt := fmt.Sprintf("v1:%s:9:77:%s", guid, strings.Repeat("b", 64))
	valid := fmt.Sprintf(`{"v":1,"receipt":%q}`, receipt)
	wire := "peer-deploy-receipt 1 " + guid
	cases := []struct {
		name     string
		response string
		want     string
		wantErr  error
	}{
		{"valid", valid, receipt, nil},
		{"valid newline", valid + "\n", receipt, nil},
		{"not found", "NOT_FOUND", "", ErrPeerNotFound},
		{"not found newline", "NOT_FOUND\n", "", ErrPeerNotFound},
		{"server error", "SERVER_ERROR", "", ErrPeerCommandFailed},
		{"empty old hbbs", "", "", ErrPeerResponseMalformed},
		{"malformed json", `{"v":1`, "", ErrPeerResponseMalformed},
		{"unknown field", strings.TrimSuffix(valid, "}") + `,"extra":true}`, "", ErrPeerResponseMalformed},
		{"missing receipt", `{"v":1}`, "", ErrPeerResponseMalformed},
		{"null receipt", `{"v":1,"receipt":null}`, "", ErrPeerResponseMalformed},
		{"missing version", fmt.Sprintf(`{"receipt":%q}`, receipt), "", ErrPeerResponseMalformed},
		{"wrong version", strings.Replace(valid, `"v":1`, `"v":2`, 1), "", ErrPeerResponseMalformed},
		{"string version", strings.Replace(valid, `"v":1`, `"v":"1"`, 1), "", ErrPeerResponseMalformed},
		{"empty receipt", `{"v":1,"receipt":""}`, "", ErrPeerResponseMalformed},
		{"oversized receipt", fmt.Sprintf(`{"v":1,"receipt":%q}`, strings.Repeat("a", deployReceiptMaxBytes+1)), "", ErrPeerResponseMalformed},
		{"oversized response", fmt.Sprintf(`{"v":1,"receipt":%q,"pad":%q}`, receipt, strings.Repeat("x", 300)), "", ErrPeerResponseMalformed},
		{"trailing data", valid + " x", "", ErrPeerResponseMalformed},
		{"unknown answer", "OK", "", ErrPeerResponseMalformed},
		{"hex answer", "deadbeef", "", ErrPeerResponseMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			port, commands := commandListener(t, tc.response)
			useIDServerPort(t, port)
			got, err := (&ServerCmdService{}).GetPeerDeployReceipt(guid)
			assertPeerError(t, err, tc.wantErr)
			if tc.wantErr == nil && got != tc.want {
				t.Fatalf("receipt = %q, want %q", got, tc.want)
			}
			if tc.wantErr != nil && got != "" {
				t.Fatalf("error case returned receipt %q", got)
			}
			assertWireCommand(t, commands, wire)
		})
	}
}

func TestServerCmdRegistrationSourceDeployReceipt(t *testing.T) {
	guid := "0123456789abcdef0123456789abcdef"
	if _, err := (ServerCmdRegistrationSource{}).GetDeployReceiptByGuid(guid); err == nil {
		t.Fatal("nil ServerCmdService accepted receipt lookup")
	}
	receipt := fmt.Sprintf("v1:%s:9:77:%s", guid, strings.Repeat("b", 64))
	port, commands := commandListener(t, fmt.Sprintf(`{"v":1,"receipt":%q}`, receipt))
	useIDServerPort(t, port)
	got, err := (ServerCmdRegistrationSource{Cmd: &ServerCmdService{}}).GetDeployReceiptByGuid(guid)
	if err != nil || got != receipt {
		t.Fatalf("GetDeployReceiptByGuid = %q, %v; want %q", got, err, receipt)
	}
	assertWireCommand(t, commands, "peer-deploy-receipt 1 "+guid)

	port, commands = commandListener(t, "")
	useIDServerPort(t, port)
	if _, err := (ServerCmdRegistrationSource{Cmd: &ServerCmdService{}}).GetDeployReceiptByGuid(guid); !errors.Is(err, ErrPeerResponseMalformed) {
		t.Fatalf("empty response error = %v, want %v", err, ErrPeerResponseMalformed)
	}
	assertWireCommand(t, commands, "peer-deploy-receipt 1 "+guid)
}

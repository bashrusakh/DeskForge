package internalcmd_test

import (
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

func TestDeployConsumeEndToEnd(t *testing.T) {
	db := newDeployPolicyDB(t)
	usePolicyDB(t, db)
	addr := startPolicyServer(t)
	id := "peer-1"
	uuid := strings.Repeat("ab", 16)
	pk := strings.Repeat("cd", 32)
	request := "deploy-consume 1 " + id + " " + uuid + " " + pk

	if got := policyExchange(t, addr, request); got != `{"v":1,"allow":true}` {
		t.Fatalf("auto mode response = %q, want allow without grant", got)
	}
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, RequireDeployment: true,
	}).Error; err != nil {
		t.Fatalf("enable gate: %v", err)
	}
	if got := policyExchange(t, addr, request); got != `{"v":1,"allow":false}` {
		t.Fatalf("missing record response = %q, want deny", got)
	}
	if err := db.Create(&model.DeviceDeployment{
		Id: id, UuidHex: uuid, PkHex: pk, TokenId: 5,
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed deployment: %v", err)
	}
	if got := policyExchange(t, addr, request); got != `{"v":1,"allow":true}` {
		t.Fatalf("flag-off matching record response = %q, want allow without grant", got)
	}
	if got := policyExchange(t, addr, request); got != `{"v":1,"allow":false}` {
		t.Fatalf("consumed record response = %q, want deny", got)
	}
	if got := policyExchange(t, addr, "deploy-consume 2 "+id+" "+uuid+" "+pk); got != "ERROR" {
		t.Fatalf("malformed request response = %q, want ERROR", got)
	}
	if got := policyExchange(t, addr, "deploy-consume-other 1 "+id+" "+uuid+" "+pk); got != "" {
		t.Fatalf("unknown command response = %q, want empty", got)
	}
}

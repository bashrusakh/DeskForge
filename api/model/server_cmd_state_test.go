package model

import (
	"strings"
	"testing"
)

func TestServerCmdStateIdentityKeyClassification(t *testing.T) {
	const relay, id = ServerCmdTargetRelayServer, ServerCmdTargetIdServer
	for _, tc := range []struct {
		aTarget, aCmd, aOption, bTarget, bCmd, bOption string
		same                                           bool
	}{
		{relay, "Ba", "192.0.2.1", relay, "blocklist-add", "192.0.2.1", true},
		{relay, "ba", "192.0.2.1", relay, "blacklist-add", "192.0.2.1", true},
		{id, "rs", "a.example", id, "relay-servers", "b.example", true},
		{id, "ml", "Y", id, "ml", "N", true},
		{relay, "Ba", "192.0.2.1", relay, "ba", "192.0.2.1", false},
		{relay, "blocklist-add", "192.0.2.1", relay, "blocklist-remove", "192.0.2.1", false},
		{relay, "blocklist-add", "192.0.2.1", relay, "blocklist-add", "192.0.2.2", false},
		{id, "Custom-add", "x", id, "custom-add", "x", false},
		{id, "ml", "Y", relay, "ml", "Y", false},
	} {
		a := ServerCmdStateIdentityKey(tc.aTarget, tc.aCmd, tc.aOption)
		b := ServerCmdStateIdentityKey(tc.bTarget, tc.bCmd, tc.bOption)
		if (a == b) != tc.same {
			t.Fatalf("identity key equality for %+v = %v, want %v", tc, a == b, tc.same)
		}
		if len(a) != 64 || len(b) != 64 || strings.ToLower(a) != a || strings.ToLower(b) != b {
			t.Fatalf("identity keys are not 64-char lower-case SHA-256 hex: %q %q", a, b)
		}
	}
}

func TestServerCmdStateHookSetsAndEnforcesIdentityKey(t *testing.T) {
	db := presenceTestDB(t)
	if err := db.AutoMigrate(&ServerCmdState{}); err != nil {
		t.Fatalf("migrate server_cmd_states: %v", err)
	}
	first := &ServerCmdState{Target: ServerCmdTargetRelayServer, Cmd: "Ba", Option: "192.0.2.1"}
	if err := db.Create(first).Error; err != nil {
		t.Fatalf("create first row: %v", err)
	}
	if first.IdentityKey == nil || *first.IdentityKey != ServerCmdStateIdentityKey(first.Target, first.Cmd, first.Option) {
		t.Fatalf("hook identity key = %v", first.IdentityKey)
	}
	if err := db.Create(&ServerCmdState{Target: ServerCmdTargetRelayServer, Cmd: "blocklist-add", Option: "192.0.2.1"}).Error; err == nil {
		t.Fatal("canonical duplicate relay add was accepted")
	}
	add := &ServerCmdState{Target: ServerCmdTargetIdServer, Cmd: "custom-add", Option: "one"}
	if err := db.Create(add).Error; err != nil {
		t.Fatalf("create additive row: %v", err)
	}
	oldKey := *add.IdentityKey
	add.Option = "two"
	if err := db.Save(add).Error; err != nil {
		t.Fatalf("save additive row: %v", err)
	}
	if add.IdentityKey == nil || *add.IdentityKey == oldKey ||
		*add.IdentityKey != ServerCmdStateIdentityKey(add.Target, add.Cmd, add.Option) {
		t.Fatalf("save did not recompute identity key: %v -> %v", oldKey, add.IdentityKey)
	}
}

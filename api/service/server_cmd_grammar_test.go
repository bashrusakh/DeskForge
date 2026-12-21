package service

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

const (
	idTarget    = model.ServerCmdTargetIdServer
	relayTarget = model.ServerCmdTargetRelayServer
)

func TestParseServerCommandAcceptsGrammar(t *testing.T) {
	tests := []struct {
		name   string
		target string
		cmd    string
		option string
		wire   string
	}{
		{"id help", idTarget, "h", "", "h"},
		{"id peer counts", idTarget, "peer-counts", "", "peer-counts"},
		{"id peer get by id", idTarget, "peer-get", "id 123456789", "peer-get id 123456789"},
		{"id peer get by guid", idTarget, "peer-get", "guid 0123456789abcdef0123456789abcdef", "peer-get guid 0123456789abcdef0123456789abcdef"},
		{"id peer get hex id", idTarget, "peer-get", "id 0123456789abcdef0123456789abcdef", "peer-get id 0123456789abcdef0123456789abcdef"},
		{"id peer get guid upper", idTarget, "peer-get", "guid 0123456789ABCDEF0123456789ABCDEF", "peer-get guid 0123456789ABCDEF0123456789ABCDEF"},
		{"id peer list", idTarget, "peer-list", "0 100", "peer-list 0 100"},
		{"id peer list max", idTarget, "peer-list", "0 500", "peer-list 0 500"},
		{"id peer list bounds", idTarget, "peer-list", "1000000000 1", "peer-list 1000000000 1"},
		{"id peer list lean", idTarget, "peer-list-lean", "0 100", "peer-list-lean 0 100"},
		{"id metrics", idTarget, "metrics", "", "metrics"},
		{"id limits", idTarget, "limits", "", "limits"},
		{"id limits short", idTarget, "l", "", "l"},
		{"id relay servers read", idTarget, "relay-servers", "", "relay-servers"},
		{"id relay servers set", idTarget, "rs", "a.example.com,b.example.com:21117", "rs a.example.com,b.example.com:21117"},
		{"id relay servers ipv6", idTarget, "rs", "[::1]:21117", "rs [::1]:21117"},
		{"id ip blocker list", idTarget, "ib", "", "ib"},
		{"id ip blocker offset", idTarget, "ib", "10000000", "ib 10000000"},
		{"id ip blocker ip", idTarget, "ip-blocker", "1.2.3.4", "ip-blocker 1.2.3.4"},
		{"id ip blocker remove", idTarget, "ib", "1.2.3.4 -", "ib 1.2.3.4 -"},
		{"id ip blocker ipv6 remove", idTarget, "ib", "::1 -", "ib ::1 -"},
		{"id ip changes peer", idTarget, "ic", "123456789", "ic 123456789"},
		{"id ip changes peer remove", idTarget, "ip-changes", "a-b_c.d -", "ip-changes a-b_c.d -"},
		{"id always relay", idTarget, "aur", "Y", "aur Y"},
		{"id always relay lower", idTarget, "always-use-relay", "n", "always-use-relay n"},
		{"id must login", idTarget, "ml", "y", "ml y"},
		{"id test geo one", idTarget, "tg", "1.2.3.4", "tg 1.2.3.4"},
		{"id test geo two", idTarget, "test-geo", "::1 2001:db8::1", "test-geo ::1 2001:db8::1"},
		{"relay help", relayTarget, "h", "", "h"},
		{"relay metrics", relayTarget, "metrics", "", "metrics"},
		{"relay limits", relayTarget, "limits", "", "limits"},
		{"relay limits short", relayTarget, "l", "", "l"},
		{"relay usage", relayTarget, "u", "", "u"},
		{"relay blacklist add", relayTarget, "ba", "1.2.3.4", "ba 1.2.3.4"},
		{"relay blacklist add list", relayTarget, "blacklist-add", "1.2.3.4|::1", "blacklist-add 1.2.3.4|::1"},
		{"relay blacklist remove all", relayTarget, "br", "all", "br all"},
		{"relay blacklist remove", relayTarget, "blacklist-remove", "1.2.3.4", "blacklist-remove 1.2.3.4"},
		{"relay blacklist read", relayTarget, "blacklist", "", "blacklist"},
		{"relay blacklist query", relayTarget, "b", "1.2.3.4", "b 1.2.3.4"},
		{"relay blocklist add", relayTarget, "Ba", "1.2.3.4", "Ba 1.2.3.4"},
		{"relay blocklist remove all", relayTarget, "Br", "all", "Br all"},
		{"relay blocklist read", relayTarget, "B", "", "B"},
		{"relay blocklist query", relayTarget, "blocklist", "::1", "blocklist ::1"},
		{"relay threshold", relayTarget, "dt", "1.5", "dt 1.5"},
		{"relay threshold read", relayTarget, "downgrade-threshold", "", "downgrade-threshold"},
		{"relay start check", relayTarget, "t", "1000000", "t 1000000"},
		{"relay limit speed", relayTarget, "ls", "0.25", "ls 0.25"},
		{"relay total bandwidth", relayTarget, "tb", "100", "tb 100"},
		{"relay single bandwidth read", relayTarget, "single-bandwidth", "", "single-bandwidth"},
		{"unknown command is forwarded", idTarget, "custom-command", "a b", "custom-command a b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command, err := ParseServerCommand(tt.target, tt.cmd, tt.option)
			if err != nil {
				t.Fatalf("ParseServerCommand(%q, %q, %q): %v", tt.target, tt.cmd, tt.option, err)
			}
			if command.Target() != tt.target || command.Cmd() != tt.cmd || command.Option() != tt.option {
				t.Fatalf("fields changed: %+v", command)
			}
			if got := command.Wire(); got != tt.wire {
				t.Fatalf("Wire() = %q, want %q", got, tt.wire)
			}
		})
	}
}

func TestParseServerCommandRejectsMalformedInput(t *testing.T) {
	tests := []struct {
		name   string
		target string
		cmd    string
		option string
	}{
		{"empty target", "", "h", ""},
		{"unknown target", "21116", "h", ""},
		{"empty command", idTarget, "", ""},
		{"command with space", idTarget, "h peer-counts", ""},
		{"command with slash", idTarget, "h/../x", ""},
		{"command with newline", idTarget, "h\nx", ""},
		{"command too long", idTarget, strings.Repeat("a", maxServerCommandNameBytes+1), ""},
		{"option leading space", idTarget, "ib", " 1.2.3.4"},
		{"option trailing space", idTarget, "ib", "1.2.3.4 "},
		{"option double space", idTarget, "ib", "1.2.3.4  5.6.7.8"},
		{"option tab", idTarget, "ib", "1.2.3.4\t"},
		{"option newline", idTarget, "ib", "1.2.3.4\n"},
		{"option nul", idTarget, "ib", "1.2.3.4\x00"},
		{"option invalid utf8", idTarget, "ib", "1.2.3.4\xff"},
		{"unknown option control", idTarget, "custom-command", "a\x01b"},
		{"option too long", relayTarget, "blacklist-add", strings.Repeat("1", maxServerCommandLineBytes)},
		{"help extra", idTarget, "h", "x"},
		{"peer counts extra", idTarget, "peer-counts", "x"},
		{"peer get missing value", idTarget, "peer-get", "id"},
		{"peer get extra", idTarget, "peer-get", "id 123456789 x"},
		{"peer get bad selector", idTarget, "peer-get", "name 123456789"},
		{"peer get selector case", idTarget, "peer-get", "ID 123456789"},
		{"peer get bad id", idTarget, "peer-get", "id a/b"},
		{"peer get id injection", idTarget, "peer-get", "id 123456789' OR '1'='1"},
		{"peer get short guid", idTarget, "peer-get", "guid 0123456789abcdef0123456789abcde"},
		{"peer get long guid", idTarget, "peer-get", "guid 0123456789abcdef0123456789abcdef0"},
		{"peer get non-hex guid", idTarget, "peer-get", "guid 0123456789abcdef0123456789abcdeg"},
		{"peer list missing limit", idTarget, "peer-list", "0"},
		{"peer list zero limit", idTarget, "peer-list", "0 0"},
		{"peer list limit bound", idTarget, "peer-list", "0 501"},
		{"peer list offset bound", idTarget, "peer-list", "1000000001 10"},
		{"peer list negative offset", idTarget, "peer-list", "-1 10"},
		{"peer list fraction", idTarget, "peer-list", "1.5 10"},
		{"peer list extra", idTarget, "peer-list", "0 10 extra"},
		{"peer list injection", idTarget, "peer-list", "0 10;drop"},
		{"peer list lean limit bound", idTarget, "peer-list-lean", "0 501"},
		{"metrics extra", idTarget, "metrics", "x"},
		{"limits extra", relayTarget, "limits", "x"},
		{"relay servers extra", idTarget, "rs", "a b"},
		{"relay servers empty entry", idTarget, "rs", "a,,b"},
		{"ip blocker dash only", idTarget, "ib", "-"},
		{"ip blocker extra", idTarget, "ib", "1.2.3.4 - extra"},
		{"ip blocker second token", idTarget, "ib", "1.2.3.4 h"},
		{"ip blocker bad ip", idTarget, "ib", "1.2.3"},
		{"ip blocker index bound", idTarget, "ib", "10000001"},
		{"ip changes bad peer", idTarget, "ic", "a/b"},
		{"ip changes extra", idTarget, "ic", "abc - x"},
		{"always relay invalid", idTarget, "aur", "maybe"},
		{"must login extra", idTarget, "ml", "Y N"},
		{"test geo missing", idTarget, "tg", ""},
		{"test geo bad second", idTarget, "tg", "1.2.3.4 nope"},
		{"test geo extra", idTarget, "tg", "1.2.3.4 ::1 extra"},
		{"relay help extra", relayTarget, "h", "x"},
		{"blacklist add injection", relayTarget, "blacklist-add", "1.2.3.4 -"},
		{"blacklist add all", relayTarget, "ba", "all"},
		{"blacklist add bad list", relayTarget, "ba", "1.2.3.4|"},
		{"blacklist remove mixed all", relayTarget, "br", "all|1.2.3.4"},
		{"blacklist query all", relayTarget, "b", "all"},
		{"blacklist query extra", relayTarget, "b", "1.2.3.4 -"},
		{"blocklist add injection", relayTarget, "Ba", "1.2.3.4 h"},
		{"threshold negative", relayTarget, "dt", "-1"},
		{"threshold nan", relayTarget, "dt", "NaN"},
		{"threshold exponent", relayTarget, "dt", "1e3"},
		{"threshold bound", relayTarget, "dt", "1000000.5"},
		{"start check fraction", relayTarget, "t", "10.5"},
		{"start check bound", relayTarget, "t", "1000001"},
		{"limit speed inf", relayTarget, "ls", "inf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if command, err := ParseServerCommand(tt.target, tt.cmd, tt.option); err == nil {
				t.Fatalf("accepted: %+v", command)
			}
		})
	}
}

// An option that would add a token to a known command must be rejected before
// any socket is opened.
func TestRejectedServerCommandNeverDials(t *testing.T) {
	dialed := 0
	dial := func(network, address string, timeout time.Duration) (net.Conn, error) {
		dialed++
		return nil, errors.New("unexpected dial")
	}
	for _, command := range []ServerCommand{
		{},
		{target: relayTarget, name: "blacklist-add", arg: "1.2.3.4 -"},
		{target: idTarget, name: "ib", arg: "1.2.3.4 - extra"},
	} {
		if _, err := sendValidatedServerCommand(21117, command, dial); err == nil {
			t.Fatalf("%+v: invalid command was sent", command)
		}
	}
	if dialed != 0 {
		t.Fatalf("invalid commands dialed %d times", dialed)
	}
}

func TestSendValidatedServerCommandUsesWireGrammar(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	wire := make(chan string, 1)
	go func() {
		buf := make([]byte, len("blacklist-add 1.2.3.4"))
		if _, err := io.ReadFull(server, buf); err != nil {
			return
		}
		wire <- string(buf)
		_, _ = io.WriteString(server, "true\n")
		_ = server.Close()
	}()
	command, err := ParseServerCommand(relayTarget, "blacklist-add", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	dial := func(network, address string, timeout time.Duration) (net.Conn, error) {
		return client, nil
	}
	response, err := sendValidatedServerCommand(21117, command, dial)
	if err != nil || response != "true\n" {
		t.Fatalf("response = %q, err = %v", response, err)
	}
	select {
	case got := <-wire:
		if got != "blacklist-add 1.2.3.4" {
			t.Fatalf("wire = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("command was not sent")
	}
}

// relay-grant is the HBBS-to-HBBR authorization push: HBBR must parse it, but
// the admin sendCmd surface must never be able to inject one. The grammar
// mirror stays tested directly while every form - valid or not - is refused by
// ParseServerCommand.
//
// The accepted and rejected lines are the shared cross-language fixture: the
// Rust parser tests in server/src/command_line.rs use the same values, so the
// Go mirror and the daemon cannot drift apart.
func TestRelayGrantIsMirroredButNeverAdminSendable(t *testing.T) {
	const guid = "0123456789abcdef0123456789abcdef"
	accepted := []string{
		"relay-uuid " + guid + " 4294967295",
		"u1 " + guid + " 7 free user:42 1 5120",
		"u2 " + guid + " 0 pro license:0123456789abcdef 1000000 1000000000",
		"u3 " + guid + " 3 free - - 5120",
	}
	for _, option := range accepted {
		if err := relayGrantCommandRule.validate("relay-grant", option); err != nil {
			t.Fatalf("grammar mirror rejected %q: %v", option, err)
		}
		// Even a grammatically valid grant is refused by the admin path.
		if command, err := ParseServerCommand(relayTarget, "relay-grant", option); err == nil {
			t.Fatalf("admin sendCmd accepted relay-grant: %+v", command)
		}
	}
	rejected := []string{
		// Between the legacy and the complete form.
		"u " + guid + " 1 free",
		"u " + guid + " 1 free user:1",
		"u " + guid + " 1 free user:1 2",
		// Unknown class, malformed scope, zero/oversized caps.
		"u " + guid + " 1 premium user:1 2 3",
		"u " + guid + " 1 free user:1;drop 2 3",
		"u " + guid + " 1 free " + strings.Repeat("a", maxServerRelayScopeBytes+1) + " 2 3",
		"u " + guid + " 1 free user:1 0 3",
		"u " + guid + " 1 free user:1 1000001 3",
		"u " + guid + " 1 free user:1 2 0",
		"u " + guid + " 1 free user:1 2 1000000001",
		// Pro without a scope, and an anonymous grant with a cap.
		"u " + guid + " 1 pro - 2 3",
		"u " + guid + " 1 free - 2 3",
	}
	for _, option := range rejected {
		if err := relayGrantCommandRule.validate("relay-grant", option); err == nil {
			t.Fatalf("grammar mirror accepted %q", option)
		}
	}
	// The bare command name is refused too, with no argument at all, and the
	// rejection does not depend on the target.
	for _, target := range []string{relayTarget, idTarget} {
		if _, err := ParseServerCommand(target, "relay-grant", ""); err == nil {
			t.Fatalf("admin sendCmd accepted a bare relay-grant for target %q", target)
		}
	}
}

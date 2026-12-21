package internalcmd

import (
	"strings"
	"testing"
)

// testGuid is a canonical 32-character lower-case hex GUID.
const testGuid = "0123456789abcdef0123456789abcdef"

func TestParsePeerPolicyValid(t *testing.T) {
	cases := []struct {
		name string
		line string
		guid string
		uuid string
	}{
		{"hex uuid", "peer-policy " + testGuid + " 0011aabb", testGuid, "0011aabb"},
		{"dash is empty uuid", "peer-policy " + testGuid + " -", testGuid, ""},
		{"max uuid", "peer-policy " + testGuid + " " + strings.Repeat("ab", 64), testGuid, strings.Repeat("ab", 64)},
		{"all digit guid", "peer-policy 00000000000000000000000000000000 00", "00000000000000000000000000000000", "00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy, ok := ParsePeerPolicy(tc.line)
			if !ok {
				t.Fatalf("ParsePeerPolicy(%q) rejected, want accepted", tc.line)
			}
			if policy.Guid != tc.guid {
				t.Fatalf("guid = %q, want %q", policy.Guid, tc.guid)
			}
			if policy.Uuid != tc.uuid {
				t.Fatalf("uuid = %q, want %q", policy.Uuid, tc.uuid)
			}
		})
	}
}

func TestParsePeerPolicyInvalid(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"empty line", ""},
		{"command only", "peer-policy"},
		{"missing uuid", "peer-policy " + testGuid},
		{"short guid", "peer-policy " + testGuid[:31] + " -"},
		{"long guid", "peer-policy " + testGuid + "0 -"},
		{"non-hex guid", "peer-policy g123456789abcdef0123456789abcdef -"},
		{"uppercase guid", "peer-policy " + strings.ToUpper(testGuid) + " -"},
		{"non-hex uuid", "peer-policy " + testGuid + " zz"},
		{"uppercase uuid", "peer-policy " + testGuid + " AB"},
		{"oversized uuid", "peer-policy " + testGuid + " " + strings.Repeat("a", maxPeerUuidHexChars+1)},
		{"extra token", "peer-policy " + testGuid + " - extra"},
		{"empty uuid token", "peer-policy " + testGuid + " "},
		{"double space", "peer-policy  " + testGuid + " -"},
		{"leading space", " peer-policy " + testGuid + " -"},
		{"tab separator", "peer-policy\t" + testGuid + " -"},
		{"newline in line", "peer-policy " + testGuid + " -\n"},
		{"carriage return", "peer-policy " + testGuid + " -\r"},
		{"NUL in uuid", "peer-policy " + testGuid + " 00\x00"},
		{"DEL in uuid", "peer-policy " + testGuid + " 00\x7f"},
		{"unknown command", "peer-get " + testGuid + " -"},
		{"command prefix", "peer-policyx " + testGuid + " -"},
		{"non-ascii token", "peer-policy " + testGuid + " é"},
		{"oversized line", "peer-policy " + testGuid + " " + strings.Repeat("a", MaxRequestBytes)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if policy, ok := ParsePeerPolicy(tc.line); ok {
				t.Fatalf("ParsePeerPolicy(%q) = %+v, want rejected", tc.line, policy)
			}
		})
	}
}

func TestIsPeerPolicyCommand(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"peer-policy", true},
		{"peer-policy ", true},
		{"peer-policy " + testGuid + " -", true},
		{"peer-policy  " + testGuid + " -", true},
		{"peer-policy " + testGuid + " zz", true},
		{"peer-get " + testGuid + " -", false},
		{"peer-policyx " + testGuid + " -", false},
		{" " + "peer-policy " + testGuid + " -", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isPeerPolicyCommand(tc.line); got != tc.want {
			t.Fatalf("isPeerPolicyCommand(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

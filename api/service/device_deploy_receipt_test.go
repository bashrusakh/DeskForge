package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"rustdesk-server/api/model"
)

func TestDeployReceiptBuildAndParseCanonical(t *testing.T) {
	guid := "0123456789abcdef0123456789abcdef"
	row := model.DeviceDeployment{
		RowId: 77, Id: "peer-1", UuidHex: deployUuidHex(1), PkHex: deployPkHex(1),
		TokenId: 5, OrganizationId: 9, ExpiresAt: 1700003600,
	}
	consumedAt := int64(1700000000)
	snapshot := fmt.Sprintf(
		"deskforge-deploy-receipt-v1\nid=%s\nuuid=%s\npk=%s\ntoken=%d\nexpires=%d\nconsumed=%d\n",
		row.Id, row.UuidHex, row.PkHex, row.TokenId, row.ExpiresAt, consumedAt,
	)
	sum := sha256.Sum256([]byte(snapshot))
	wantFingerprint := hex.EncodeToString(sum[:])
	wantReceipt := fmt.Sprintf("v1:%s:9:77:%s", guid, wantFingerprint)

	receipt, err := buildDeployReceipt(guid, row, consumedAt)
	if err != nil {
		t.Fatalf("buildDeployReceipt: %v", err)
	}
	if receipt != wantReceipt {
		t.Fatalf("receipt = %q, want %q", receipt, wantReceipt)
	}
	if len(receipt) > deployReceiptMaxBytes {
		t.Fatalf("receipt length = %d, want <= %d", len(receipt), deployReceiptMaxBytes)
	}
	parsed, err := parseDeployReceipt(receipt)
	if err != nil {
		t.Fatalf("parseDeployReceipt: %v", err)
	}
	if parsed.Guid != guid || parsed.OrganizationID != 9 || parsed.RowID != 77 ||
		parsed.Fingerprint != wantFingerprint {
		t.Fatalf("parsed receipt = %+v", parsed)
	}
	for _, invalid := range []struct {
		name  string
		guid  string
		org   uint
		rowID uint
	}{
		{"bad guid", "0123", 9, 77},
		{"zero org", guid, 0, 77},
		{"zero row", guid, 9, 0},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			invalidRow := row
			invalidRow.RowId = invalid.rowID
			invalidRow.OrganizationId = invalid.org
			if _, err := buildDeployReceipt(invalid.guid, invalidRow, consumedAt); err == nil {
				t.Fatal("buildDeployReceipt accepted invalid input")
			}
		})
	}
}

func TestParseDeployReceiptRejectsMalformed(t *testing.T) {
	guid := "0123456789abcdef0123456789abcdef"
	fingerprint := strings.Repeat("b", 64)
	valid := fmt.Sprintf("v1:%s:9:77:%s", guid, fingerprint)
	parts := strings.Split(valid, ":")
	withParts := func(next ...string) string { return strings.Join(next, ":") }
	mutate := func(index int, value string) string {
		copy := append([]string(nil), parts...)
		copy[index] = value
		return strings.Join(copy, ":")
	}
	cases := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"garbage", "not-a-receipt"},
		{"wrong version", mutate(0, "v2")},
		{"missing version", withParts(parts[1], parts[2], parts[3], parts[4])},
		{"extra field", withParts(parts[0], parts[1], parts[2], parts[3], parts[4], "0")},
		{"missing field", withParts(parts[0], parts[1], parts[2], parts[3])},
		{"short guid", mutate(1, guid[:31])},
		{"uppercase guid", mutate(1, strings.ToUpper(guid))},
		{"non hex guid", mutate(1, strings.Repeat("g", 32))},
		{"zero org", mutate(2, "0")},
		{"leading zero org", mutate(2, "09")},
		{"non decimal org", mutate(2, "0x9")},
		{"overlong org", mutate(2, "1"+strings.Repeat("0", 20))},
		{"zero row", mutate(3, "0")},
		{"leading zero row", mutate(3, "077")},
		{"short fingerprint", mutate(4, fingerprint[:63])},
		{"uppercase fingerprint", mutate(4, strings.ToUpper(fingerprint))},
		{"non hex fingerprint", mutate(4, strings.Repeat("z", 64))},
		{"leading space", " " + valid},
		{"trailing space", valid + " "},
		{"internal space", mutate(2, " 9")},
		{"non ascii", mutate(4, strings.Repeat("b", 63)+"é")},
		{"oversized", valid + strings.Repeat("0", deployReceiptMaxBytes)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := parseDeployReceipt(tc.value); err == nil {
				t.Fatalf("parseDeployReceipt(%q) = %+v, want rejection", tc.value, got)
			}
		})
	}
}

func TestHasValidDeployReceiptProof(t *testing.T) {
	guid := projectionGuid(0x71)
	otherGuid := projectionGuid(0x72)
	validReceipt := testDeployReceipt(t, guid, 7)
	peer := func() *model.Peer {
		guidCopy := guid
		return &model.Peer{RowId: 1, Guid: &guidCopy, MatchState: model.PeerMatchStateMatched}
	}
	lookupWith := func(guid, receipt string) *fakePeerClaimLookup {
		return &fakePeerClaimLookup{
			registrations: map[string]PeerRegistration{},
			receipts:      map[string]string{guid: receipt},
		}
	}
	basePeer := peer()
	cases := []struct {
		name   string
		peer   *model.Peer
		guid   string
		org    uint
		lookup PeerClaimLookup
		want   bool
	}{
		{"valid", basePeer, guid, 7, lookupWith(guid, validReceipt), true},
		{"nil peer", nil, guid, 7, lookupWith(guid, validReceipt), false},
		{"zero row id", &model.Peer{MatchState: model.PeerMatchStateMatched, Guid: basePeer.Guid}, guid, 7, lookupWith(guid, validReceipt), false},
		{"unmatched", &model.Peer{RowId: 1, Guid: basePeer.Guid, MatchState: model.PeerMatchStateQuarantined}, guid, 7, lookupWith(guid, validReceipt), false},
		{"nil guid", &model.Peer{RowId: 1, MatchState: model.PeerMatchStateMatched}, guid, 7, lookupWith(guid, validReceipt), false},
		{"other guid", &model.Peer{RowId: 1, Guid: &otherGuid, MatchState: model.PeerMatchStateMatched}, guid, 7, lookupWith(guid, validReceipt), false},
		{"zero org token", basePeer, guid, 0, lookupWith(guid, validReceipt), false},
		{"missing receipt", basePeer, guid, 7, lookupWith(guid, ""), false},
		{"malformed receipt", basePeer, guid, 7, lookupWith(guid, "v1:garbage"), false},
		{"wrong receipt guid", basePeer, guid, 7, lookupWith(guid, testDeployReceipt(t, otherGuid, 7)), false},
		{"wrong receipt org", basePeer, guid, 7, lookupWith(guid, testDeployReceipt(t, guid, 8)), false},
		{
			"lookup error", basePeer, guid, 7,
			&fakePeerClaimLookup{receiptErr: fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)},
			false,
		},
		{
			"lookup unavailable", basePeer, guid, 7,
			peerClaimOnlyLookup{lookup: lookupWith(guid, validReceipt)},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasValidDeployReceiptProof(tc.peer, tc.guid, tc.org, tc.lookup); got != tc.want {
				t.Fatalf("hasValidDeployReceiptProof = %v, want %v", got, tc.want)
			}
		})
	}
}

type peerClaimOnlyLookup struct {
	lookup PeerClaimLookup
}

func (l peerClaimOnlyLookup) GetRegistrationById(id string) (*PeerRegistration, error) {
	return l.lookup.GetRegistrationById(id)
}

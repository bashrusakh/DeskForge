package api

import (
	"encoding/json"
	"testing"

	"rustdesk-server/api/model"
)

// TestAddressBookPeerPayloadMatchesStockClientDecoder decodes the /ab/peers
// peer payload the way Peer.fromJson does in RustDesk 1.5.5
// (flutter/lib/models/peer_model.dart):
//
//	sameServer = json['same_server'];          // bool?
//	forceAlwaysRelay = json['forceAlwaysRelay'] == 'true',
func TestAddressBookPeerPayloadMatchesStockClientDecoder(t *testing.T) {
	tests := []struct {
		name             string
		sameServer       bool
		forceAlwaysRelay bool
	}{
		{name: "both false"},
		{name: "same server only", sameServer: true},
		{name: "force relay only", forceAlwaysRelay: true},
		{name: "both true", sameServer: true, forceAlwaysRelay: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload, err := NewAddressBookPeerPayload(&model.AddressBook{
				Id:               "peer-id",
				ForceAlwaysRelay: test.forceAlwaysRelay,
				SameServer:       test.sameServer,
			}, true)
			if err != nil {
				t.Fatalf("build peer payload: %v", err)
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal peer payload: %v", err)
			}

			var decoded struct {
				SameServer       *bool           `json:"same_server"`
				ForceAlwaysRelay json.RawMessage `json:"forceAlwaysRelay"`
				SameServerCompat *bool           `json:"sameServer"`
			}
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatalf("decode peer payload: %v", err)
			}

			// sameServer is a bool?, so an absent or null key keeps the client
			// default and any other type fails the assignment.
			if decoded.SameServer == nil {
				t.Errorf("same_server absent, the client keeps its null default (stored %v)", test.sameServer)
			} else if *decoded.SameServer != test.sameServer {
				t.Errorf("client sameServer = %v, stored = %v", *decoded.SameServer, test.sameServer)
			}

			// A JSON bool never equals the string 'true', so the raw value must
			// be a JSON string for the client to derive the stored value.
			rawForceAlwaysRelay := string(decoded.ForceAlwaysRelay)
			if rawForceAlwaysRelay == "" || rawForceAlwaysRelay[0] != '"' {
				t.Errorf("forceAlwaysRelay = %s, the client compares it to the string \"true\"", rawForceAlwaysRelay)
			}
			if derived := rawForceAlwaysRelay == `"true"`; derived != test.forceAlwaysRelay {
				t.Errorf("client forceAlwaysRelay = %v, stored = %v", derived, test.forceAlwaysRelay)
			}

			// The camelCase spelling stays during the transition.
			if decoded.SameServerCompat == nil || *decoded.SameServerCompat != test.sameServer {
				t.Errorf("legacy sameServer = %v, stored = %v", decoded.SameServerCompat, test.sameServer)
			}
		})
	}
}

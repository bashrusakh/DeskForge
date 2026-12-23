package service

import (
	"testing"

	"rustdesk-server/api/model"
)

// A page or batch slice can hold only one row of an Id whose complete matched
// set has several. Uniqueness is counted over the database, so the truncated
// row must not get presence.
func TestApplyUniqueMatchedPresenceCountsCompleteMatchedSet(t *testing.T) {
	db := newPeerSessionTestDB(t)
	for _, peer := range []*model.Peer{
		{Id: "ambiguous", Guid: auditGuidPtr(projectionGuid(0x91)), MatchState: model.PeerMatchStateMatched, HbbsOnline: true},
		{Id: "ambiguous", Guid: auditGuidPtr(projectionGuid(0x92)), MatchState: model.PeerMatchStateMatched},
		{Id: "unique", Guid: auditGuidPtr(projectionGuid(0x93)), MatchState: model.PeerMatchStateMatched, HbbsOnline: true},
	} {
		mustCreatePeer(t, db, peer)
	}

	// This slice is a page: it holds one row of "ambiguous" while the second
	// matched row of that Id lies beyond the truncation.
	page := []*model.Peer{
		{Id: "ambiguous", MatchState: model.PeerMatchStateMatched, HbbsOnline: true},
		{Id: "unique", MatchState: model.PeerMatchStateMatched, HbbsOnline: true},
		{Id: "unique", MatchState: model.PeerMatchStateQuarantined, HbbsOnline: true},
	}
	if err := AllService.PeerService.ApplyUniqueMatchedPresence(page, 100, 100); err != nil {
		t.Fatalf("apply presence: %v", err)
	}
	if got := page[0].Presence; got != "" {
		t.Errorf("truncated ambiguous Id presence = %q, want empty", got)
	}
	if got := page[1].Presence; got != model.PeerPresenceOnline {
		t.Errorf("unique matched Id presence = %q, want online", got)
	}
	if got := page[2].Presence; got != "" {
		t.Errorf("non-matched row presence = %q, want empty", got)
	}
}

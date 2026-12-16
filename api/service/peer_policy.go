package service

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// ManagedRegistration answers the loopback policy query HBBS uses for
// registration-continuity decisions. It is the typed handler behind
// api/internalcmd and reads through the package database. ctx bounds the
// query; the caller answers ERROR when it expires.
func (ps *PeerService) ManagedRegistration(ctx context.Context, guid string) (bool, error) {
	return ManagedPeerRegistration(ctx, DB, guid)
}

// ManagedPeerRegistration computes whether the peer projection row for guid is
// a managed registration. It selects only the projection columns the decision
// needs and runs the query under ctx, so a stalled database or pool wait is
// cancelled by the caller's deadline.
//
//   - No row for the GUID: not managed, no error.
//   - MatchState is not matched (unreconciled, quarantined or registration
//     gone): never managed, whatever assignment or group the stale row keeps.
//   - Matched and (assignment is unverified or verified, or GroupId is not
//     zero): managed.
//
// A database or context error is returned so the caller can answer ERROR and
// HBBS can fail closed.
func ManagedPeerRegistration(ctx context.Context, db *gorm.DB, guid string) (bool, error) {
	if db == nil {
		return false, errors.New("managed registration: no database")
	}
	var peer model.Peer
	err := db.WithContext(ctx).
		Select("match_state", "assignment_state", "group_id").
		Where("guid = ?", guid).
		First(&peer).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("managed registration: %w", err)
	}
	// A driver may return a row after the deadline; that answer is not
	// trustworthy, so report the context error instead.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, fmt.Errorf("managed registration: %w", ctxErr)
	}
	if peer.MatchState != model.PeerMatchStateMatched {
		return false, nil
	}
	if peer.AssignmentState == model.PeerAssignmentStateUnverified ||
		peer.AssignmentState == model.PeerAssignmentStateVerified ||
		peer.GroupId != 0 {
		return true, nil
	}
	return false, nil
}

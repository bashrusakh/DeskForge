package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// PolicyHandler serves the loopback internal command channel. PeerService
// answers the peer-policy continuity query, AccessService the typed admission
// decision and DeviceDeploymentService the registration deployment check; all
// are stateless and read the package database.
type PolicyHandler struct {
	PeerService
	AccessService
	DeviceDeploymentService
}

// Admission is the admission command as served by the loopback listener: the
// same decision as DecideAdmission, bounded by the per-command context so a
// stalled database read is cancelled. token is the presented session secret
// and switchCode the presented switch code; neither is ever logged.
//
// For an allowed RELAY decision it also carries the bounded commercial
// context (class, scope, channel and bandwidth caps) that HBBS forwards to
// HBBR with the relay grant. With the activation profile off the context is
// empty and the answer is exactly the ACL verdict, byte for byte.
func (h *PolicyHandler) Admission(ctx context.Context, guid string, operatorId uint, route model.AccessRoute, token, switchCode string) (model.AdmissionAnswer, error) {
	decision, err := decideAdmission(ctx, DB, guid, operatorId, route, token, switchCode)
	answer := model.AdmissionAnswer{AccessDecision: decision}
	if err != nil || !decision.Allow || route != model.AccessRouteRelay {
		return answer, err
	}
	answer.RelayCommercialContext = relayCommercialContext(ctx, license(), operatorId)
	return answer, nil
}

// DecideAdmission decides one admission request: may the session claiming
// operatorId open the registration guid on route?
//
// Rules, in order:
//
//  1. A presented token without a claimed operator (operatorId 0) is denied
//     with session_invalid: a session is never downgraded to anonymous.
//  2. A claimed operator without a token is an inconsistent claim and is
//     denied with session_invalid.
//  3. A presented token must name an existing UserToken row (indexed lookup)
//     whose UserId is exactly operatorId and whose ExpiredAt is in the
//     future. Missing, revoked, expired and foreign tokens all deny with
//     session_invalid and admission never falls back to anonymous.
//  4. Only a consistent claim reaches DecideRegistrationAccess, which reloads
//     the operator account and the registration and applies the ACL matrix.
//     operatorId 0 is anonymous.
//  5. switchCode is independent of the session: a live switch grant only feeds
//     the SwitchBypass policy rule, which defaults off, and a mismatching code
//     changes nothing.
//
// Admission deliberately does not apply the admin-console MFA-enrollment
// policy (AdminMFAEnrollmentRequired): it validates the session row (exists,
// owner, expiry) and the account status through the ACL service, but the
// adopted TZ separates the administrative role from remote-access permission.
// A pending administrator enrollment therefore blocks a new admin-console
// login, not device admission, and established sessions are not terminated.
//
// route is typed and reserved: the current matrix is route-independent and no
// route value changes a decision. A database failure returns a deny decision
// with evaluation_error plus the error, so the caller fails closed.
func (as *AccessService) DecideAdmission(guid string, operatorId uint, route model.AccessRoute, token, switchCode string) (model.AccessDecision, error) {
	return decideAdmission(context.Background(), DB, guid, operatorId, route, token, switchCode)
}

// decideAdmission is the database-explicit core shared by both entry points.
func decideAdmission(ctx context.Context, db *gorm.DB, guid string, operatorId uint, route model.AccessRoute, token, switchCode string) (model.AccessDecision, error) {
	if db == nil {
		return accessDecisionError(errors.New("admission: no database"))
	}
	invalidSession := model.AccessDecision{Reason: model.AccessReasonSessionInvalid}
	if token != "" && operatorId == 0 {
		return invalidSession, nil
	}
	if token == "" && operatorId != 0 {
		return invalidSession, nil
	}
	if token != "" {
		var session model.UserToken
		err := db.WithContext(ctx).
			Select("user_id", "expired_at").
			Where("token = ?", token).
			First(&session).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return invalidSession, nil
		}
		if err != nil {
			return accessDecisionError(fmt.Errorf("admission: load session: %w", err))
		}
		if session.UserId != operatorId || session.ExpiredAt <= time.Now().Unix() {
			return invalidSession, nil
		}
	}
	return DecideRegistrationAccess(db.WithContext(ctx), guid, operatorId, operatorId == 0, route, switchCode)
}

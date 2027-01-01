package service

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net/url"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

var ErrMFA = errors.New("invalid or expired verification; sign in again if necessary")
var ErrMFABlocked = errors.New("too many two-factor verification attempts; try again later")
var ErrMFAExpired = fmt.Errorf("%w: challenge expired", ErrMFA)
var ErrMFAInvalidCode = fmt.Errorf("%w: incorrect factor", ErrMFA)
var ErrRecentLogin = errors.New("sign in again before changing account credentials")
var ErrMFASetup = errors.New("sign in again before changing two-factor authentication")
var ErrMFAEnrollmentRequired = errors.New("administrator must enroll two-factor authentication in the web admin panel")
var ErrMFARequiredByPolicy = errors.New("two-factor authentication is required for administrators")
var ErrMFAEnrollmentUnavailable = errors.New("administrator two-factor enrollment requires SECRET_ENCRYPTION_KEY")

const mfaEnrollmentPrefix = "enroll:"

// MandatoryMFARequired reports whether the mandatory console 2FA policy covers
// u. Global administrators follow app.require-admin-mfa; self-service
// organization administrators follow app.require-org-admin-mfa only while the
// organization feature is enabled. Roles come from the stored account, never
// from a token or request.
func (us *UserService) MandatoryMFARequired(u *model.User) bool {
	if u == nil || Config == nil {
		return false
	}
	if Config.App.RequireAdminMFA && us.IsAdmin(u) {
		return true
	}
	return organizationsFeatureEnabled() && Config.App.RequireOrgAdminMFA &&
		u.Role == model.RoleSelfService && u.OrgRole == model.OrgRoleAdmin
}

func (us *UserService) AdminMFAEnrollmentRequired(u *model.User) bool {
	return us.MandatoryMFARequired(u) && u.MFASecret == ""
}

// An enrollment challenge has a separate namespace and cannot be passed to
// FinishLogin (which accepts only a 64-character verification challenge).
func IsMFAEnrollmentChallenge(challenge string) bool {
	return len(challenge) == len(mfaEnrollmentPrefix)+64 && strings.HasPrefix(challenge, mfaEnrollmentPrefix)
}

const mfaLifetime = 5 * time.Minute

func mfaRandom(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func mfaDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func mfaFingerprint(u *model.User) string {
	return mfaDigest(u.Password + "\x00" + u.MFASecret)
}

func lockedAccount(tx *gorm.DB, id uint) (*model.User, error) {
	var u model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, id).Error; err != nil {
		return nil, err
	}
	if u.Status != model.COMMON_STATUS_ENABLE {
		return nil, ErrMFA
	}
	disabled, err := organizationDisabledForUser(tx, &u)
	if err != nil {
		return nil, err
	}
	if disabled {
		return nil, ErrOrganizationDisabled
	}
	return &u, nil
}

// TOTP permits one clock step of skew, but a successfully used time step
// cannot be replayed, including across web/native login routes.
func totpStep(secret, code string, now time.Time, last int64) (int64, bool) {
	step := now.Unix() / 30
	var highest int64
	matched := false
	for _, offset := range []int64{-1, 0, 1} {
		candidate := step + offset
		ok, err := totp.ValidateCustom(code, secret, time.Unix(candidate*30, 0), totp.ValidateOpts{
			Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil || !ok {
			continue
		}
		// Adjacent time steps can have identical digits. Never skip a
		// previously used matching step or accept the same digits twice.
		if candidate <= last {
			return 0, false
		}
		highest, matched = candidate, true
	}
	return highest, matched
}

func newRecoveryCodes() ([]string, string, error) {
	codes := make([]string, 10)
	hashes := make([]string, len(codes))
	for i := range codes {
		code, err := mfaRandom(16)
		if err != nil {
			return nil, "", err
		}
		codes[i] = code
		hashes[i] = mfaDigest(code)
	}
	return codes, strings.Join(hashes, ","), nil
}

func consumeRecovery(stored, code string) (string, bool) {
	if len(code) != 32 || stored == "" {
		return stored, false
	}
	hashes := strings.Split(stored, ",")
	digest := mfaDigest(strings.ToLower(code))
	for i, h := range hashes {
		if subtle.ConstantTimeCompare([]byte(h), []byte(digest)) == 1 {
			return strings.Join(append(hashes[:i], hashes[i+1:]...), ","), true
		}
	}
	return stored, false
}

// verifyFactor updates the account under the same lock as session issuance.
// A bad attempt is committed (not rolled back) so requesting a new challenge
// does not reset the per-account limit.
func verifyFactor(tx *gorm.DB, u *model.User, code string, now time.Time) (bool, error) {
	if u.MFASecret == "" {
		return false, nil
	}
	if u.MFABlockedUntil > now.Unix() {
		return false, ErrMFABlocked
	}
	if !utils.IsEncryptedSecret(u.MFASecret) {
		return false, ErrMFA
	}
	seed, err := utils.DecryptSecret(u.MFASecret)
	if err != nil {
		return false, err
	}
	changes := map[string]interface{}{}
	step, valid := totpStep(seed, strings.TrimSpace(code), now, u.MFALastStep)
	if valid {
		changes["mfa_last_step"] = step
	} else if remaining, ok := consumeRecovery(u.MFARecovery, strings.TrimSpace(code)); ok {
		valid = true
		changes["mfa_recovery"] = remaining
	}
	if valid {
		changes["mfa_failures"] = 0
		changes["mfa_blocked_until"] = 0
	} else {
		// Keep the escalation across challenges and expired lockouts; a
		// successful factor or operator reset clears it. Cap at one day.
		failures := u.MFAFailures + 1
		if failures > 25 {
			failures = 21
		}
		if failures%5 == 0 {
			delays := [...]time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}
			changes["mfa_blocked_until"] = now.Add(delays[failures/5-1]).Unix()
		}
		changes["mfa_failures"] = failures
	}
	return valid, tx.Model(u).Updates(changes).Error
}

func loginLogOrganizationID(u *model.User) uint {
	if u == nil || isGlobalStaffRole(effectiveUserRole(u)) {
		return 0
	}
	return u.OrganizationId
}

func (us *UserService) issueSession(tx *gorm.DB, u *model.User, log *model.LoginLog, inheritedAuthenticatedAt *int64) (*model.UserToken, error) {
	if us.AdminMFAEnrollmentRequired(u) {
		return nil, ErrMFAEnrollmentRequired
	}
	token := us.GenerateToken(u)
	if token == "" {
		return nil, errors.New("cannot generate access token")
	}
	authenticatedAt := time.Now().Unix()
	if inheritedAuthenticatedAt != nil {
		authenticatedAt = *inheritedAuthenticatedAt
	}
	ut := &model.UserToken{
		UserId: u.Id, Token: token, DeviceUuid: log.Uuid, DeviceId: log.DeviceId,
		ExpiredAt: us.UserTokenExpireTimestamp(), AuthenticatedAt: authenticatedAt,
	}
	if err := tx.Create(ut).Error; err != nil {
		return nil, err
	}
	log.UserId, log.UserTokenId = u.Id, ut.Id
	log.OrganizationId = loginLogOrganizationID(u)
	if err := tx.Create(log).Error; err != nil {
		return nil, err
	}
	return ut, nil
}

func loginUserOrganizationID(db *gorm.DB, userID uint) (uint, error) {
	var snapshot model.User
	if err := db.Select("id", "organization_id").First(&snapshot, userID).Error; err != nil {
		return 0, err
	}
	return snapshot.OrganizationId, nil
}

func lockLoginAccountTx(tx *gorm.DB, userID, preOrgID uint) (*model.User, error) {
	if organizationsFeatureEnabled() && preOrgID > 0 {
		if _, err := LockOrganizationForShare(tx, preOrgID); err != nil {
			if errors.Is(err, ErrOrgContextDenied) || errors.Is(err, ErrOrganizationDisabled) ||
				errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, ErrOrganizationDisabled
			}
			return nil, err
		}
	}
	u, err := lockedAccount(tx, userID)
	if err != nil {
		return nil, err
	}
	if organizationsFeatureEnabled() && u.OrganizationId != preOrgID {
		return nil, errIdentityOrganizationChanged
	}
	return u, nil
}

func loginDescription(value string) string {
	// PostgreSQL text columns reject embedded NUL even in short strings.
	value = strings.ReplaceAll(value, "\x00", "")
	n := 0
	for i := range value {
		if n == 256 {
			return value[:i]
		}
		n++
	}
	return value
}

// BeginLogin is called only after password or OIDC authentication. It either
// issues a normal session or returns a short-lived, non-authorizing challenge.
func (us *UserService) BeginLogin(authenticated *model.User, log *model.LoginLog) (*model.UserToken, string, error) {
	return us.BeginLoginWithInheritedAuth(authenticated, log, nil, 0)
}

// BeginLoginWithInheritedAuth preserves the full-login instant for session-derived
// OAuth handoffs. Nil denotes independent first-factor authentication.
func (us *UserService) BeginLoginWithInheritedAuth(authenticated *model.User, log *model.LoginLog, inheritedAuthenticatedAt *int64, sourceSessionID uint) (*model.UserToken, string, error) {
	return us.beginLogin(authenticated, log, inheritedAuthenticatedAt, sourceSessionID, false)
}

// BeginAdminLogin is used only by the web-admin login routes. Native clients
// cannot start an enrollment or supersede an in-flight enrollment by retrying.
func (us *UserService) BeginAdminLogin(authenticated *model.User, log *model.LoginLog, inheritedAuthenticatedAt *int64, sourceSessionID uint) (*model.UserToken, string, error) {
	return us.beginLogin(authenticated, log, inheritedAuthenticatedAt, sourceSessionID, true)
}

func (us *UserService) beginLogin(authenticated *model.User, log *model.LoginLog, inheritedAuthenticatedAt *int64, sourceSessionID uint, allowEnrollment bool) (*model.UserToken, string, error) {
	// Bound descriptive metadata to the MySQL string-column limit without
	// truncating the identity fields recorded on the login log.
	log.Client = loginDescription(log.Client)
	log.Platform = loginDescription(log.Platform)
	attempts := 1
	if organizationsFeatureEnabled() {
		attempts = 3
	}
	for attempt := 0; attempt < attempts; attempt++ {
		var token *model.UserToken
		var challenge string
		var preOrgID uint
		if organizationsFeatureEnabled() {
			orgID, err := loginUserOrganizationID(DB, authenticated.Id)
			if err != nil {
				return nil, "", err
			}
			preOrgID = orgID
		}
		err := DB.Transaction(func(tx *gorm.DB) error {
			var u *model.User
			var err error
			if organizationsFeatureEnabled() {
				u, err = lockLoginAccountTx(tx, authenticated.Id, preOrgID)
			} else {
				u, err = lockedAccount(tx, authenticated.Id)
			}
			if err != nil {
				return err
			}
			if u.Password != authenticated.Password {
				return ErrMFA
			}
			if inheritedAuthenticatedAt != nil {
				if _, err := validSourceSession(tx, u.Id, sourceSessionID, time.Now()); err != nil {
					return err
				}
			}
			enroll := us.AdminMFAEnrollmentRequired(u)
			if enroll {
				// A pre-policy bearer session is not an independent first factor.
				if !allowEnrollment || inheritedAuthenticatedAt != nil {
					return ErrMFAEnrollmentRequired
				}
				if !utils.HasSecretEncryptionKey() {
					return ErrMFAEnrollmentUnavailable
				}
			} else if u.MFASecret == "" {
				token, err = us.issueSession(tx, u, log, inheritedAuthenticatedAt)
				return err
			}
			if u.MFABlockedUntil > time.Now().Unix() {
				return ErrMFABlocked
			}
			challenge, err = mfaRandom(32)
			if err != nil {
				return err
			}
			if enroll {
				challenge = mfaEnrollmentPrefix + challenge
			}
			pending := &model.MFAChallenge{
				UserId: u.Id, Digest: mfaDigest(challenge), Fingerprint: mfaFingerprint(u),
				ExpiresAt: time.Now().Add(mfaLifetime).Unix(), Client: log.Client,
				InheritedAuthenticatedAt: inheritedAuthenticatedAt, SourceSessionID: sourceSessionID,
				DeviceId: log.DeviceId, Uuid: log.Uuid, Ip: log.Ip, Type: log.Type, Platform: log.Platform,
			}
			return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(pending).Error
		})
		if errors.Is(err, errIdentityOrganizationChanged) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return token, challenge, nil
	}
	return nil, "", errIdentityOrganizationChanged
}

func (us *UserService) FinishLogin(challenge, code string) (*model.User, *model.UserToken, error) {
	return us.finishLogin(challenge, code, time.Now)
}

func (us *UserService) finishLogin(challenge, code string, clock func() time.Time) (*model.User, *model.UserToken, error) {
	if len(challenge) != 64 || len(code) > 64 || strings.TrimSpace(code) == "" {
		return nil, nil, ErrMFA
	}
	var initial model.MFAChallenge
	if err := DB.Where("digest = ?", mfaDigest(challenge)).First(&initial).Error; err != nil {
		return nil, nil, ErrMFAExpired
	}
	attempts := 1
	if organizationsFeatureEnabled() {
		attempts = 3
	}
	for attempt := 0; attempt < attempts; attempt++ {
		var pending = initial
		var user *model.User
		var token *model.UserToken
		var log model.LoginLog
		var preOrgID uint
		if organizationsFeatureEnabled() {
			orgID, err := loginUserOrganizationID(DB, initial.UserId)
			if err != nil {
				return nil, nil, ErrMFAExpired
			}
			preOrgID = orgID
		}
		err := DB.Transaction(func(tx *gorm.DB) error {
			var err error
			if organizationsFeatureEnabled() {
				user, err = lockLoginAccountTx(tx, initial.UserId, preOrgID)
			} else {
				user, err = lockedAccount(tx, initial.UserId)
			}
			if err != nil {
				return err
			}
			if err := tx.Where("user_id = ? AND digest = ?", user.Id, mfaDigest(challenge)).First(&pending).Error; err != nil {
				return ErrMFAExpired
			}
			now := clock()
			if pending.ExpiresAt <= now.Unix() || pending.Fingerprint != mfaFingerprint(user) {
				return ErrMFAExpired
			}
			if pending.InheritedAuthenticatedAt != nil {
				if _, err := validSourceSession(tx, user.Id, pending.SourceSessionID, now); err != nil {
					return ErrMFAExpired
				}
			}
			if Config.App.DisablePwdLogin && pending.Type == model.LoginLogTypeAccount {
				return ErrMFA
			}
			valid, err := verifyFactor(tx, user, code, now)
			if err != nil || !valid {
				return err
			}
			if err := tx.Delete(&pending).Error; err != nil {
				return err
			}
			log = model.LoginLog{
				UserId: user.Id, Client: pending.Client, DeviceId: pending.DeviceId,
				Uuid: pending.Uuid, Ip: pending.Ip, Type: pending.Type, Platform: pending.Platform,
			}
			token, err = us.issueSession(tx, user, &log, pending.InheritedAuthenticatedAt)
			return err
		})
		if errors.Is(err, errIdentityOrganizationChanged) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if token == nil {
			return nil, nil, ErrMFAInvalidCode
		}
		return user, token, nil
	}
	return nil, nil, errIdentityOrganizationChanged
}

type MFAEnrollment struct {
	Secret string `json:"secret"`
	QR     string `json:"qr"`
	Proof  string `json:"proof"`
}

type enrollmentProof struct {
	UserId      uint
	Session     string
	Seed        string
	Fingerprint string
	ExpiresAt   int64
}

// A recent full login is required for enrollment. The short-lived encrypted
// proof binds the generated seed to that session, without a second cache/table.
func validSourceSession(tx *gorm.DB, userID, sessionID uint, now time.Time) (*model.UserToken, error) {
	var session model.UserToken
	if sessionID == 0 || tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND user_id = ?", sessionID, userID).First(&session).Error != nil ||
		session.ExpiredAt <= now.Unix() {
		return nil, ErrRecentLogin
	}
	return &session, nil
}

func isRecentSession(session *model.UserToken, now int64) bool {
	return session.ExpiredAt > now && session.AuthenticatedAt > 0 &&
		session.AuthenticatedAt <= now && session.AuthenticatedAt >= now-int64(mfaLifetime/time.Second)
}

// RequireRecentSession guards credential changes which could otherwise create
// a new independent first factor from an old bearer session.
func (us *UserService) RequireRecentSession(userID uint, token string) error {
	if err := recentSession(DB, userID, token); err != nil {
		return ErrRecentLogin
	}
	return nil
}

func recentSession(tx *gorm.DB, userID uint, token string) error {
	var session model.UserToken
	if err := tx.Where("user_id = ? AND token = ?", userID, token).First(&session).Error; err != nil {
		return ErrMFASetup
	}
	now := time.Now().Unix()
	if !isRecentSession(&session, now) {
		return ErrMFASetup
	}
	return nil
}

func (us *UserService) StartMFA(userID uint, token string) (*MFAEnrollment, error) {
	if err := utils.RequireSecretEncryptionKey(); err != nil {
		return nil, err
	}
	u := us.InfoById(userID)
	if u.Id == 0 || !us.CheckUserEnable(u) || u.MFASecret != "" {
		return nil, ErrMFASetup
	}
	if err := recentSession(DB, userID, token); err != nil {
		return nil, err
	}
	return newMFAEnrollment(u, token)
}

// StartRequiredMFA accepts only a first-factor enrollment challenge. It
// never creates a bearer session, and the proof is bound to the challenge.
func (us *UserService) StartRequiredMFA(challenge string) (*MFAEnrollment, error) {
	if !IsMFAEnrollmentChallenge(challenge) {
		return nil, ErrMFASetup
	}
	var pending model.MFAChallenge
	if err := DB.Where("digest = ?", mfaDigest(challenge)).First(&pending).Error; err != nil {
		return nil, ErrMFASetup
	}
	var enrollment *MFAEnrollment
	err := DB.Transaction(func(tx *gorm.DB) error {
		u, err := lockedAccount(tx, pending.UserId)
		if err != nil {
			return err
		}
		if err := us.checkRequiredMFAChallenge(tx, u, challenge); err != nil {
			return err
		}
		enrollment, err = newMFAEnrollment(u, challenge)
		return err
	})
	if err != nil {
		return nil, err
	}
	return enrollment, nil
}

func (us *UserService) checkRequiredMFAChallenge(tx *gorm.DB, u *model.User, challenge string) error {
	if !IsMFAEnrollmentChallenge(challenge) || !us.AdminMFAEnrollmentRequired(u) {
		return ErrMFASetup
	}
	var pending model.MFAChallenge
	if err := tx.Where("user_id = ? AND digest = ?", u.Id, mfaDigest(challenge)).First(&pending).Error; err != nil {
		return ErrMFASetup
	}
	if pending.ExpiresAt <= time.Now().Unix() || pending.Fingerprint != mfaFingerprint(u) ||
		pending.InheritedAuthenticatedAt != nil || pending.SourceSessionID != 0 ||
		(Config.App.DisablePwdLogin && pending.Type == model.LoginLogTypeAccount) {
		return ErrMFASetup
	}
	return nil
}

func newMFAEnrollment(u *model.User, credential string) (*MFAEnrollment, error) {
	if err := utils.RequireSecretEncryptionKey(); err != nil {
		return nil, err
	}
	// Bound the escaped label, not the rune count: Unicode usernames can
	// expand substantially in an otpauth URI. Preserve ordinary labels.
	label := u.Username
	if len(url.PathEscape(label)) > 256 {
		label = fmt.Sprintf("account-%d", u.Id)
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: label})
	if err != nil {
		return nil, err
	}
	qr, err := key.Image(200, 200)
	if err != nil {
		return nil, err
	}
	var image bytes.Buffer
	if err := png.Encode(&image, qr); err != nil {
		return nil, err
	}
	data, err := json.Marshal(enrollmentProof{
		UserId:      u.Id,
		Session:     mfaDigest(credential),
		Seed:        key.Secret(),
		Fingerprint: mfaFingerprint(u),
		ExpiresAt:   time.Now().Add(mfaLifetime).Unix(),
	})
	if err != nil {
		return nil, err
	}
	proof, err := utils.EncryptSecret(string(data))
	if err != nil {
		return nil, err
	}
	return &MFAEnrollment{
		Secret: key.Secret(),
		QR:     "data:image/png;base64," + base64.StdEncoding.EncodeToString(image.Bytes()),
		Proof:  proof,
	}, nil
}

func revokeMFASessions(tx *gorm.DB, id uint) error {
	if err := tx.Where("user_id = ?", id).Delete(&model.MFAChallenge{}).Error; err != nil {
		return err
	}
	return tx.Where("user_id = ?", id).Delete(&model.UserToken{}).Error
}

func (us *UserService) EnableMFA(userID uint, token, proof, code string) ([]string, error) {
	return us.enableMFA(userID, token, proof, code, false)
}

// EnableRequiredMFA consumes the enrollment challenge and returns recovery
// codes only. The administrator must authenticate again to obtain a token.
func (us *UserService) EnableRequiredMFA(challenge, proof, code string) ([]string, error) {
	if !IsMFAEnrollmentChallenge(challenge) {
		return nil, ErrMFASetup
	}
	var pending model.MFAChallenge
	if err := DB.Where("digest = ?", mfaDigest(challenge)).First(&pending).Error; err != nil {
		return nil, ErrMFASetup
	}
	return us.enableMFA(pending.UserId, challenge, proof, code, true)
}

func (us *UserService) enableMFA(userID uint, token, proof, code string, required bool) ([]string, error) {
	if len(proof) > 4096 || !utils.IsEncryptedSecret(proof) {
		return nil, ErrMFASetup
	}
	plain, err := utils.DecryptSecret(proof)
	if err != nil {
		return nil, ErrMFASetup
	}
	var p enrollmentProof
	if err := json.Unmarshal([]byte(plain), &p); err != nil || p.UserId != userID || p.Session != mfaDigest(token) {
		return nil, ErrMFASetup
	}
	var codes []string
	err = DB.Transaction(func(tx *gorm.DB) error {
		u, err := lockedAccount(tx, userID)
		if err != nil {
			return err
		}
		now := time.Now()
		if u.MFASecret != "" || p.ExpiresAt <= now.Unix() || p.Fingerprint != mfaFingerprint(u) {
			return ErrMFASetup
		}
		if required {
			if err := us.checkRequiredMFAChallenge(tx, u, token); err != nil {
				return err
			}
		} else {
			if us.AdminMFAEnrollmentRequired(u) {
				return ErrMFAEnrollmentRequired
			}
			if err := recentSession(tx, userID, token); err != nil {
				return err
			}
		}
		step, ok := totpStep(p.Seed, code, now, 0)
		if !ok {
			return ErrMFA
		}
		seed, err := utils.EncryptSecret(p.Seed)
		if err != nil {
			return err
		}
		var hashes string
		codes, hashes, err = newRecoveryCodes()
		if err != nil {
			return err
		}
		if err := tx.Model(u).Updates(map[string]interface{}{
			"mfa_secret": seed, "mfa_recovery": hashes, "mfa_last_step": step,
			"mfa_failures": 0, "mfa_blocked_until": 0,
		}).Error; err != nil {
			return err
		}
		return revokeMFASessions(tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

func clearMFA(tx *gorm.DB, u *model.User) error {
	if err := tx.Model(u).Updates(map[string]interface{}{
		"mfa_secret": "", "mfa_recovery": "", "mfa_last_step": 0,
		"mfa_failures": 0, "mfa_blocked_until": 0,
	}).Error; err != nil {
		return err
	}
	return revokeMFASessions(tx, u.Id)
}

func (us *UserService) DisableMFA(userID uint, token string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		u, err := lockedAccount(tx, userID)
		if err != nil {
			return err
		}
		if u.MFASecret == "" {
			return ErrMFASetup
		}
		if us.MandatoryMFARequired(u) {
			return ErrMFARequiredByPolicy
		}
		// All sessions issued for an enrolled account have already passed
		// MFA, and enrollment revoked every earlier session. A recent full
		// login is sufficient, including login with the last recovery code.
		if err := recentSession(tx, userID, token); err != nil {
			return err
		}
		return clearMFA(tx, u)
	})
}

// RegenerateRecoveryCodes replaces (never retrieves) the backup codes after
// a recent full login. Revocation matches enable/disable, so lost responses
// can be recovered by signing in with the authenticator and trying again.
func (us *UserService) RegenerateRecoveryCodes(userID uint, token string) ([]string, error) {
	var codes []string
	err := DB.Transaction(func(tx *gorm.DB) error {
		u, err := lockedAccount(tx, userID)
		if err != nil {
			return err
		}
		if u.MFASecret == "" {
			return ErrMFASetup
		}
		if err := recentSession(tx, userID, token); err != nil {
			return err
		}
		var hashes string
		codes, hashes, err = newRecoveryCodes()
		if err != nil {
			return err
		}
		if err := tx.Model(u).Update("mfa_recovery", hashes).Error; err != nil {
			return err
		}
		return revokeMFASessions(tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// UnlockMFA clears only the account's factor-attempt counter and lockout.
// It is reserved for the local server operator, not exposed through the API.
func (us *UserService) UnlockMFA(username string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("username = ?", username).First(&u).Error; err != nil {
			return err
		}
		return tx.Model(&u).UpdateColumns(map[string]interface{}{
			"mfa_failures": 0, "mfa_blocked_until": 0,
		}).Error
	})
}

// ResetMFA is reserved for the local server operator's recovery command.
func (us *UserService) ResetMFA(username string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("username = ?", username).First(&u).Error; err != nil {
			return err
		}
		return clearMFA(tx, &u)
	})
}

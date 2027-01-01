package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

var (
	ErrProductSettingInvalid = errors.New("invalid product setting")
	ErrProductSettingLocked  = errors.New("setting is deployment-managed")
	ErrProductSettingDenied  = errors.New("administrator access required")
)

// Change is the only web-facing persistence boundary. Re-check the current
// role and fresh full-login session under the same transaction as the write.
// Audit and override commit together; failed audit cannot leave a saved policy.
func (s *ProductSettings) Change(userID uint, token, ip, name string, value json.RawMessage, reset bool) error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	if s.restartRequested {
		return ErrProductRestartPending
	}
	f, ok := findProductField(name)
	if !ok {
		return ErrProductSettingInvalid
	}
	if !organizationMFASettingEnabled(name) {
		return ErrProductSettingInvalid
	}
	if s.isLocked(f) {
		return ErrProductSettingLocked
	}
	if err := requireLDAPAdministration(name); err != nil {
		return err
	}
	if reset && len(value) != 0 {
		return ErrProductSettingInvalid
	}
	if !reset {
		candidate := s.base
		if err := f.set(&candidate, value); err != nil {
			return fmt.Errorf("%w: %v", ErrProductSettingInvalid, err)
		}
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		account, err := s.authorizeChange(tx, userID, token)
		if err != nil {
			return err
		}
		// Check the resulting MFA policy before saving or resetting it. An
		// enrollment-required policy cannot work without the encryption key.
		if name == "app.require-admin-mfa" || name == "app.require-org-admin-mfa" {
			candidate := s.base
			if !reset {
				if err := f.set(&candidate, value); err != nil {
					return ErrProductSettingInvalid
				}
			}
			required, message := candidate.App.RequireAdminMFA, "administrator MFA requires SECRET_ENCRYPTION_KEY"
			if name == "app.require-org-admin-mfa" {
				required, message = candidate.App.RequireOrgAdminMFA, "organization administrator MFA requires SECRET_ENCRYPTION_KEY"
			}
			if required && !utils.HasSecretEncryptionKey() {
				return fmt.Errorf("%w: %s", ErrProductSettingInvalid, message)
			}
		}
		action := "save"
		if reset {
			action = "reset"
			if err := tx.Where("name = ?", name).Delete(&model.ProductSetting{}).Error; err != nil {
				return err
			}
		} else if err := s.saveWithDB(tx, name, value); err != nil {
			var missingKey *utils.SecretEncryptionKeyError
			if errors.As(err, &missingKey) {
				return fmt.Errorf("%w: secret encryption key is not configured", ErrProductSettingInvalid)
			}
			return err
		}
		// Saved overrides are used at every API startup, not only after an
		// explicit apply. Never commit a configuration that cannot start.
		desired, sources, _, err := s.resolveWithDB(tx)
		if err != nil {
			return err
		}
		if err := validateProductConnection(desired, sources); err != nil {
			return fmt.Errorf("%w: %v", ErrProductSettingInvalid, err)
		}
		return recordProductAudit(tx, account, ip, action, name)
	})
}

func (s *ProductSettings) authorizeChange(tx *gorm.DB, userID uint, token string) (*model.User, error) {
	if userID == 0 || token == "" {
		return nil, ErrRecentLogin
	}
	var account model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrProductSettingDenied
		}
		return nil, err
	}
	if account.Status != model.COMMON_STATUS_ENABLE || !account.Role.IsAdmin() ||
		(s.active.App.RequireAdminMFA && account.MFASecret == "") {
		return nil, ErrProductSettingDenied
	}
	var session model.UserToken
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("user_id = ? AND token = ?", userID, token).First(&session).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrRecentLogin
		}
		return nil, err
	}
	if !isRecentSession(&session, time.Now().Unix()) {
		return nil, ErrRecentLogin
	}
	return &account, nil
}

func recordProductAudit(tx *gorm.DB, actor *model.User, ip, action, name string) error {
	// Record the identity and affected catalog key, never raw request bodies,
	// tokens, URLs containing credentials or values that might contain secrets.
	params, err := json.Marshal(map[string]string{"action": action, "name": name})
	if err != nil {
		return err
	}
	return tx.Create(&model.ServerCmdAudit{
		UserId: actor.Id, Username: actor.Username, Method: http.MethodPost,
		Path: "/api/admin/config/product_settings/" + action, Params: string(params),
		Ip: ip, Status: http.StatusOK,
	}).Error
}

package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// IdentityKeyPrefix is the current version prefix of canonical identity keys.
const IdentityKeyPrefix = "v1:"

// CanonicalIdentityKey returns the versioned canonical key for a username or
// email: IdentityKeyPrefix followed by the lower-case hex SHA-256 of the input
// after trimming surrounding whitespace, Unicode NFC normalization and Unicode
// case folding. An empty or whitespace-only input yields nil; the empty string
// is never hashed. The ASCII key is independent of database collation.
func CanonicalIdentityKey(value string) *string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	canonical := cases.Fold().String(norm.NFC.String(trimmed))
	sum := sha256.Sum256([]byte(canonical))
	key := IdentityKeyPrefix + hex.EncodeToString(sum[:])
	return &key
}

type identityKeyUser struct {
	Id                uint    `gorm:"column:id"`
	Username          string  `gorm:"column:username"`
	Email             string  `gorm:"column:email"`
	UsernameKey       *string `gorm:"column:username_key"`
	EmailKey          *string `gorm:"column:email_key"`
	EmailLinkEligible bool    `gorm:"column:email_link_eligible"`
}

type identityKeyUpdate struct {
	id  uint
	key string
}

func identityKeyMatches(stored, desired *string) bool {
	if desired == nil {
		return stored == nil
	}
	return stored != nil && *stored == *desired
}

// EnsureIdentityKeys recomputes users.username_key and users.email_key in one
// transaction on every startup, independent of the recorded schema version.
// Canonical username collisions leave every row of the colliding group with a
// NULL key so an upgrade never fails; email keys are computed only for
// eligible rows with a non-empty trimmed email and duplicate emails in one
// organization keep the same key. Phase one clears every stale or conflicting
// key and phase two writes the desired keys, so a swap cannot violate the
// unique username_key index. The operation is idempotent.
func EnsureIdentityKeys(db *gorm.DB) error {
	if db == nil {
		return errors.New("ensure identity keys: database is nil")
	}
	if !db.Migrator().HasTable(&model.User{}) ||
		!db.Migrator().HasColumn(&model.User{}, "username_key") ||
		!db.Migrator().HasColumn(&model.User{}, "email_key") ||
		!db.Migrator().HasColumn(&model.User{}, "email_link_eligible") {
		return nil
	}
	var users []identityKeyUser
	if err := db.Model(&model.User{}).
		Select("id", "username", "email", "username_key", "email_key", "email_link_eligible").
		Order("id asc").Find(&users).Error; err != nil {
		return fmt.Errorf("ensure identity keys: load users: %w", err)
	}
	if len(users) == 0 {
		return nil
	}

	desiredUsernames := make([]*string, len(users))
	usernameGroups := make(map[string][]int, len(users))
	for i := range users {
		key := CanonicalIdentityKey(users[i].Username)
		desiredUsernames[i] = key
		if key != nil {
			usernameGroups[*key] = append(usernameGroups[*key], i)
		}
	}
	for _, indexes := range usernameGroups {
		if len(indexes) < 2 {
			continue
		}
		for _, index := range indexes {
			desiredUsernames[index] = nil
		}
	}

	var nullUsernameIDs, nullEmailIDs []uint
	var usernameUpdates, emailUpdates []identityKeyUpdate
	for i := range users {
		user := &users[i]
		desiredUsername := desiredUsernames[i]
		if !identityKeyMatches(user.UsernameKey, desiredUsername) {
			if user.UsernameKey != nil {
				nullUsernameIDs = append(nullUsernameIDs, user.Id)
			}
			if desiredUsername != nil {
				usernameUpdates = append(usernameUpdates, identityKeyUpdate{id: user.Id, key: *desiredUsername})
			}
		}
		var desiredEmail *string
		if user.EmailLinkEligible {
			desiredEmail = CanonicalIdentityKey(user.Email)
		}
		if !identityKeyMatches(user.EmailKey, desiredEmail) {
			if user.EmailKey != nil {
				nullEmailIDs = append(nullEmailIDs, user.Id)
			}
			if desiredEmail != nil {
				emailUpdates = append(emailUpdates, identityKeyUpdate{id: user.Id, key: *desiredEmail})
			}
		}
	}
	if len(nullUsernameIDs) == 0 && len(nullEmailIDs) == 0 &&
		len(usernameUpdates) == 0 && len(emailUpdates) == 0 {
		return nil
	}

	const batchSize = 500
	return db.Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(nullUsernameIDs); start += batchSize {
			batch := nullUsernameIDs[start:min(start+batchSize, len(nullUsernameIDs))]
			if err := tx.Model(&model.User{}).Where("id IN ?", batch).
				UpdateColumn("username_key", nil).Error; err != nil {
				return fmt.Errorf("ensure identity keys: clear stale username keys: %w", err)
			}
		}
		for start := 0; start < len(nullEmailIDs); start += batchSize {
			batch := nullEmailIDs[start:min(start+batchSize, len(nullEmailIDs))]
			if err := tx.Model(&model.User{}).Where("id IN ?", batch).
				UpdateColumn("email_key", nil).Error; err != nil {
				return fmt.Errorf("ensure identity keys: clear stale email keys: %w", err)
			}
		}
		for _, update := range usernameUpdates {
			if err := tx.Model(&model.User{}).Where("id = ?", update.id).
				UpdateColumn("username_key", update.key).Error; err != nil {
				return fmt.Errorf("ensure identity keys: write username key for user %d: %w", update.id, err)
			}
		}
		for _, update := range emailUpdates {
			if err := tx.Model(&model.User{}).Where("id = ?", update.id).
				UpdateColumn("email_key", update.key).Error; err != nil {
				return fmt.Errorf("ensure identity keys: write email key for user %d: %w", update.id, err)
			}
		}
		return nil
	})
}

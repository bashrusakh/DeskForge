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

const (
	identityKeyPageSize   = 500
	identityKeyBatchSize  = 500
	identityKeyUserCols   = "id, username, email, username_key, email_key, email_link_eligible"
	identityKeyLookupCols = "id, username"
)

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

// EnsureIdentityKeys recomputes users.username_key and users.email_key on
// every startup, independent of the recorded schema version. It clears stale
// keys and repairs email keys in short per-page transactions, then claims
// missing canonical username keys and clears holders of colliding keys in one
// transaction over bounded keyset pages and batches. A swap or collision
// cannot violate the unique username_key index, no colliding holder is
// committed, and a rerun converges. Canonical username collisions leave every
// row of the colliding group with a NULL key; email keys apply only to
// eligible rows with a non-empty trimmed email and duplicate emails in one
// organization keep the same key. The operation is idempotent.
func EnsureIdentityKeys(db *gorm.DB) error {
	return ensureIdentityKeysWithPageSize(db, identityKeyPageSize)
}

// ensureIdentityKeysWithPageSize exposes the keyset page size so tests can
// exercise cross-page swaps, collisions and email repairs.
func ensureIdentityKeysWithPageSize(db *gorm.DB, pageSize int) error {
	if db == nil {
		return errors.New("ensure identity keys: database is nil")
	}
	if pageSize <= 0 {
		pageSize = identityKeyPageSize
	}
	if !db.Migrator().HasTable(&model.User{}) ||
		!db.Migrator().HasColumn(&model.User{}, "username_key") ||
		!db.Migrator().HasColumn(&model.User{}, "email_key") ||
		!db.Migrator().HasColumn(&model.User{}, "email_link_eligible") {
		return nil
	}
	// Phase 1 clears every stale username key and repairs email keys across all
	// pages before phase 2 writes any username_key, so a cross-page swap never
	// hits the unique username_key index.
	if err := forEachIdentityKeyPage(db, pageSize, identityKeyUserCols, "", func(page []identityKeyUser) error {
		return clearStaleIdentityKeysPage(db, page)
	}); err != nil {
		return fmt.Errorf("ensure identity keys: %w", err)
	}
	// Phases 2 and 3 share one transaction: phase 2 claims missing canonical
	// username keys (skipping keys duplicated within the page or already held),
	// then phase 3 sees those uncommitted claims and clears the holder of any
	// canonical key that still has a NULL duplicate. After phase 2 every
	// non-NULL key is its row's canonical key and at most one row holds a key,
	// so each collision group has a NULL duplicate (or no holder). No colliding
	// holder is committed, and a holder cleared here is never re-claimed in the
	// same run.
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := forEachIdentityKeyPage(tx, pageSize, identityKeyLookupCols, "username_key IS NULL", func(page []identityKeyUser) error {
			return claimUniqueUsernameKeysPage(tx, page)
		}); err != nil {
			return err
		}
		return forEachIdentityKeyPage(tx, pageSize, identityKeyLookupCols, "username_key IS NULL", func(page []identityKeyUser) error {
			return clearCollidingUsernameKeysPage(tx, page)
		})
	}); err != nil {
		return fmt.Errorf("ensure identity keys: %w", err)
	}
	return nil
}

// forEachIdentityKeyPage streams users ordered by id with keyset pagination.
// The callback must not change id; key writes only change key columns, so the
// cursor stays stable. A short page ends the stream without one extra read.
func forEachIdentityKeyPage(db *gorm.DB, pageSize int, columns, condition string, visit func([]identityKeyUser) error) error {
	var lastID uint
	for {
		var page []identityKeyUser
		query := db.Model(&model.User{}).Select(columns).Where("id > ?", lastID)
		if condition != "" {
			query = query.Where(condition)
		}
		if err := query.Order("id asc").Limit(pageSize).Find(&page).Error; err != nil {
			return fmt.Errorf("load user page: %w", err)
		}
		if len(page) == 0 {
			return nil
		}
		if err := visit(page); err != nil {
			return err
		}
		if len(page) < pageSize {
			return nil
		}
		lastID = page[len(page)-1].Id
	}
}

func clearStaleIdentityKeysPage(db *gorm.DB, page []identityKeyUser) error {
	var usernameClearIDs, emailClearIDs []uint
	var emailUpdates []identityKeyUpdate
	for i := range page {
		user := &page[i]
		desiredUsername := CanonicalIdentityKey(user.Username)
		if user.UsernameKey != nil && !identityKeyMatches(user.UsernameKey, desiredUsername) {
			usernameClearIDs = append(usernameClearIDs, user.Id)
		}
		var desiredEmail *string
		if user.EmailLinkEligible {
			desiredEmail = CanonicalIdentityKey(user.Email)
		}
		if identityKeyMatches(user.EmailKey, desiredEmail) {
			continue
		}
		if desiredEmail == nil {
			if user.EmailKey != nil {
				emailClearIDs = append(emailClearIDs, user.Id)
			}
			continue
		}
		emailUpdates = append(emailUpdates, identityKeyUpdate{id: user.Id, key: *desiredEmail})
	}
	if len(usernameClearIDs) == 0 && len(emailClearIDs) == 0 && len(emailUpdates) == 0 {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := clearIdentityKeyIDs(tx, "username_key", usernameClearIDs); err != nil {
			return fmt.Errorf("clear stale username keys: %w", err)
		}
		if err := clearIdentityKeyIDs(tx, "email_key", emailClearIDs); err != nil {
			return fmt.Errorf("clear stale email keys: %w", err)
		}
		if err := writeIdentityKeyUpdates(tx, "email_key", emailUpdates); err != nil {
			return fmt.Errorf("write email keys: %w", err)
		}
		return nil
	})
}

func claimUniqueUsernameKeysPage(tx *gorm.DB, page []identityKeyUser) error {
	keyCounts := make(map[string]int, len(page))
	desiredKeys := make([]*string, len(page))
	for i := range page {
		key := CanonicalIdentityKey(page[i].Username)
		desiredKeys[i] = key
		if key != nil {
			keyCounts[*key]++
		}
	}
	candidates := make([]identityKeyUpdate, 0, len(page))
	candidateKeys := make([]string, 0, len(page))
	for i := range page {
		key := desiredKeys[i]
		if key == nil || keyCounts[*key] != 1 {
			continue
		}
		candidates = append(candidates, identityKeyUpdate{id: page[i].Id, key: *key})
		candidateKeys = append(candidateKeys, *key)
	}
	if len(candidates) == 0 {
		return nil
	}
	holders, err := usernameKeyHolders(tx, candidateKeys)
	if err != nil {
		return fmt.Errorf("lookup existing username keys: %w", err)
	}
	updates := make([]identityKeyUpdate, 0, len(candidates))
	for _, candidate := range candidates {
		if _, held := holders[candidate.key]; held {
			continue
		}
		updates = append(updates, candidate)
	}
	if len(updates) == 0 {
		return nil
	}
	if err := writeIdentityKeyUpdates(tx, "username_key", updates); err != nil {
		return fmt.Errorf("write username keys: %w", err)
	}
	return nil
}

func clearCollidingUsernameKeysPage(tx *gorm.DB, page []identityKeyUser) error {
	keys := make([]string, 0, len(page))
	seen := make(map[string]struct{}, len(page))
	for i := range page {
		key := CanonicalIdentityKey(page[i].Username)
		if key == nil {
			continue
		}
		if _, ok := seen[*key]; ok {
			continue
		}
		seen[*key] = struct{}{}
		keys = append(keys, *key)
	}
	if len(keys) == 0 {
		return nil
	}
	holders, err := usernameKeyHolders(tx, keys)
	if err != nil {
		return fmt.Errorf("lookup colliding username key holders: %w", err)
	}
	if len(holders) == 0 {
		return nil
	}
	holderIDs := make([]uint, 0, len(holders))
	for _, id := range holders {
		holderIDs = append(holderIDs, id)
	}
	if err := clearIdentityKeyIDs(tx, "username_key", holderIDs); err != nil {
		return fmt.Errorf("clear colliding username keys: %w", err)
	}
	return nil
}

func usernameKeyHolders(tx *gorm.DB, keys []string) (map[string]uint, error) {
	holders := make(map[string]uint, len(keys))
	for start := 0; start < len(keys); start += identityKeyBatchSize {
		end := min(start+identityKeyBatchSize, len(keys))
		var rows []identityKeyUser
		if err := tx.Model(&model.User{}).
			Select("id", "username_key").
			Where("username_key IN ?", keys[start:end]).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.UsernameKey != nil {
				holders[*row.UsernameKey] = row.Id
			}
		}
	}
	return holders, nil
}

func clearIdentityKeyIDs(tx *gorm.DB, column string, ids []uint) error {
	for start := 0; start < len(ids); start += identityKeyBatchSize {
		end := min(start+identityKeyBatchSize, len(ids))
		if err := tx.Model(&model.User{}).
			Where("id IN ?", ids[start:end]).
			UpdateColumn(column, nil).Error; err != nil {
			return err
		}
	}
	return nil
}

func writeIdentityKeyUpdates(tx *gorm.DB, column string, updates []identityKeyUpdate) error {
	for start := 0; start < len(updates); start += identityKeyBatchSize {
		end := min(start+identityKeyBatchSize, len(updates))
		if err := writeIdentityKeyChunk(tx, column, updates[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// writeIdentityKeyChunk writes one chunk as a single portable UPDATE over id
// (SQLite, MySQL, PostgreSQL). ELSE repeats the column so PostgreSQL has a
// typed CASE branch; only the listed ids are touched.
func writeIdentityKeyChunk(tx *gorm.DB, column string, updates []identityKeyUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	ids := make([]uint, len(updates))
	var keyCase strings.Builder
	keyCase.WriteString("CASE id")
	args := make([]any, 0, len(updates)*2)
	for i, update := range updates {
		ids[i] = update.id
		keyCase.WriteString(" WHEN ? THEN ?")
		args = append(args, update.id, update.key)
	}
	keyCase.WriteString(" ELSE " + column + " END")
	return tx.Model(&model.User{}).
		Where("id IN ?", ids).
		UpdateColumns(map[string]any{column: gorm.Expr(keyCase.String(), args...)}).Error
}

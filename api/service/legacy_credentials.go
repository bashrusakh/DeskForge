package service

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

const legacyCredentialMigrationName = "legacy-credentials-v1"

// MigrateLegacyCredentials runs only before the API starts serving. Stop old
// writers before upgrading. Completion is recorded in the same transaction as
// the converted data, so later starts skip credential scanning and decryption.
// No model hooks or SQL logging are used: stored representations, rather than
// decrypted models, are the migration inputs.
func MigrateLegacyCredentials(db *gorm.DB) error {
	return runCredentialMigration(db, legacyCredentialMigrationName, convertLegacyCredentialColumns)
}

func runCredentialMigration(db *gorm.DB, name string, convert func(*gorm.DB) error) error {
	session := db.Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)})
	completed, err := credentialMigrationCompleted(session, name)
	if err != nil {
		return fmt.Errorf("credential migration: read completion marker failed: %w", err)
	}
	if completed {
		return nil
	}
	return session.Transaction(func(tx *gorm.DB) error {
		// Re-check before scanning in case completion committed before the
		// transaction snapshot began.
		completed, err := credentialMigrationCompleted(tx, name)
		if err != nil {
			return fmt.Errorf("credential migration: read completion marker failed: %w", err)
		}
		if completed {
			return nil
		}
		if err := convert(tx); err != nil {
			return err
		}
		if err := tx.Create(&model.DataMigration{Name: name}).Error; err != nil {
			return fmt.Errorf("credential migration: record completion failed: %w", err)
		}
		return nil
	})
}

func credentialMigrationCompleted(db *gorm.DB, name string) (bool, error) {
	var count int64
	if err := db.Model(&model.DataMigration{}).
		Where("name = ?", name).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func convertLegacyCredentialColumns(tx *gorm.DB) error {
	for _, field := range []struct {
		table, column string
		convert       func(string) (string, error)
	}{
		{"github_build_configs", "token", migratePlainSecret},
		{"github_build_configs", "payload_key", migratePlainSecret},
		{"oauths", "client_secret", migratePlainSecret},
		{"custom_builds", "custom_json", migrateCustomJSON},
		{"custom_presets", "custom_json", migrateCustomJSON},
		{"users", "mfa_secret", validateStoredSecret},
	} {
		if err := migrateCredentialColumn(tx, field.table, "id", field.column, field.convert); err != nil {
			return err
		}
	}
	// The catalog is authoritative for persisted product-setting secrets.
	// LDAP never supported plaintext storage; do not silently bless it.
	for _, field := range productCatalog {
		if !field.secret {
			continue
		}
		var row struct{ Value string }
		err := tx.Table("product_settings").Select("value").Where("name = ?", field.name).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("credential migration: read product setting %s failed", field.name)
		}
		if !utils.IsEncryptedSecret(row.Value) {
			return fmt.Errorf("credential migration: product setting %s is not encrypted", field.name)
		}
		if _, err := utils.DecryptSecret(row.Value); err != nil {
			return fmt.Errorf("credential migration: product setting %s: %w", field.name, err)
		}
	}
	return nil
}

// Keyset batches are bounded and release result rows before updating. The
// fixed column/table names come from the closed list above, not user input.
func migrateCredentialColumn(tx *gorm.DB, table, primaryKey, column string, convert func(string) (string, error)) error {
	const batchSize = 128
	type storedRow struct {
		Id          uint
		StoredValue sql.NullString
	}
	var after uint
	first := true
	for {
		var rows []storedRow
		query := tx.Table(table).Select(primaryKey + " AS id, " + column + " AS stored_value").
			Order(primaryKey + " ASC").Limit(batchSize).Clauses(clause.Locking{Strength: "UPDATE"})
		if !first {
			query = query.Where(primaryKey+" > ?", after)
		}
		if err := query.Find(&rows).Error; err != nil {
			return fmt.Errorf("credential migration: read %s.%s failed", table, column)
		}
		for _, row := range rows {
			next, err := convert(row.StoredValue.String)
			if err != nil {
				return fmt.Errorf("credential migration: %s.%s row %d: %w", table, column, row.Id, err)
			}
			if next != row.StoredValue.String {
				result := tx.Table(table).Where(primaryKey+" = ?", row.Id).UpdateColumn(column, next)
				if result.Error != nil || result.RowsAffected != 1 {
					return fmt.Errorf("credential migration: update %s.%s row %d failed", table, column, row.Id)
				}
			}
			after = row.Id
		}
		if len(rows) < batchSize {
			return nil
		}
		first = false
	}
}

func migratePlainSecret(stored string) (string, error) {
	if strings.HasPrefix(stored, "enc:") && !utils.IsEncryptedSecret(stored) {
		return "", errors.New("unsupported secret encoding")
	}
	return utils.EncryptSecret(stored)
}

func validateStoredSecret(stored string) (string, error) {
	if _, err := utils.DecryptSecret(stored); err != nil {
		return "", err
	}
	return stored, nil
}

func migrateCustomJSON(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	plain := stored
	if utils.IsEncryptedSecret(stored) {
		var err error
		plain, err = utils.DecryptSecret(stored)
		if err != nil {
			return "", err
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(plain), &fields) != nil || fields == nil {
		return "", errors.New("invalid or unsupported stored custom JSON")
	}
	if utils.IsEncryptedSecret(stored) {
		return stored, nil
	}
	if utils.ValidateCustomBuilderJSONFields(plain) == nil && !utils.CustomBuilderJSONContainsSecret(plain) {
		return stored, nil
	}
	// Preserve exact historical bytes, including unknown fields and legacy
	// aliases; encrypt the whole object rather than normalizing or losing data.
	return utils.EncryptSecret(stored)
}

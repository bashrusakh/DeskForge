package service

import (
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/utils"
)

const protocolCredentialMigrationName = "protocol-credentials-v1"

type protocolCredentialColumn struct {
	table, primaryKey, column string
}

var protocolCredentialColumns = [...]protocolCredentialColumn{
	{"address_books", "row_id", "password"},
	{"address_books", "row_id", "hash"},
	{"share_records", "id", "password"},
}

// MigrateProtocolCredentials converts the three previously unencrypted,
// opaque protocol values. The completion marker and data commit together:
// no prefix heuristic or runtime plaintext fallback is needed. Old API
// writers must be stopped before this migration.
func MigrateProtocolCredentials(db *gorm.DB) error {
	if err := runCredentialMigration(db, protocolCredentialMigrationName, func(tx *gorm.DB) error {
		// Authenticate the existing installation key before introducing new
		// ciphertext. With no existing ciphertext a wrong key is not
		// distinguishable from the original key.
		for _, field := range protocolCredentialColumns {
			var values []string
			if err := tx.Table(field.table).Where(field.column+" <> ?", "").
				Limit(1).Pluck(field.column, &values).Error; err != nil {
				return fmt.Errorf("protocol credential migration: read %s.%s failed", field.table, field.column)
			}
			if len(values) != 0 {
				if err := validateProtocolMigrationKey(tx); err != nil {
					return err
				}
				break
			}
		}
		for _, field := range protocolCredentialColumns {
			if err := migrateCredentialColumn(tx, field.table, field.primaryKey, field.column, utils.EncryptSecretValue); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	// A completed migration is not repeated. Authenticate a stored value
	// from each populated credential column before accepting new writes.
	session := db.Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)})
	for _, field := range protocolCredentialColumns {
		if err := validateCredentialSample(session.Table(field.table), field.table, field.column, false); err != nil {
			return err
		}
	}
	return nil
}

func validateProtocolMigrationKey(tx *gorm.DB) error {
	for _, field := range []struct {
		table, column string
	}{
		{"github_build_configs", "token"},
		{"github_build_configs", "payload_key"},
		{"oauths", "client_secret"},
		{"custom_builds", "custom_json"},
		{"custom_presets", "custom_json"},
		{"users", "mfa_secret"},
	} {
		if err := validateCredentialSample(tx.Table(field.table), field.table, field.column, true); err != nil {
			return err
		}
	}
	for _, field := range productCatalog {
		if field.secret {
			if err := validateCredentialSample(tx.Table("product_settings").Where("name = ?", field.name), "product_settings", "value", true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Check one existing value per populated column. The installation has a
// single encryption key; individual reads still authenticate every value.
func validateCredentialSample(tx *gorm.DB, table, column string, encryptedOnly bool) error {
	if encryptedOnly {
		tx = tx.Where(column+" LIKE ?", "enc:v1:%")
	} else {
		tx = tx.Where(column+" <> ?", "")
	}
	var values []string
	if err := tx.Limit(1).Pluck(column, &values).Error; err != nil {
		return fmt.Errorf("protocol credential migration: read %s.%s failed", table, column)
	}
	if len(values) == 0 {
		return nil
	}
	if _, err := utils.DecryptSecret(values[0]); err != nil {
		return fmt.Errorf("protocol credential migration: authenticate %s.%s: %w", table, column, err)
	}
	return nil
}

package service

import (
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

// DefaultOrganizationName is the name of the initial organization created on
// fresh installs and on upgrade from pre-313 schemas.
const DefaultOrganizationName = "Default Organization"

// EnsureDefaultOrganization returns the lowest-id organization, inserting the
// default organization without an explicit id when none exists. It works inside
// or outside a transaction and never reuses an explicit org id.
func EnsureDefaultOrganization(db *gorm.DB) (uint, error) {
	if db == nil {
		return 0, errors.New("ensure default organization: database is nil")
	}
	var existing model.Organization
	err := db.Order("id asc").First(&existing).Error
	if err == nil && existing.Id > 0 {
		return existing.Id, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, fmt.Errorf("query organizations: %w", err)
	}
	created := &model.Organization{
		Name:   DefaultOrganizationName,
		Status: model.OrganizationStatusEnabled,
	}
	if err := db.Create(created).Error; err != nil {
		return 0, fmt.Errorf("create default organization: %w", err)
	}
	if created.Id == 0 {
		return 0, errors.New("create default organization: missing generated id")
	}
	return created.Id, nil
}

// EnsureOrganizationGroups creates the default and share groups owned by orgID
// if they are absent. It is idempotent and never falls back to organization 1.
func EnsureOrganizationGroups(db *gorm.DB, orgID uint) error {
	if db == nil {
		return errors.New("ensure organization groups: database is nil")
	}
	if orgID == 0 {
		return errors.New("ensure organization groups: organization id is required")
	}
	var org model.Organization
	if err := db.First(&org, orgID).Error; err != nil {
		return fmt.Errorf("ensure organization groups: load organization %d: %w", orgID, err)
	}
	for _, spec := range []struct {
		name string
		typ  int
	}{
		{name: "Default Group", typ: model.GroupTypeDefault},
		{name: "Share Group", typ: model.GroupTypeShare},
	} {
		var existing model.Group
		err := db.Where("organization_id = ? AND type = ?", orgID, spec.typ).
			Order("id asc").First(&existing).Error
		if err == nil && existing.Id > 0 {
			continue
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("query %s group for organization %d: %w", spec.name, orgID, err)
		}
		if err := db.Create(&model.Group{
			Name:           spec.name,
			Type:           spec.typ,
			OrganizationId: orgID,
		}).Error; err != nil {
			return fmt.Errorf("create %s group for organization %d: %w", spec.name, orgID, err)
		}
	}
	return nil
}

// CreateOrganization provisions one organization and its default/share groups
// in a single transaction. The organization id comes from the database, and no
// group is ever borrowed from organization 1 or any other organization.
func CreateOrganization(db *gorm.DB, org *model.Organization) (*model.Organization, error) {
	if db == nil || org == nil {
		return nil, errors.New("create organization: database and organization are required")
	}
	if strings.TrimSpace(org.Name) == "" {
		return nil, errors.New("create organization: name is required")
	}
	if org.Id != 0 {
		return nil, errors.New("create organization: new organization must not carry an explicit id")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(org).Error; err != nil {
			return fmt.Errorf("insert organization: %w", err)
		}
		if org.Id == 0 {
			return errors.New("insert organization: missing generated id")
		}
		return EnsureOrganizationGroups(tx, org.Id)
	}); err != nil {
		return nil, err
	}
	return org, nil
}

// DefaultGroupIdFor resolves the default user group of orgID. An unset orgID or
// a missing group is an error: there is no fallback to organization 1.
func DefaultGroupIdFor(db *gorm.DB, orgID uint) (uint, error) {
	if db == nil {
		return 0, errors.New("default group lookup: database is nil")
	}
	if orgID == 0 {
		return 0, errors.New("default group lookup: organization id is required")
	}
	var group model.Group
	err := db.Where("organization_id = ? AND type = ?", orgID, model.GroupTypeDefault).
		Order("id asc").First(&group).Error
	if err != nil {
		return 0, fmt.Errorf("default group for organization %d: %w", orgID, err)
	}
	if group.Id == 0 {
		return 0, fmt.Errorf("default group for organization %d: missing group id", orgID)
	}
	return group.Id, nil
}

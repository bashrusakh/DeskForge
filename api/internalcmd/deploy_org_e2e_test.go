package internalcmd_test

import (
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestDeployPolicyOrganizationEndToEnd(t *testing.T) {
	db := newDeployPolicyDB(t)
	if err := db.AutoMigrate(&model.Organization{}, &model.DeviceApiToken{}); err != nil {
		t.Fatalf("migrate organization tables: %v", err)
	}
	previousConfig := service.Config
	t.Cleanup(func() { service.Config = previousConfig })
	service.Config = &config.Config{App: config.App{OrganizationsEnabled: true}}
	usePolicyDB(t, db)

	org := &model.Organization{Name: "Policy E2E Org", Status: model.OrganizationStatusEnabled}
	disabled := &model.Organization{Name: "Policy E2E Disabled", Status: model.OrganizationStatusEnabled}
	for _, row := range []*model.Organization{org, disabled} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.Organization{}).Where("id = ?", disabled.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	token := &model.DeviceApiToken{
		OrganizationId: org.Id, Name: "e2e", TokenHash: strings.Repeat("a", 64),
		Scopes: model.DeviceTokenScopeDevicesWrite, ExpiresAt: 4102444800,
	}
	disabledToken := &model.DeviceApiToken{
		OrganizationId: disabled.Id, Name: "e2e-disabled", TokenHash: strings.Repeat("b", 64),
		Scopes: model.DeviceTokenScopeDevicesWrite, ExpiresAt: 4102444800,
	}
	for _, row := range []*model.DeviceApiToken{token, disabledToken} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, RequireDeployment: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	id, uuid, pk := "policy-org-peer", strings.Repeat("ab", 16), strings.Repeat("cd", 32)
	if err := db.Create(&model.DeviceDeployment{
		Id: id, OrganizationId: org.Id, UuidHex: uuid, PkHex: pk,
		TokenId: token.Id, ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	addr := startPolicyServer(t)
	request := "deploy-policy " + id + " " + uuid + " " + pk
	if got := policyExchange(t, addr, request); got != `{"allow":true}` {
		t.Fatalf("org allow response = %q", got)
	}
	if got := policyExchange(t, addr, request); got != `{"allow":false}` {
		t.Fatalf("consumed response = %q", got)
	}
	if err := db.Create(&model.DeviceDeployment{
		Id: "policy-disabled-peer", OrganizationId: disabled.Id, UuidHex: uuid, PkHex: pk,
		TokenId: disabledToken.Id, ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if got := policyExchange(t, addr, "deploy-policy policy-disabled-peer "+uuid+" "+pk); got != `{"allow":false}` {
		t.Fatalf("disabled org response = %q", got)
	}
	var audits []model.ServerAudit
	if err := db.Where("action = ?", model.ServerAuditActionDeviceDeployConsume).Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if len(audits) != 1 || audits[0].OrganizationId != org.Id ||
		!strings.Contains(audits[0].Context, "token_id=") {
		t.Fatalf("consume audits = %+v", audits)
	}
}

package service

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

// An unknown persisted activation profile fails closed for quotas too: the
// Free-tier limits apply instead of "no limit".
func TestUnknownProfileAppliesFreeQuotas(t *testing.T) {
	env := newQuotaTestEnv(t)
	Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: 1}
	if err := env.db.Create(&model.LicenseActivation{Profile: "corrupted"}).Error; err != nil {
		t.Fatal(err)
	}
	env.svc.invalidate()

	ent := env.svc.Entitlements()
	if !ent.Enforced || ent.State != model.LicenseStateInvalid || ent.Pro {
		t.Fatalf("unknown profile entitlements = %+v", ent)
	}
	if limit, ok := ent.Quota(model.LicenseQuotaUsers); !ok || limit != 1 {
		t.Fatalf("unknown profile users quota = %d/%v, want the free 1", limit, ok)
	}
	if err := AllService.UserService.Create(&model.User{Username: "first"}); err != nil {
		t.Fatalf("first user under the free quota: %v", err)
	}
	if err := AllService.UserService.Create(&model.User{Username: "second"}); !IsEntitlementError(err) {
		t.Fatalf("N+1 user under an unknown profile error = %v, want a quota rejection", err)
	}
}

// quotaAssignmentEnv prepares a quota test database with the tables the
// audited assignment path writes: device groups and server audit rows.
func quotaAssignmentEnv(t *testing.T) *quotaTestEnv {
	t.Helper()
	env := newQuotaTestEnv(t)
	if err := env.db.AutoMigrate(&model.DeviceGroup{}, &model.ServerAudit{}); err != nil {
		t.Fatalf("migrate assignment tables: %v", err)
	}
	return env
}

// A device already managed through its device group consumes no second
// managed-devices slot when it is assigned to its account, while a genuinely
// new managed device is still rejected once the slot is taken.
func TestPeerAssignmentChargesOnlyNewSlots(t *testing.T) {
	env := quotaAssignmentEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 1,
		model.LicenseQuotaAssignments:    5,
	})
	owner := &model.User{Username: "owner"}
	if err := env.db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	group := &model.DeviceGroup{Name: "group"}
	if err := env.db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	operator := &model.User{Username: "admin"}

	guid := "guid-grouped"
	grouped := &model.Peer{Id: "grouped", Uuid: "uuid-grouped", GroupId: group.Id, Guid: &guid, MatchState: model.PeerMatchStateMatched}
	if err := env.db.Create(grouped).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := AllService.PeerService.AssignDevice(grouped.RowId, assignUint(owner.Id), nil, operator); err != nil {
		t.Fatalf("group-managed peer assignment was rejected: %v", err)
	}
	var bound model.Peer
	if err := env.db.Where("row_id = ?", grouped.RowId).First(&bound).Error; err != nil {
		t.Fatal(err)
	}
	if bound.UserId != owner.Id {
		t.Fatalf("group-managed peer assignment was not stored: %+v", bound)
	}

	// A genuinely new managed device is still rejected once the one slot is
	// taken; the delta rule never weakens the quota.
	guid = "guid-fresh"
	fresh := &model.Peer{Id: "fresh", Uuid: "uuid-fresh", Guid: &guid, MatchState: model.PeerMatchStateMatched}
	if err := env.db.Create(fresh).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := AllService.PeerService.AssignDevice(fresh.RowId, assignUint(owner.Id), nil, operator); !IsEntitlementError(err) {
		t.Fatalf("over-quota assignment error = %v, want a quota rejection", err)
	}
	var rejected model.Peer
	if err := env.db.Where("row_id = ?", fresh.RowId).First(&rejected).Error; err != nil {
		t.Fatal(err)
	}
	if rejected.UserId != 0 {
		t.Fatalf("over-quota peer was assigned: %+v", rejected)
	}
}

// Concurrent first assignments cannot both pass the managed-devices check.
func TestPeerAssignmentQuotaSerialized(t *testing.T) {
	env := quotaAssignmentEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 2,
		model.LicenseQuotaAssignments:    10,
	})
	owner := &model.User{Username: "owner"}
	if err := env.db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	group := &model.DeviceGroup{Name: "group"}
	if err := env.db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	operator := &model.User{Username: "admin"}
	// One slot is already taken by a group-managed device.
	guid := "guid-already"
	if err := env.db.Create(&model.Peer{Id: "already", Uuid: "uuid-already", GroupId: group.Id, Guid: &guid, MatchState: model.PeerMatchStateMatched}).Error; err != nil {
		t.Fatal(err)
	}
	peers := make([]*model.Peer, 0, 2)
	for i := 0; i < 2; i++ {
		g := fmt.Sprintf("guid-%d", i)
		peer := &model.Peer{Id: fmt.Sprintf("free-%d", i), Uuid: fmt.Sprintf("uuid-%d", i), Guid: &g, MatchState: model.PeerMatchStateMatched}
		if err := env.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
		peers = append(peers, peer)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	assigned := 0
	for _, peer := range peers {
		wg.Add(1)
		go func(rowId uint) {
			defer wg.Done()
			if _, err := AllService.PeerService.AssignDevice(rowId, assignUint(owner.Id), nil, operator); err == nil {
				mu.Lock()
				assigned++
				mu.Unlock()
			} else if !IsEntitlementError(err) {
				t.Errorf("assign peer: %v", err)
			}
		}(peer.RowId)
	}
	wg.Wait()
	if assigned != 1 {
		t.Fatalf("assigned = %d, want exactly 1", assigned)
	}
	used, err := env.svc.QuotaUsage(model.LicenseQuotaManagedDevices)
	if err != nil || used != 2 {
		t.Fatalf("managed devices = %d (err %v), want the 2-device limit", used, err)
	}
}

// The address-book sync counts the quota before opening its write transaction:
// with a one-connection pool, counting through the global pool inside the
// transaction deadlocks.
func TestAddressBookSyncDoesNotDeadlockOnSingleConnection(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaAddressBookEntries: 5})
	if err := env.db.Create(&model.Peer{Id: "peer-1", Os: "Linux", Username: "u", Hostname: "h"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.AddressBook{Id: "existing", UserId: 1}).Error; err != nil {
		t.Fatal(err)
	}
	entries := []*model.AddressBook{
		{Id: "existing", Alias: "renamed"},
		{Id: "peer-1"}, // new entry: the peer lookup also runs inside the transaction
		{Id: "peer-new", Platform: "Linux", Username: "u", Hostname: "h"},
	}

	done := make(chan error, 1)
	go func() { done <- AllService.AddressBookService.UpdateAddressBook(entries, 1) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("UpdateAddressBook deadlocked with a single database connection")
	}

	var count int64
	if err := env.db.Model(&model.AddressBook{}).Where("user_id = ?", 1).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("synced entries = %d, want 3", count)
	}
}

// A batch sync over the quota is rejected as a whole, never truncated.
func TestAddressBookSyncRejectsWholeBatchOverQuota(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaAddressBookEntries: 2})

	entries := []*model.AddressBook{
		{Id: "a", Platform: "Linux", Username: "u", Hostname: "h"},
		{Id: "b", Platform: "Linux", Username: "u", Hostname: "h"},
		{Id: "c", Platform: "Linux", Username: "u", Hostname: "h"},
	}
	if err := AllService.AddressBookService.UpdateAddressBook(entries, 1); !IsEntitlementError(err) {
		t.Fatalf("over-quota batch sync error = %v, want a quota rejection", err)
	}
	var count int64
	if err := env.db.Model(&model.AddressBook{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rejected batch wrote %d rows", count)
	}
}

// Concurrent first LDAP logins cannot both pass the users quota check.
func TestLdapFirstLoginQuotaSerialized(t *testing.T) {
	env := newQuotaTestEnv(t)
	AllService.UserService = &UserService{}
	AllService.LdapService = &LdapService{}
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaUsers: 1})

	const attempts = 4
	results := make(chan error, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := AllService.LdapService.mapToLocalUser(&config.Ldap{}, &LdapUser{
				Username: fmt.Sprintf("ldap-%d", i), Enabled: true,
			})
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)

	created := 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case !IsEntitlementError(err):
			t.Fatalf("unexpected LDAP provisioning error: %v", err)
		}
	}
	if created != 1 {
		t.Fatalf("provisioned = %d, want exactly 1", created)
	}
	var count int64
	if err := env.db.Model(&model.User{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("users = %d, want 1", count)
	}
}

// Disabling password login without the sso feature must warn that SSO remains
// the login entry; a license that includes sso needs no warning.
func TestStatusWarnsWhenPasswordLoginDisabledWithoutSSO(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.freeTier(t, nil)
	Config.App.DisablePwdLogin = true

	warned := func(status LicenseStatus) bool {
		for _, warning := range status.Warnings {
			if warning.Code == "sso_login_entry" {
				return true
			}
		}
		return false
	}
	if !warned(env.svc.Status()) {
		t.Fatal("missing sso_login_entry warning on the Free tier with password login disabled")
	}

	env.proLicense(t, []string{model.LicenseFeatureSSO}, nil)
	if warned(env.svc.Status()) {
		t.Fatal("sso_login_entry warning shown although the license includes sso")
	}
}

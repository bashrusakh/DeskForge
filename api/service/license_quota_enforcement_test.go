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

// A peer already managed through its device group consumes no second
// managed-devices slot when it is bound to its account.
func TestPeerAssignmentChargesOnlyNewSlots(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 1,
		model.LicenseQuotaAssignments:    5,
	})
	if err := env.db.Create(&model.Peer{Id: "grouped", Uuid: "uuid-grouped", GroupId: 3}).Error; err != nil {
		t.Fatal(err)
	}

	AllService.PeerService.UuidBindUserId("device", "uuid-grouped", 1)
	var bound model.Peer
	if err := env.db.Where("uuid = ?", "uuid-grouped").First(&bound).Error; err != nil {
		t.Fatal(err)
	}
	if bound.UserId != 1 {
		t.Fatalf("group-managed peer binding was rejected: %+v", bound)
	}

	// A genuinely new managed device is still rejected once the one slot is
	// taken; the delta rule never weakens the quota.
	if err := env.db.Create(&model.Peer{Id: "fresh", Uuid: "uuid-fresh"}).Error; err != nil {
		t.Fatal(err)
	}
	AllService.PeerService.UuidBindUserId("device", "uuid-fresh", 1)
	var fresh model.Peer
	if err := env.db.Where("uuid = ?", "uuid-fresh").First(&fresh).Error; err != nil {
		t.Fatal(err)
	}
	if fresh.UserId != 0 {
		t.Fatalf("over-quota peer was bound: %+v", fresh)
	}
}

// Concurrent first assignments cannot both pass the managed-devices check.
func TestPeerAssignmentQuotaSerialized(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 2,
		model.LicenseQuotaAssignments:    10,
	})
	if err := env.db.Create(&model.Peer{Id: "already", GroupId: 1}).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := env.db.Create(&model.Peer{Id: fmt.Sprintf("free-%d", i), Uuid: fmt.Sprintf("uuid-%d", i)}).Error; err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	assigned := 0
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			peer := &model.Peer{}
			if err := DB.Where("uuid = ?", fmt.Sprintf("uuid-%d", i)).First(peer).Error; err != nil {
				t.Errorf("load peer: %v", err)
				return
			}
			if err := AllService.PeerService.AssignUser(peer, 1); err == nil {
				mu.Lock()
				assigned++
				mu.Unlock()
			} else if !IsEntitlementError(err) {
				t.Errorf("assign peer: %v", err)
			}
		}(i)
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

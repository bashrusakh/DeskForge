package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// quotaTestEnv is a license environment with the resource tables the quotas
// count and a peer service, so the real service methods can be exercised.
type quotaTestEnv struct {
	*licenseTestEnv
}

func newQuotaTestEnv(t *testing.T) *quotaTestEnv {
	t.Helper()
	env := newLicenseTestEnv(t)
	if err := env.db.AutoMigrate(&model.User{}, &model.Peer{}, &model.AddressBook{}); err != nil {
		t.Fatalf("migrate quota models: %v", err)
	}
	previousServices := AllService
	t.Cleanup(func() { AllService = previousServices })
	AllService = &Service{LicenseService: env.svc, PeerService: &PeerService{}}
	return &quotaTestEnv{licenseTestEnv: env}
}

// proLicense imports a license valid now with the given features and quotas.
func (e *quotaTestEnv) proLicense(t *testing.T, features []string, quotas map[string]uint64) model.License {
	t.Helper()
	payload := e.validPayload()
	payload.Features = features
	payload.Quotas = quotas
	row := e.importValid(t, payload)
	e.enableProfile(t, model.LicenseProfileSelfHosted)
	e.svc.invalidate()
	return row
}

func (e *quotaTestEnv) freeTier(t *testing.T, quotas map[string]uint64) {
	t.Helper()
	Config.License.FreeQuotas = quotas
	e.enableProfile(t, model.LicenseProfileSelfHosted)
	e.svc.invalidate()
}

func TestEntitlementsProfileOffIsUnrestricted(t *testing.T) {
	env := newQuotaTestEnv(t)
	if err := env.db.Create(&model.User{Username: "existing"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, feature := range model.LicenseFeatureIDs() {
		if err := env.svc.CheckFeature(feature); err != nil {
			t.Fatalf("profile off denied feature %q: %v", feature, err)
		}
	}
	for _, quota := range model.LicenseQuotaNames() {
		if err := env.svc.CheckQuota(quota); err != nil {
			t.Fatalf("profile off enforced quota %q: %v", quota, err)
		}
	}
	if ent := env.svc.Entitlements(); ent.Enforced || len(ent.Quotas) != 0 {
		t.Fatalf("profile off entitlements = %+v, want unrestricted", ent)
	}
}

// Every feature in the policy vocabulary is denied without a license and
// granted individually by a Pro license.
func TestFeatureGatePerFeature(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.freeTier(t, nil)

	for _, feature := range model.LicenseFeatureIDs() {
		err := env.svc.CheckFeature(feature)
		var rejection *EntitlementError
		if !errors.As(err, &rejection) || rejection.Code != EntitlementCodeFeature {
			t.Fatalf("free tier feature %q error = %v, want feature rejection", feature, err)
		}
		if rejection.Error() != "feature not included in the current license" {
			t.Fatalf("feature message = %q", rejection.Error())
		}
	}

	// One Pro license grants exactly the features it names.
	granted := model.LicenseFeatureSSO
	env.proLicense(t, []string{granted}, nil)
	for _, feature := range model.LicenseFeatureIDs() {
		err := env.svc.CheckFeature(feature)
		if feature == granted && err != nil {
			t.Fatalf("licensed feature %q denied: %v", feature, err)
		}
		if feature != granted && err == nil {
			t.Fatalf("unlicensed feature %q allowed", feature)
		}
	}
}

func TestFreeTierQuotasFromConfig(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.freeTier(t, map[string]uint64{
		model.LicenseQuotaUsers:              2,
		model.LicenseQuotaAddressBookEntries: 0, // unset: no limit
		"not_a_quota":                        7,
	})

	ent := env.svc.Entitlements()
	if !ent.Enforced || ent.Pro {
		t.Fatalf("free tier entitlements = %+v", ent)
	}
	if quota, ok := ent.Quota(model.LicenseQuotaUsers); !ok || quota != 2 {
		t.Fatalf("free users quota = %d/%v", quota, ok)
	}
	if _, ok := ent.Quota(model.LicenseQuotaAddressBookEntries); ok {
		t.Fatalf("zero free quota was treated as a limit: %+v", ent.Quotas)
	}
	if _, ok := ent.Quota("not_a_quota"); ok {
		t.Fatalf("unknown free quota applied: %+v", ent.Quotas)
	}

	// A valid license replaces the free quotas; it is never merged with them.
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaManagedDevices: 4})
	ent = env.svc.Entitlements()
	if _, ok := ent.Quota(model.LicenseQuotaUsers); ok {
		t.Fatalf("licensed entitlements kept a free quota: %+v", ent.Quotas)
	}
	if quota, ok := ent.Quota(model.LicenseQuotaManagedDevices); !ok || quota != 4 {
		t.Fatalf("licensed managed_devices quota = %d/%v", quota, ok)
	}
}

func TestQuotaBoundaryUsers(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaUsers: 2})

	for i := 0; i < 2; i++ {
		if err := AllService.UserService.Create(&model.User{Username: "user-" + string(rune('a'+i))}); err != nil {
			t.Fatalf("create user %d under limit: %v", i, err)
		}
	}
	err := AllService.UserService.Create(&model.User{Username: "user-over"})
	var rejection *EntitlementError
	if !errors.As(err, &rejection) || rejection.Code != EntitlementCodeQuota ||
		rejection.Quota != model.LicenseQuotaUsers || rejection.Used != 2 || rejection.Limit != 2 {
		t.Fatalf("N+1 user error = %v", err)
	}
	var count int64
	env.db.Model(&model.User{}).Count(&count)
	if count != 2 {
		t.Fatalf("users after rejected create = %d, want 2", count)
	}

	// Deleting one row frees one slot: existing rows are never blocked.
	var first model.User
	if err := env.db.Where("username = ?", "user-a").First(&first).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Delete(&first).Error; err != nil {
		t.Fatal(err)
	}
	if err := AllService.UserService.Create(&model.User{Username: "user-again"}); err != nil {
		t.Fatalf("create after delete: %v", err)
	}
}

func TestQuotaBoundaryAddressBookEntries(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaAddressBookEntries: 2})

	for i := 0; i < 2; i++ {
		if err := AllService.AddressBookService.Create(&model.AddressBook{Id: "peer", UserId: 1}); err != nil {
			t.Fatalf("create entry %d: %v", i, err)
		}
	}
	err := AllService.AddressBookService.Create(&model.AddressBook{Id: "peer-over", UserId: 1})
	if !IsEntitlementError(err) {
		t.Fatalf("N+1 address book error = %v", err)
	}
	// The native add path is the same quota.
	if err := AllService.AddressBookService.AddAddressBook(&model.AddressBook{Id: "peer-native", UserId: 1}); !IsEntitlementError(err) {
		t.Fatalf("N+1 native add error = %v", err)
	}
}

func TestQuotaBoundaryManagedDevices(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 2,
		model.LicenseQuotaAssignments:    10,
	})

	// Unmanaged rows are not managed devices and never consume the quota.
	for i := 0; i < 5; i++ {
		if err := AllService.PeerService.Create(&model.Peer{Id: "anonymous-" + string(rune('a'+i))}); err != nil {
			t.Fatalf("unmanaged peer %d rejected: %v", i, err)
		}
	}
	used, err := env.svc.QuotaUsage(model.LicenseQuotaManagedDevices)
	if err != nil || used != 0 {
		t.Fatalf("managed devices after unmanaged rows = %d, err %v", used, err)
	}

	if err := AllService.PeerService.Create(&model.Peer{Id: "grouped-1", GroupId: 7}); err != nil {
		t.Fatalf("first managed device: %v", err)
	}
	if err := AllService.PeerService.Create(&model.Peer{Id: "assigned-1", UserId: 1}); err != nil {
		t.Fatalf("second managed device: %v", err)
	}
	if err := AllService.PeerService.Create(&model.Peer{Id: "grouped-over", GroupId: 7}); !IsEntitlementError(err) {
		t.Fatalf("N+1 managed device error = %v", err)
	}
}

func TestQuotaBoundaryAssignments(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 10,
		model.LicenseQuotaAssignments:    1,
	})
	if err := AllService.PeerService.Create(&model.Peer{Id: "assigned-1", UserId: 1}); err != nil {
		t.Fatalf("first assignment: %v", err)
	}
	if err := AllService.PeerService.Create(&model.Peer{Id: "assigned-over", UserId: 1}); !IsEntitlementError(err) {
		t.Fatalf("N+1 assignment error = %v", err)
	}
	// A group-managed device consumes managed_devices but not assignments.
	if err := AllService.PeerService.Create(&model.Peer{Id: "grouped-1", GroupId: 3}); err != nil {
		t.Fatalf("group-managed device rejected by assignments: %v", err)
	}
}

func TestDowngradeKeepsExistingRows(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, []string{model.LicenseFeatureAddressBook}, map[string]uint64{
		model.LicenseQuotaAddressBookEntries: 5,
	})
	for i := 0; i < 3; i++ {
		if err := AllService.AddressBookService.Create(&model.AddressBook{Id: "peer-" + string(rune('a'+i)), UserId: 1}); err != nil {
			t.Fatalf("create entry %d: %v", i, err)
		}
	}
	collection := &model.AddressBookCollection{UserId: 1, Name: "kept"}
	if err := AllService.AddressBookService.CreateCollection(collection); err != nil {
		t.Fatal(err)
	}

	// Lower license: one entry, and no address-book feature at all.
	lower := env.validPayload()
	lower.LicenseId = "lic-lower"
	lower.Features = nil
	lower.Quotas = map[string]uint64{model.LicenseQuotaAddressBookEntries: 1}
	env.importValid(t, lower)
	env.svc.invalidate()

	// Existing rows stay listable, readable, updatable and deletable.
	list := AllService.AddressBookService.List(1, 10, nil)
	if list.Total != 3 {
		t.Fatalf("entries after downgrade = %d, want 3", list.Total)
	}
	var entry model.AddressBook
	if err := env.db.Where("id = ?", "peer-a").First(&entry).Error; err != nil {
		t.Fatalf("read after downgrade: %v", err)
	}
	if err := AllService.AddressBookService.UpdateByMap(&entry, map[string]any{"alias": "renamed"}); err != nil {
		t.Fatalf("update after downgrade: %v", err)
	}
	if err := AllService.AddressBookService.Delete(&entry); err != nil {
		t.Fatalf("delete after downgrade: %v", err)
	}
	// Nothing was deleted by the downgrade itself and the collection is kept.
	var collections int64
	env.db.Model(&model.AddressBookCollection{}).Count(&collections)
	if collections != 1 {
		t.Fatalf("collections after downgrade = %d", collections)
	}
	// Only new over-quota operations are blocked.
	if err := AllService.AddressBookService.Create(&model.AddressBook{Id: "peer-new", UserId: 1}); !IsEntitlementError(err) {
		t.Fatalf("new entry over downgraded quota error = %v", err)
	}
	// The gated feature is gone, but the data is not.
	if err := env.svc.CheckFeature(model.LicenseFeatureAddressBook); err == nil {
		t.Fatal("address_book feature still granted after downgrade")
	}
}

func TestStatusReportsOverQuota(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaAddressBookEntries: 1})
	// Two rows exist (created before the limit applied), so usage is over it.
	for i := 0; i < 2; i++ {
		if err := env.db.Create(&model.AddressBook{Id: "over-" + string(rune('a'+i)), UserId: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	status := env.svc.Status()
	if status.Usage[model.LicenseQuotaAddressBookEntries] != 2 {
		t.Fatalf("usage = %+v", status.Usage)
	}
	if len(status.OverQuota) != 1 || status.OverQuota[0] != model.LicenseQuotaAddressBookEntries {
		t.Fatalf("over quota = %+v", status.OverQuota)
	}
	// Over-quota is a state, not a deletion: the rows are still there.
	var count int64
	env.db.Model(&model.AddressBook{}).Count(&count)
	if count != 2 {
		t.Fatalf("rows after over-quota report = %d", count)
	}
}

// A Pro license never grants access to a device: ACL stays authoritative.
func TestACLAuthoritativeUnderProLicense(t *testing.T) {
	env := newQuotaTestEnv(t)
	env.proLicense(t, model.LicenseFeatureIDs(), nil)

	owner := &model.User{Username: "owner"}
	other := &model.User{Username: "other"}
	if err := env.db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(other).Error; err != nil {
		t.Fatal(err)
	}
	collection := &model.AddressBookCollection{UserId: owner.Id, Name: "devices"}
	if err := AllService.AddressBookService.CreateCollection(collection); err != nil {
		t.Fatal(err)
	}
	if !AllService.AddressBookService.CheckUserReadPrivilege(owner, owner.Id, collection.Id) {
		t.Fatal("owner lost access under a Pro license")
	}
	if AllService.AddressBookService.CheckUserReadPrivilege(other, owner.Id, collection.Id) {
		t.Fatal("Pro license granted a device the ACL does not allow")
	}
	if AllService.AddressBookService.CheckUserWritePrivilege(other, owner.Id, collection.Id) {
		t.Fatal("Pro license granted write access the ACL does not allow")
	}
}

// LDAP authentication is a login entry and is never gated by the tariff: on
// the Free tier the directory is still attempted and the local database stays
// the fallback. Disabling password login closes only the local path.
func TestLDAPLoginEntryNotTariffGated(t *testing.T) {
	env := newQuotaTestEnv(t)
	AllService.UserService = &UserService{}
	AllService.LdapService = &LdapService{}
	Config.Ldap.Enable = true
	env.freeTier(t, nil)

	hash, err := utils.EncryptPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.User{Username: "local", Password: hash, Status: model.COMMON_STATUS_ENABLE}).Error; err != nil {
		t.Fatal(err)
	}
	user := AllService.UserService.InfoByUsernamePassword("local", "secret")
	if user == nil || user.Username != "local" {
		t.Fatalf("local login with LDAP enabled = %+v", user)
	}
	if !strings.Contains(env.logBuf.String(), "LDAP authentication failed") {
		t.Fatalf("LDAP was not attempted without the ldap feature: %q", env.logBuf.String())
	}

	// The disable-pwd-login setting still closes local account passwords:
	// LDAP (attempted just above) is then the only password entry.
	Config.App.DisablePwdLogin = true
	if user := AllService.UserService.InfoByUsernamePassword("local", "secret"); user.Id != 0 {
		t.Fatalf("local password accepted while password login is disabled: %+v", user)
	}
}

func TestEntitlementErrorCodesAreDistinct(t *testing.T) {
	feature := newFeatureEntitlementError(model.LicenseFeatureSSO)
	quota := newQuotaEntitlementError(model.LicenseQuotaUsers, 3, 3)
	if feature.EntitlementCode() == quota.EntitlementCode() {
		t.Fatalf("feature and quota share code %q", feature.EntitlementCode())
	}
	if feature.EntitlementCode() != EntitlementCodeFeature || quota.EntitlementCode() != EntitlementCodeQuota {
		t.Fatalf("codes = %q / %q", feature.EntitlementCode(), quota.EntitlementCode())
	}
	// The messages never contain license artifact or key material.
	for _, rejection := range []*EntitlementError{feature, quota} {
		for _, secret := range []string{"payload", "signature", "BEGIN KEY"} {
			if strings.Contains(strings.ToLower(rejection.Error()), strings.ToLower(secret)) {
				t.Fatalf("rejection %q leaks %q", rejection.Error(), secret)
			}
		}
	}
}

// A forward clock error must not persist an unbounded watermark, and a
// confirmed admin reset must recover a valid license.
func TestLicenseWatermarkBoundedAndResettable(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	row := env.importValid(t, env.validPayload())

	// A wildly forward clock at startup.
	env.now = time.Unix(row.ExpiresAt+10*365*24*3600, 0)
	if err := env.svc.Recover(); err != nil {
		t.Fatalf("recover with forward clock: %v", err)
	}
	var saved model.License
	if err := env.db.First(&saved, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	bound := row.ExpiresAt + LicenseGracePeriodSeconds + int64(config.DefaultLicenseClockSkew/time.Second)
	if saved.LastSeenAt != bound {
		t.Fatalf("watermark = %d, want clamped %d", saved.LastSeenAt, bound)
	}
	if saved.LastSeenAt >= env.now.Unix() {
		t.Fatalf("watermark %d was not clamped below the bad clock %d", saved.LastSeenAt, env.now.Unix())
	}

	// Once the clock is corrected the bounded watermark still flags a
	// rollback (that is the detection), so the documented recovery is the
	// confirmed admin reset - never an unconfirmed one.
	env.now = time.Unix(row.ExpiresAt-10*24*3600, 0)
	reset := &LicenseService{Now: func() time.Time { return env.now }}
	if err := reset.ResetClock(false); !errors.Is(err, ErrLicenseResetConfirm) {
		t.Fatalf("unconfirmed reset error = %v", err)
	}
	if err := reset.ResetClock(true); err != nil {
		t.Fatalf("confirmed reset: %v", err)
	}
	ent := reset.Entitlements()
	if ent.State != model.LicenseStateValid || !ent.Pro {
		t.Fatalf("entitlements after reset = %+v", ent)
	}
	// The reset only lowers the watermark: the license itself is untouched.
	var after model.License
	if err := env.db.First(&after, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	if after.LicenseId != row.LicenseId || after.ArtifactHash != row.ArtifactHash {
		t.Fatalf("reset changed the license: %+v", after)
	}
}

// A failed SetProfile must not leave a stale snapshot cached.
func TestSetProfileInvalidatesCacheOnError(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	env.importValid(t, env.validPayload())
	if ent := env.svc.Entitlements(); !ent.Pro {
		t.Fatalf("primed entitlements = %+v", ent)
	}
	// Make the write fail after the snapshot was primed.
	if err := env.db.Migrator().DropTable(&model.LicenseActivation{}); err != nil {
		t.Fatalf("drop activation table: %v", err)
	}
	if err := env.svc.SetProfile(model.LicenseProfileOff, false); err == nil {
		t.Fatal("SetProfile unexpectedly succeeded without its table")
	}
	// The cache must be gone: the failed evaluation now fails closed instead
	// of returning the stale Pro snapshot.
	ent := env.svc.Entitlements()
	if ent.Pro {
		t.Fatalf("stale snapshot survived a failed SetProfile: %+v", ent)
	}
}

// A malformed stored quota map must not silently remove every limit: the
// license is treated as invalid (no Pro, no granted features) and the
// Free-tier quotas apply instead.
func TestCorruptStoredQuotasFailClosed(t *testing.T) {
	env := newLicenseTestEnv(t)
	previousFree := Config.License.FreeQuotas
	Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: 2}
	t.Cleanup(func() { Config.License.FreeQuotas = previousFree })

	row := env.importValid(t, env.validPayload())
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	env.svc.invalidate()
	if err := env.db.Model(&model.License{}).Where("id = ?", row.Id).
		UpdateColumn("quotas", `{"users":"many"}`).Error; err != nil {
		t.Fatal(err)
	}
	env.svc.invalidate()

	ent := env.svc.Entitlements()
	if ent.Pro || ent.State != model.LicenseStateInvalid || ent.StateReason != "invalid_quotas" {
		t.Fatalf("corrupt quota entitlement = %+v, want invalid without Pro", ent)
	}
	if len(ent.Features) != 0 {
		t.Fatalf("corrupt quotas granted features: %+v", ent.Features)
	}
	if got, ok := ent.Quota(model.LicenseQuotaUsers); !ok || got != 2 {
		t.Fatalf("users quota = %d/%v, want the Free-tier 2", got, ok)
	}
	if !strings.Contains(env.logBuf.String(), "license quotas are unreadable") {
		t.Fatal("corrupt quotas were not logged")
	}
}

// A request deadline bounds the first-use license snapshot read; a cached
// snapshot needs no read and stays usable.
func TestEntitlementsContextBoundsSnapshotLoad(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	env.importValid(t, env.validPayload())
	env.svc.invalidate()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := env.svc.loadContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("loadContext(cancelled) error = %v, want context.Canceled", err)
	}
	// The failed load is not cached and fails closed for that call.
	if ent := env.svc.EntitlementsContext(ctx); ent.Pro {
		t.Fatalf("cancelled load granted Pro: %+v", ent)
	}
	// A cached snapshot performs no database read, so the same cancelled
	// context still evaluates.
	if ent := env.svc.Entitlements(); !ent.Pro {
		t.Fatalf("cached entitlements = %+v, want Pro", ent)
	}
	if ent := env.svc.EntitlementsContext(ctx); !ent.Pro {
		t.Fatalf("cached entitlements with cancelled context = %+v, want Pro", ent)
	}
}

func TestFreeQuotaProblems(t *testing.T) {
	problems := freeQuotaProblems(map[string]uint64{
		model.LicenseQuotaUsers:         0,
		"not_a_quota":                   3,
		model.LicenseQuotaRelayChannels: 0,
		model.LicenseQuotaAssignments:   2,
	})
	if len(problems) != 3 {
		t.Fatalf("problems = %v, want three (zero users, unknown name, zero relay_channels)", problems)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{`"users"`, `"not_a_quota"`, `"relay_channels"`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s in %v", want, problems)
		}
	}
	if strings.Contains(joined, "assignments") {
		t.Fatalf("positive known quota reported: %v", problems)
	}
	if got := freeQuotaProblems(nil); len(got) != 0 {
		t.Fatalf("empty quotas = %v", got)
	}
}

func TestWarnFreeQuotaConfigLogsProblems(t *testing.T) {
	env := newLicenseTestEnv(t)
	Config.License.FreeQuotas = map[string]uint64{
		"not_a_quota":                 3,
		model.LicenseQuotaUsers:       0,
		model.LicenseQuotaAssignments: 1,
	}
	WarnFreeQuotaConfig()
	logged := env.logBuf.String()
	for _, want := range []string{"not_a_quota", "users"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("startup log missing %s: %s", want, logged)
		}
	}
	if strings.Contains(logged, "assignments") {
		t.Fatalf("positive known quota reported: %s", logged)
	}
}

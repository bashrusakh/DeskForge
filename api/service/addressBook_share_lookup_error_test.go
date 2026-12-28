package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

func TestResolveSharedPeerDistinguishesNotFoundAndLookupFailure(t *testing.T) {
	t.Run("unknown token stays not found", func(t *testing.T) {
		newOrgScopeFixture(t, true)
		record, scope, err := AllService.AddressBookService.ResolveSharedPeerForExchange("missing-token")
		if record != nil || scope != (Scope{}) || err != nil {
			t.Fatalf("unknown token = %+v %+v %v, want nil zero-scope nil error", record, scope, err)
		}
		if got := AllService.AddressBookService.SharedPeer("missing-token"); got != nil {
			t.Fatalf("SharedPeer unknown token = %+v, want nil", got)
		}
	})
	t.Run("share table database error is lookup failure", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		if err := f.db.Migrator().DropTable(&model.ShareRecord{}); err != nil {
			t.Fatal(err)
		}
		record, scope, err := AllService.AddressBookService.ResolveSharedPeerForExchange("any-token")
		if record != nil || scope != (Scope{}) || !errors.Is(err, ErrShareTargetLookupFailed) {
			t.Fatalf("share table failure = %+v %+v %v, want lookup failure", record, scope, err)
		}
		if got, gotScope := AllService.AddressBookService.SharedPeerScope("any-token"); got != nil || gotScope != (Scope{}) {
			t.Fatalf("SharedPeerScope wrapper = %+v %+v, want nil", got, gotScope)
		}
	})
}

func TestResolveSharedPeerOwnerLookupFailure(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("share-owner-lookup", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	disabled := f.createUser("share-owner-disabled", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	if err := f.db.Model(&model.User{}).Where("id = ?", disabled.Id).
		Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	for _, record := range []*model.ShareRecord{
		{UserId: owner.Id, PeerId: "peer", ShareToken: "owner-lookup-token", Password: "pw", Expire: 0},
		{UserId: disabled.Id, PeerId: "peer", ShareToken: "disabled-owner-token", Password: "pw", Expire: 0},
	} {
		if err := f.db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	if got, scope, err := AllService.AddressBookService.ResolveSharedPeerForExchange("disabled-owner-token"); got != nil || scope != (Scope{}) || err != nil {
		t.Fatalf("disabled owner = %+v %+v %v, want unavailable nil record", got, scope, err)
	}
	if err := f.db.Migrator().DropTable(&model.User{}); err != nil {
		t.Fatal(err)
	}
	record, scope, err := AllService.AddressBookService.ResolveSharedPeerForExchange("owner-lookup-token")
	if record != nil || scope != (Scope{}) || !errors.Is(err, ErrShareTargetLookupFailed) {
		t.Fatalf("owner lookup failure = %+v %+v %v, want lookup failure", record, scope, err)
	}
}

package api

import (
	"encoding/json"
	"testing"
)

func TestPersonalAddressBookFormPreservesTypedCredentials(t *testing.T) {
	var form PersonalAddressBookForm
	if err := json.Unmarshal([]byte(`{"id":"peer-id","password":"password-secret","hash":"hash-secret"}`), &form); err != nil {
		t.Fatalf("decode personal address book form failed: %v", err)
	}
	peer := form.ToAddressBook()
	if peer.Password != "password-secret" || peer.Hash != "hash-secret" {
		t.Fatal("typed personal address book credentials were not preserved")
	}
}

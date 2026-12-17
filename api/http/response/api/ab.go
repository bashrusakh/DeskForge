package api

import (
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

type SharedProfilesPayload struct {
	Guid  string `json:"guid"`
	Name  string `json:"name"`
	Owner string `json:"owner"`
	Note  string `json:"note"`
	Rule  int    `json:"rule"`
}

// AddressBookPeerPayload is only used after the native book's read ACL.
// Personal hashes and shared passwords are opaque client protocol values,
// not part of the ordinary administrative DTO.
type AddressBookPeerPayload struct {
	*model.AddressBookSafe
	Password string `json:"password,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

func NewAddressBookPeerPayload(ab *model.AddressBook, personal bool) (*AddressBookPeerPayload, error) {
	p := &AddressBookPeerPayload{AddressBookSafe: ab.Safe()}
	var err error
	if personal {
		p.Hash, err = utils.DecryptSecret(ab.Hash)
	} else {
		p.Password, err = utils.DecryptSecret(ab.Password)
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

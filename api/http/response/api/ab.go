package api

import (
	"strconv"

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
//
// The RustDesk client decodes forceAlwaysRelay from the JSON string "true"
// and same_server from snake_case, so the wire fields below override the
// embedded camelCase/bool values. sameServer is still emitted during the
// transition.
type AddressBookPeerPayload struct {
	*model.AddressBookSafe
	Password string `json:"password,omitempty"`
	Hash     string `json:"hash,omitempty"`

	SameServerWire       bool   `json:"same_server"`
	ForceAlwaysRelayWire string `json:"forceAlwaysRelay"`
}

func NewAddressBookPeerPayload(ab *model.AddressBook, personal bool) (*AddressBookPeerPayload, error) {
	p := &AddressBookPeerPayload{
		AddressBookSafe:      ab.Safe(),
		SameServerWire:       ab.SameServer,
		ForceAlwaysRelayWire: strconv.FormatBool(ab.ForceAlwaysRelay),
	}
	// Deleted entries keep only the marker; never decrypt or expose their
	// stored credentials, even when the stored ciphertext is unusable.
	if ab.Deleted {
		return p, nil
	}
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

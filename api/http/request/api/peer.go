package api

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"rustdesk-server/api/model"
)

type PeerForm struct {
	Cpu      string `json:"cpu"`
	Hostname string `json:"hostname"`
	Id       string `json:"id"`
	Memory   string `json:"memory"`
	Os       string `json:"os"`
	Username string `json:"username"`
	Uuid     string `json:"uuid"`
	Version  string `json:"version"`
}

func (pf *PeerForm) ToPeer() *model.Peer {
	return &model.Peer{
		Cpu:      pf.Cpu,
		Hostname: pf.Hostname,
		Id:       pf.Id,
		Memory:   pf.Memory,
		Os:       pf.Os,
		Username: pf.Username,
		Uuid:     pf.Uuid,
		Version:  pf.Version,
	}
}

// PersonalAddressBookForm
type PersonalAddressBookForm struct {
	model.AddressBook
	ForceAlwaysRelay string `json:"forceAlwaysRelay"`
	Password         string `json:"password"`
	Hash             string `json:"hash"`
}

func (pabf *PersonalAddressBookForm) ToAddressBook() *model.AddressBook {
	return &model.AddressBook{
		RowId:            pabf.RowId,
		Id:               pabf.Id,
		Username:         pabf.Username,
		Password:         pabf.Password,
		Hostname:         pabf.Hostname,
		Alias:            pabf.Alias,
		Platform:         pabf.Platform,
		Tags:             pabf.Tags,
		Hash:             pabf.Hash,
		UserId:           pabf.UserId,
		ForceAlwaysRelay: pabf.ForceAlwaysRelay == "true",
		RdpPort:          pabf.RdpPort,
		RdpUsername:      pabf.RdpUsername,
		Online:           pabf.Online,
		LoginName:        pabf.LoginName,
		SameServer:       pabf.SameServer,
	}
}

// PeerUpdateForm is the peer update payload the stock client sends to
// PUT /ab/peer/update/:guid. Pointer fields distinguish an omitted field from
// an explicit empty value so an update touches only what the client sent; a
// JSON null for a pointer field is treated as omitted (a no-op).
type PeerUpdateForm struct {
	Id       string    `json:"id"`
	Username *string   `json:"username"`
	Hostname *string   `json:"hostname"`
	Platform *string   `json:"platform"`
	Alias    *string   `json:"alias"`
	Tags     *[]string `json:"tags"`
	Password *string   `json:"password"`
	Hash     *string   `json:"hash"`
}

// peerUpdateFields is the complete set of keys the address book can store or
// use to select the updated row.
var peerUpdateFields = map[string]struct{}{
	"id": {}, "username": {}, "hostname": {}, "platform": {},
	"alias": {}, "tags": {}, "password": {}, "hash": {},
}

// UnmarshalJSON rejects fields the address book cannot store instead of
// letting encoding/json ignore them. The stock client sends note for a column
// that does not exist; dropping it silently loses user data.
func (f *PeerUpdateForm) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	unsupported := make([]string, 0, len(fields))
	for name := range fields {
		if _, ok := peerUpdateFields[name]; !ok {
			unsupported = append(unsupported, name)
		}
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		return fmt.Errorf("unsupported field(s): %s", strings.Join(unsupported, ", "))
	}
	type plain PeerUpdateForm
	return json.Unmarshal(data, (*plain)(f))
}

type TagAddForm struct {
	Name  string `json:"name"`
	Color uint   `json:"color"`
}

func (f *TagAddForm) ToTag() *model.Tag {
	return &model.Tag{Name: f.Name, Color: f.Color}
}

type TagRenameForm struct {
	Old string `json:"old"`
	New string `json:"new"`
}
type TagColorForm struct {
	Name  string `json:"name"`
	Color uint   `json:"color"`
}

type PeerInfoInHeartbeat struct {
	Id   string `json:"id"`
	Uuid string `json:"uuid"`
	Ver  int    `json:"ver"`
}

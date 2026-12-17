package api

import (
	"errors"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
	"time"
)

type WebClientPeerPayload struct {
	ViewStyle       string                   `json:"view-style"`
	Tm              int64                    `json:"tm"`
	Info            WebClientPeerInfoPayload `json:"info"`
	Tmppwd          string                   `json:"tmppwd"`
	DevicePassword  string                   `json:"device_password,omitempty"`
}

type WebClientPeerInfoPayload struct {
	Username string `json:"username"`
	Hostname string `json:"hostname"`
	Platform string `json:"platform"`
	Id       string `json:"id"`
}

func (wcpp *WebClientPeerPayload) FromAddressBook(a *model.AddressBook) {
	wcpp.ViewStyle = "shrink"
	//24
	wcpp.Tm = time.Now().Add(-time.Hour * 24).UnixNano()
	wcpp.Info = WebClientPeerInfoPayload{
		Username: a.Username,
		Hostname: a.Hostname,
		Platform: a.Platform,
	}
}

func (wcpp *WebClientPeerPayload) FromShareRecord(sr *model.ShareRecord) error {
	password, err := utils.DecryptSecret(sr.Password)
	if err != nil {
		return err
	}
	wcpp.ViewStyle = "shrink"
	//24
	wcpp.Tm = time.Now().UnixNano()
	switch sr.CredentialFormat {
	case "", model.ShareCredentialHash:
		wcpp.Tmppwd = password
	case model.ShareCredentialPassword:
		wcpp.DevicePassword = password
	default:
		return errors.New("invalid share credential format")
	}
	wcpp.Info = WebClientPeerInfoPayload{
		Username: "",
		Hostname: "",
		Platform: "",
		Id:       sr.PeerId,
	}
	return nil
}

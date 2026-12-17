package api

// DeviceDeployForm is the stock client's deployment body: the device id it is
// about to register, the UUID and the Ed25519 public key. The service owns the
// grammar; the id is a peer id, the UUID accepts the bounded hex/base64
// representations of a device claim, and pk is standard base64 of exactly 32
// bytes.
type DeviceDeployForm struct {
	Id   string `json:"id"`
	Uuid string `json:"uuid"`
	Pk   string `json:"pk"`
}

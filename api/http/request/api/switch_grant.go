package api

// SwitchGrantForm is the stock client's switch-grant registration body.
//
// Id is the local device id (peer-id grammar), SwitchCodeVerifier the standard
// padded base64 SHA-256 verifier (32 decoded bytes), Timestamp the Unix
// seconds as a decimal JSON string, and Signature the standard padded base64
// Ed25519 signature (64 decoded bytes) over the pinned message
// "switch-grant\0"+id+"\0"+verifier+"\0"+timestamp. The service validates every
// field; this type is only the typed wire shape.
type SwitchGrantForm struct {
	Id                 string `json:"id"`
	SwitchCodeVerifier string `json:"switch_code_verifier"`
	Timestamp          string `json:"timestamp"`
	Signature          string `json:"signature"`
}

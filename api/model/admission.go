package model

// Relay commercial classes carried in an admission answer. The class is the
// evaluated tier of the requester, never its own claim: it comes from the
// signed license or the configured Free tier.
const (
	RelayClassFree = "free"
	RelayClassPro  = "pro"
)

// RelayCommercialContext is the bounded commercial context of one RELAY
// admission answer. Every field is optional and the zero value is omitted
// from the JSON, so an installation with the activation profile off answers
// exactly as before and an old HBBS keeps working.
//
// Scope is an opaque id, never a peer id or a secret: "user:<id>" for an
// authenticated Free user and "license:<short artifact hash>" for Pro. It is
// only a counter key in HBBR; it grants nothing by itself. Channels is the
// concurrent outgoing relay pair cap (0 = no commercial cap) and
// BandwidthKbps is the per-pair cap in kbit/s (0 = no commercial cap).
type RelayCommercialContext struct {
	Class         string `json:"class,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Channels      uint64 `json:"channels,omitempty"`
	BandwidthKbps uint64 `json:"bandwidth_kbps,omitempty"`
}

// AdmissionAnswer is one admission response on the internal policy channel:
// the ACL verdict plus the optional commercial context. Both members are
// embedded, so the JSON is flat and the existing "allow"/"reason" fields stay
// byte-compatible.
type AdmissionAnswer struct {
	AccessDecision
	RelayCommercialContext
}

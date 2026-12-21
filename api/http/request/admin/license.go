package admin

// LicenseImportForm carries one offline license artifact. Artifact is the
// complete signed JSON document; it is verified before anything is stored and
// is never persisted or logged.
type LicenseImportForm struct {
	Artifact string `json:"artifact" binding:"required"`
}

// LicenseProfileForm selects the explicit activation profile. A change away
// from "off" requires Confirm because it starts commercial enforcement.
type LicenseProfileForm struct {
	Profile string `json:"profile" binding:"required"`
	Confirm bool   `json:"confirm"`
}

// LicenseRevokeForm requires an explicit confirmation for the destructive
// revocation.
type LicenseRevokeForm struct {
	Confirm bool `json:"confirm"`
}

// LicenseResetClockForm requires an explicit confirmation before the persisted
// clock watermark is lowered. It never changes the license itself.
type LicenseResetClockForm struct {
	Confirm bool `json:"confirm"`
}

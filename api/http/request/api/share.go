package api

// ShareTokenForm is the web-client share exchange payload. The token is
// opaque; the server validates it against a live share record.
type ShareTokenForm struct {
	ShareToken string `json:"share_token" validate:"required"`
}

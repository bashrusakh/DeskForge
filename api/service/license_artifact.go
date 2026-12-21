package service

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"rustdesk-server/api/model"
)

// LicenseArtifactVersion is the only supported offline artifact payload
// version. A newer artifact is rejected as unsupported instead of being
// partially applied.
const LicenseArtifactVersion = 1

// MaxLicenseArtifactBytes bounds the offline artifact before any parsing.
// A license payload is a handful of fields; the bound keeps a hostile file from
// exhausting memory or the database text columns.
const MaxLicenseArtifactBytes = 64 << 10 // 64 KiB

// maxLicenseJSONDepth bounds nesting during the duplicate-key walk so a
// hostile 64 KiB document cannot force unbounded recursion.
const maxLicenseJSONDepth = 32

// maxLicenseUnixTime bounds signed timestamps (2200-01-01T00:00:00Z) so the
// grace-period arithmetic can never overflow.
const maxLicenseUnixTime int64 = 7258118400

// LicenseArtifactError is the safe, bounded verification failure surfaced to
// administrators. Code is machine-readable; Message never contains artifact
// content, signature bytes or key material.
type LicenseArtifactError struct {
	Code    string
	Message string
}

func (e *LicenseArtifactError) Error() string { return e.Message }

// Verification failure codes.
const (
	LicenseErrorMalformed          = "malformed"
	LicenseErrorOversized          = "oversized"
	LicenseErrorUnsupportedVersion = "unsupported_version"
	LicenseErrorSignature          = "signature_invalid"
	LicenseErrorNoPublicKey        = "no_public_key"
	LicenseErrorInvalidClaims      = "invalid_claims"
)

var (
	ErrLicenseMalformed          = &LicenseArtifactError{Code: LicenseErrorMalformed, Message: "license file is malformed"}
	ErrLicenseOversized          = &LicenseArtifactError{Code: LicenseErrorOversized, Message: "license file is too large"}
	ErrLicenseUnsupportedVersion = &LicenseArtifactError{Code: LicenseErrorUnsupportedVersion, Message: "license file version is not supported"}
	ErrLicenseSignature          = &LicenseArtifactError{Code: LicenseErrorSignature, Message: "license signature is invalid"}
	ErrLicenseNoPublicKey        = &LicenseArtifactError{Code: LicenseErrorNoPublicKey, Message: "no license public key is configured"}
	ErrLicenseInvalidClaims      = &LicenseArtifactError{Code: LicenseErrorInvalidClaims, Message: "license claims are invalid"}
)

// LicenseArtifact is a verified payload. PayloadBytes are the exact signed
// bytes as they appeared in the file; PayloadHash identifies them without
// storing the artifact.
type LicenseArtifact struct {
	Payload      model.LicensePayload
	PayloadBytes []byte
	PayloadHash  string
}

// ParseLicenseArtifact verifies a detached-signature offline license file:
//
//	{"payload": {...}, "signature": "<standard base64 Ed25519 signature>"}
//
// The signature covers the exact UTF-8 bytes of the payload member as they
// appear in the file - the verifier never re-canonicalizes before verifying.
// The payload is then parsed independently and validated against the bounded
// feature/quota vocabulary. No error ever includes payload, signature or key
// content.
func ParseLicenseArtifact(raw []byte, publicKeys []ed25519.PublicKey) (*LicenseArtifact, error) {
	if len(raw) == 0 {
		return nil, ErrLicenseMalformed
	}
	if len(raw) > MaxLicenseArtifactBytes {
		return nil, ErrLicenseOversized
	}
	if err := validateLicenseJSON(raw); err != nil {
		return nil, ErrLicenseMalformed
	}

	var outer struct {
		Payload   json.RawMessage `json:"payload"`
		Signature string          `json:"signature"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&outer); err != nil {
		return nil, ErrLicenseMalformed
	}
	if err := ensureJSONEOF(dec); err != nil {
		return nil, ErrLicenseMalformed
	}
	if len(outer.Payload) == 0 || outer.Signature == "" {
		return nil, ErrLicenseMalformed
	}

	signature, err := base64.StdEncoding.DecodeString(outer.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return nil, ErrLicenseSignature
	}
	if len(publicKeys) == 0 {
		return nil, ErrLicenseNoPublicKey
	}
	verified := false
	for _, key := range publicKeys {
		if len(key) == ed25519.PublicKeySize && ed25519.Verify(key, outer.Payload, signature) {
			verified = true
			break
		}
	}
	if !verified {
		return nil, ErrLicenseSignature
	}

	payload, err := parseLicensePayload(outer.Payload)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(outer.Payload)
	return &LicenseArtifact{
		Payload:      *payload,
		PayloadBytes: append([]byte(nil), outer.Payload...),
		PayloadHash:  hex.EncodeToString(sum[:]),
	}, nil
}

// parseLicensePayload decodes and validates the signed payload.
func parseLicensePayload(raw []byte) (*model.LicensePayload, error) {
	var payload model.LicensePayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return nil, ErrLicenseMalformed
	}
	if err := ensureJSONEOF(dec); err != nil {
		return nil, ErrLicenseMalformed
	}
	if payload.Version != LicenseArtifactVersion {
		return nil, ErrLicenseUnsupportedVersion
	}
	if err := validateLicenseClaims(&payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// validateLicenseClaims checks the bounded vocabulary and the internal time
// consistency of a signed payload.
func validateLicenseClaims(payload *model.LicensePayload) error {
	if !validLicenseString(payload.LicenseId, 128) {
		return ErrLicenseInvalidClaims
	}
	if payload.Scope.Type != model.LicenseScopeSelfHosted && payload.Scope.Type != model.LicenseScopeCloud {
		return ErrLicenseInvalidClaims
	}
	if !validLicenseString(payload.Scope.Identifier, 255) {
		return ErrLicenseInvalidClaims
	}
	if len(payload.Features) > len(model.LicenseFeatureIDs()) {
		return ErrLicenseInvalidClaims
	}
	seen := make(map[string]struct{}, len(payload.Features))
	for _, id := range payload.Features {
		if !model.IsKnownLicenseFeature(id) {
			return ErrLicenseInvalidClaims
		}
		if _, dup := seen[id]; dup {
			return ErrLicenseInvalidClaims
		}
		seen[id] = struct{}{}
	}
	for name := range payload.Quotas {
		if !model.IsKnownLicenseQuota(name) {
			return ErrLicenseInvalidClaims
		}
	}
	if payload.IssuedAt <= 0 || payload.NotBefore < 0 || payload.ExpiresAt <= payload.NotBefore {
		return ErrLicenseInvalidClaims
	}
	if payload.IssuedAt > maxLicenseUnixTime || payload.NotBefore > maxLicenseUnixTime || payload.ExpiresAt > maxLicenseUnixTime {
		return ErrLicenseInvalidClaims
	}
	if len(payload.PolicyVersion) > 64 {
		return ErrLicenseInvalidClaims
	}
	return nil
}

// validLicenseString accepts a non-empty, bounded, printable UTF-8 value.
func validLicenseString(value string, max int) bool {
	if value == "" || len(value) > max || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func ensureJSONEOF(dec *json.Decoder) error {
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing JSON content")
	}
	return nil
}

// validateLicenseJSON walks the document once to reject duplicate object keys
// and excessive nesting before the typed decoders run. encoding/json otherwise
// accepts duplicate keys silently, which lets a file mean different things to
// the issuer's serializer and to a verifier.
func validateLicenseJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkLicenseJSON(dec, 0); err != nil {
		return err
	}
	return ensureJSONEOF(dec)
}

func walkLicenseJSON(dec *json.Decoder, depth int) error {
	if depth > maxLicenseJSONDepth {
		return errors.New("json nesting too deep")
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("json object key is not a string")
			}
			if _, dup := seen[key]; dup {
				return errors.New("duplicate json object key")
			}
			seen[key] = struct{}{}
			if err := walkLicenseJSON(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token() // closing '}'
		return err
	case '[':
		for dec.More() {
			if err := walkLicenseJSON(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token() // closing ']'
		return err
	default:
		return errors.New("unexpected json delimiter")
	}
}

// SortedLicenseFeatureIDs returns the granted feature ids in stable order.
func SortedLicenseFeatureIDs(features map[string]bool) []string {
	ids := make([]string, 0, len(features))
	for id, granted := range features {
		if granted {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// DeniedLicenseFeatureIDs returns the known feature ids that are not granted,
// in stable order.
func DeniedLicenseFeatureIDs(features map[string]bool) []string {
	ids := make([]string, 0)
	for _, id := range model.LicenseFeatureIDs() {
		if !features[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

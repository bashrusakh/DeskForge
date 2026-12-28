package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"rustdesk-server/api/model"
)

const (
	// deployReceiptVersion is the only receipt format version.
	deployReceiptVersion = "v1"
	// deployReceiptMaxBytes is the maximum encoded v1 receipt length.
	deployReceiptMaxBytes = model.DeployReceiptV1MaxBytes
	// deployReceiptFingerprintHexChars is one SHA-256 digest as lower-case hex.
	deployReceiptFingerprintHexChars = 64
	// deployReceiptMaxDecimalDigits bounds the canonical decimal org and row
	// fields.
	deployReceiptMaxDecimalDigits = 20
)

var errDeployReceiptInvalid = errors.New("deploy receipt: invalid")

// deployReceipt is the validated content of one v1 deployment receipt.
type deployReceipt struct {
	Guid           string
	OrganizationID uint
	RowID          uint
	Fingerprint    string
}

// DeployReceiptLookup is the optional HBBS point-read seam that returns the
// stored deployment receipt for a registration GUID. The claiming paths use a
// type assertion so older PeerClaimLookup implementations stay valid and fail
// closed as no proof.
type DeployReceiptLookup interface {
	GetDeployReceiptByGuid(guid string) (string, error)
}

// buildDeployReceipt builds the canonical v1 receipt for one committed
// deployment row snapshot and consumption instant.
func buildDeployReceipt(guid string, row model.DeviceDeployment, consumedAt int64) (string, error) {
	if len(guid) != peerGuidHexChars || !isLowerHex(guid) {
		return "", fmt.Errorf("%w: non-canonical guid", errDeployReceiptInvalid)
	}
	if row.RowId == 0 || row.OrganizationId == 0 {
		return "", fmt.Errorf("%w: row and organization are required", errDeployReceiptInvalid)
	}
	snapshot := fmt.Sprintf(
		"deskforge-deploy-receipt-v1\nid=%s\nuuid=%s\npk=%s\ntoken=%d\nexpires=%d\nconsumed=%d\n",
		row.Id, row.UuidHex, row.PkHex, row.TokenId, row.ExpiresAt, consumedAt,
	)
	sum := sha256.Sum256([]byte(snapshot))
	fingerprint := hex.EncodeToString(sum[:])
	receipt := fmt.Sprintf(
		"%s:%s:%d:%d:%s", deployReceiptVersion, guid, row.OrganizationId, row.RowId, fingerprint,
	)
	if len(receipt) > deployReceiptMaxBytes {
		return "", fmt.Errorf("%w: oversized", errDeployReceiptInvalid)
	}
	return receipt, nil
}

// parseDeployReceipt strictly validates one v1 receipt string. It rejects any
// wrong version, malformed, empty or non-canonical field, uppercase hex,
// leading-zero or zero decimal, oversized value, extra field, whitespace or
// non-ASCII byte.
func parseDeployReceipt(raw string) (deployReceipt, error) {
	if len(raw) == 0 || len(raw) > deployReceiptMaxBytes {
		return deployReceipt{}, fmt.Errorf("%w: invalid length", errDeployReceiptInvalid)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x21 || raw[i] > 0x7e {
			return deployReceipt{}, fmt.Errorf("%w: non-printable byte", errDeployReceiptInvalid)
		}
	}
	parts := strings.Split(raw, ":")
	if len(parts) != 5 || parts[0] != deployReceiptVersion {
		return deployReceipt{}, fmt.Errorf("%w: unsupported version or field count", errDeployReceiptInvalid)
	}
	guid := parts[1]
	if len(guid) != peerGuidHexChars || !isLowerHex(guid) {
		return deployReceipt{}, fmt.Errorf("%w: invalid guid", errDeployReceiptInvalid)
	}
	orgID, ok := parseDeployReceiptPositiveDecimal(parts[2])
	if !ok {
		return deployReceipt{}, fmt.Errorf("%w: invalid organization", errDeployReceiptInvalid)
	}
	rowID, ok := parseDeployReceiptPositiveDecimal(parts[3])
	if !ok {
		return deployReceipt{}, fmt.Errorf("%w: invalid row", errDeployReceiptInvalid)
	}
	fingerprint := parts[4]
	if len(fingerprint) != deployReceiptFingerprintHexChars || !isLowerHex(fingerprint) {
		return deployReceipt{}, fmt.Errorf("%w: invalid fingerprint", errDeployReceiptInvalid)
	}
	return deployReceipt{
		Guid:           guid,
		OrganizationID: orgID,
		RowID:          rowID,
		Fingerprint:    fingerprint,
	}, nil
}

// parseDeployReceiptPositiveDecimal accepts only a canonical positive unsigned
// decimal of at most 20 digits.
func parseDeployReceiptPositiveDecimal(value string) (uint, bool) {
	if len(value) == 0 || len(value) > deployReceiptMaxDecimalDigits || value[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil || parsed == 0 || uint64(uint(parsed)) != parsed {
		return 0, false
	}
	return uint(parsed), true
}

// newDeployConsumeGuid returns a fresh random 16-byte GUID as lower-case hex.
func newDeployConsumeGuid() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// hasValidDeployReceiptProof reports whether the projection row and the HBBS
// receipt prove that tokenOrg may claim the captured registration GUID. Any
// unavailable lookup, transport or parse failure is treated as no proof rather
// than a database error.
func hasValidDeployReceiptProof(
	peer *model.Peer,
	capturedGuid string,
	tokenOrg uint,
	lookup PeerClaimLookup,
) bool {
	if tokenOrg == 0 || len(capturedGuid) != peerGuidHexChars || !isLowerHex(capturedGuid) {
		return false
	}
	if peer == nil || peer.RowId == 0 || peer.MatchState != model.PeerMatchStateMatched ||
		peer.Guid == nil || *peer.Guid != capturedGuid {
		return false
	}
	receiptLookup, ok := lookup.(DeployReceiptLookup)
	if !ok {
		return false
	}
	raw, err := receiptLookup.GetDeployReceiptByGuid(capturedGuid)
	if err != nil || raw == "" {
		return false
	}
	parsed, err := parseDeployReceipt(raw)
	if err != nil {
		return false
	}
	if parsed.Guid != capturedGuid || parsed.OrganizationID != tokenOrg || parsed.OrganizationID == 0 {
		return false
	}
	return parsed.RowID != 0 && len(parsed.Fingerprint) == deployReceiptFingerprintHexChars
}

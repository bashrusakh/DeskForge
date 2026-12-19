package service

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"sync"
	"time"
)

// Switch-grant contract constants. The stock client registers a grant before
// dialing back and later presents the switch code in its punch/relay request;
// the API derives the verifier from that code and looks it up at admission.
const (
	// switchGrantClockSkewSeconds is the accepted |now - timestamp| window of
	// a registration. Outside it the client is told the server time so it can
	// retry once with a fresh signature.
	switchGrantClockSkewSeconds int64 = 300
	// switchGrantStoreCapacity bounds the in-memory verifier store.
	switchGrantStoreCapacity = 4096
	// switchGrantLifetime is how long one accepted verifier stays usable.
	switchGrantLifetime = 10 * time.Minute
	// switchGrantVerifierBytes is the SHA-256 length of a verifier.
	switchGrantVerifierBytes = 32
	// switchGrantSignatureBytes is the Ed25519 signature length.
	switchGrantSignatureBytes = 64
	// maxSwitchGrantTimestampDigits bounds the decimal timestamp before the
	// int64 parse (19 digits is the int64 maximum).
	maxSwitchGrantTimestampDigits = 19
)

// Domain-separation prefixes of the pinned client contract.
const (
	switchGrantSignedPrefix   = "switch-grant\x00"
	switchGrantVerifierPrefix = "switch-grant-verifier\x00"
)

// switchGrantEntry is one stored verifier: the registration that accepted it
// and its expiry.
type switchGrantEntry struct {
	guid      string
	expiresAt time.Time
}

// switchGrantCache is the bounded, mutex-protected verifier store. Entries
// expire after lifetime and are purged on every access, so the map never grows
// past capacity even under a flood of registrations.
type switchGrantCache struct {
	mu       sync.Mutex
	entries  map[string]switchGrantEntry
	capacity int
	lifetime time.Duration
}

func newSwitchGrantCache(capacity int, lifetime time.Duration) *switchGrantCache {
	return &switchGrantCache{
		entries:  make(map[string]switchGrantEntry),
		capacity: capacity,
		lifetime: lifetime,
	}
}

// register stores verifier for guid until lifetime from now. Expired entries
// are purged first; when the store is still full the entry closest to expiry
// is evicted so a new grant is never silently lost.
func (s *switchGrantCache) register(verifier, guid string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLocked(now)
	if s.capacity > 0 && len(s.entries) >= s.capacity {
		s.evictSoonestLocked()
	}
	s.entries[verifier] = switchGrantEntry{guid: guid, expiresAt: now.Add(s.lifetime)}
}

// lookup returns the registration guid of a live verifier.
func (s *switchGrantCache) lookup(verifier string, now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLocked(now)
	entry, ok := s.entries[verifier]
	if !ok || !now.Before(entry.expiresAt) {
		return "", false
	}
	return entry.guid, true
}

// size reports the stored entries; tests use it to prove the cap.
func (s *switchGrantCache) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

func (s *switchGrantCache) purgeExpiredLocked(now time.Time) {
	for verifier, entry := range s.entries {
		if !now.Before(entry.expiresAt) {
			delete(s.entries, verifier)
		}
	}
}

func (s *switchGrantCache) evictSoonestLocked() {
	var soonestKey string
	var soonest time.Time
	for verifier, entry := range s.entries {
		if soonestKey == "" || entry.expiresAt.Before(soonest) {
			soonestKey, soonest = verifier, entry.expiresAt
		}
	}
	if soonestKey != "" {
		delete(s.entries, soonestKey)
	}
}

// Process-wide state. Tests replace it to control the clock, the store and the
// HBBS point-read.
var (
	switchGrants = newSwitchGrantCache(switchGrantStoreCapacity, switchGrantLifetime)
	switchNow    = time.Now
	switchLookup = func() PeerClaimLookup {
		return ServerCmdRegistrationSource{Cmd: &ServerCmdService{}}
	}
)

// SwitchGrantResult is the answer of one registration in the stock client
// contract. Accepted is the success answer; a non-nil ServerTime means the
// timestamp was outside the window and the client retries once with it.
type SwitchGrantResult struct {
	Accepted   bool
	ServerTime *int64
}

// SwitchCodeVerifier derives the stored verifier from a presented switch code:
// standard base64 of SHA-256("switch-grant-verifier\0" + switch_code).
func switchCodeVerifier(switchCode string) string {
	sum := sha256.Sum256([]byte(switchGrantVerifierPrefix + switchCode))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// switchGrantAuthorized reports whether switchCode matches a live verifier.
func switchGrantAuthorized(switchCode string, now time.Time) bool {
	if switchCode == "" {
		return false
	}
	_, ok := switchGrants.lookup(switchCodeVerifier(switchCode), now)
	return ok
}

// RegisterSwitchGrant validates one stock switch-grant registration and, on
// success, stores its verifier for admission.
//
// The signature is the Ed25519 signature of the UTF-8 message
// "switch-grant\0"+id+"\0"+verifier+"\0"+timestamp with the device key whose
// public half HBBS registered for id. An unknown id, unusable key, bad
// signature or malformed field answers accepted false; a valid request whose
// timestamp is outside the 300 s window answers accepted false with the server
// time. Values are never logged.
func RegisterSwitchGrant(id, verifier, timestamp, signature string) SwitchGrantResult {
	now := switchNow()
	if err := ruleServerPeerID(id); err != nil {
		return SwitchGrantResult{}
	}
	verifierBytes, ok := decodeStandardBase64(verifier, switchGrantVerifierBytes)
	if !ok {
		return SwitchGrantResult{}
	}
	seconds, ok := parseSwitchGrantTimestamp(timestamp)
	if !ok {
		return SwitchGrantResult{}
	}
	signatureBytes, ok := decodeStandardBase64(signature, switchGrantSignatureBytes)
	if !ok {
		return SwitchGrantResult{}
	}

	lookup := switchLookup()
	if lookup == nil {
		return SwitchGrantResult{}
	}
	registration, err := lookup.GetRegistrationById(id)
	if err != nil || registration == nil || registration.Id != id {
		return SwitchGrantResult{}
	}
	publicKey, ok := decodeRegistrationPublicKey(registration.Pk)
	if !ok {
		return SwitchGrantResult{}
	}
	signed := switchGrantSignedPrefix + id + "\x00" + verifier + "\x00" + timestamp
	if !ed25519.Verify(publicKey, []byte(signed), signatureBytes) {
		return SwitchGrantResult{}
	}
	if delta := now.Unix() - seconds; delta > switchGrantClockSkewSeconds || delta < -switchGrantClockSkewSeconds {
		serverTime := now.Unix()
		return SwitchGrantResult{ServerTime: &serverTime}
	}
	switchGrants.register(base64.StdEncoding.EncodeToString(verifierBytes), registration.Guid, now)
	return SwitchGrantResult{Accepted: true}
}

// decodeStandardBase64 accepts one standard padded base64 value of exactly
// want decoded bytes. The alphabet is checked before decoding because
// encoding/base64 silently ignores CR/LF, which a strict wire field must not
// accept.
func decodeStandardBase64(value string, want int) ([]byte, bool) {
	if value == "" || len(value)%4 != 0 {
		return nil, false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		switch {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '+', b == '/':
		case b == '=':
			// Padding may only close the value.
			if i < len(value)-2 {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(decoded) != want {
		return nil, false
	}
	return decoded, true
}

// parseSwitchGrantTimestamp accepts a bounded nonnegative decimal Unix-second
// string.
func parseSwitchGrantTimestamp(value string) (int64, bool) {
	if len(value) == 0 || len(value) > maxSwitchGrantTimestampDigits || !isASCIIDigits(value) {
		return 0, false
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds < 0 {
		return 0, false
	}
	return seconds, true
}

// decodeRegistrationPublicKey decodes the peer-get public key: exactly 32
// bytes as lower-case hex.
func decodeRegistrationPublicKey(hexKey string) (ed25519.PublicKey, bool) {
	if len(hexKey) != 2*ed25519.PublicKeySize || !isLowerHex(hexKey) {
		return nil, false
	}
	raw, err := hex.DecodeString(hexKey)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, false
	}
	return ed25519.PublicKey(raw), true
}

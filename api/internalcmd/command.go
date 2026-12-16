package internalcmd

import "strings"

// Internal command grammar for the loopback-only policy channel between HBBS
// and the API. It mirrors the strictness of the HBBS/HBBR control ports in
// api/service/serverCmd.go and server/src/command_line.rs:
//
//	line     := peer-policy SP guid SP uuid    ; at most 1024 bytes
//	guid     := 32 * lower-hex
//	uuid     := "-" / 1*128 lower-hex
//
// Tokens are separated by exactly one ASCII space and no control character is
// accepted within the line. Framing (one optional trailing '\n' or a
// half-close) is handled in server.go before this grammar is applied. A
// recognized peer-policy command with malformed identifiers is answered with
// ERROR so HBBS fails closed; an unknown command gets an empty response,
// exactly like the HBBS command port. "-" denotes an empty UUID because an
// empty token cannot be represented in a space-separated line.
const (
	// MaxRequestBytes bounds one request line read from a connection; it is
	// the same 1024-byte read the HBBS/HBBR command ports use.
	MaxRequestBytes = 1024
	// peerPolicyCommand is the only accepted command word.
	peerPolicyCommand = "peer-policy"
	// peerGuidHexChars is the fixed GUID length: 16 bytes as lower-case hex.
	peerGuidHexChars = 32
	// maxPeerUuidHexChars bounds the UUID argument: 64 bytes as lower-case hex.
	maxPeerUuidHexChars = 128
)

// PeerPolicy is one parsed peer-policy request. Uuid is the empty string when
// the request carried "-".
type PeerPolicy struct {
	Guid string
	Uuid string
}

// ParsePeerPolicy parses exactly "peer-policy <guid> <uuid>". It accepts only
// lower-case hexadecimal GUID and UUID values, exactly one ASCII space between
// tokens, and no control characters. Anything else is rejected so the caller
// can answer with an empty response.
func ParsePeerPolicy(line string) (PeerPolicy, bool) {
	if len(line) == 0 || len(line) > MaxRequestBytes {
		return PeerPolicy{}, false
	}
	for i := 0; i < len(line); i++ {
		if line[i] < 0x20 || line[i] == 0x7f {
			return PeerPolicy{}, false
		}
	}
	tokens := strings.Split(line, " ")
	if len(tokens) != 3 || tokens[0] != peerPolicyCommand {
		return PeerPolicy{}, false
	}
	if len(tokens[1]) != peerGuidHexChars || !isLowerHex(tokens[1]) {
		return PeerPolicy{}, false
	}
	uuid := tokens[2]
	if uuid == "-" {
		uuid = ""
	} else if len(uuid) == 0 || len(uuid) > maxPeerUuidHexChars || !isLowerHex(uuid) {
		return PeerPolicy{}, false
	}
	return PeerPolicy{Guid: tokens[1], Uuid: uuid}, true
}

// isPeerPolicyCommand reports whether line starts with the peer-policy
// command word, separated by a space or ending the line. Such a request is
// recognized and must be well formed; anything else is an unknown command.
func isPeerPolicyCommand(line string) bool {
	command, _, _ := strings.Cut(line, " ")
	return command == peerPolicyCommand
}

// isLowerHex accepts only 0-9 and a-f. An empty value is vacuously accepted;
// callers check the length first.
func isLowerHex(value string) bool {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') {
			continue
		}
		return false
	}
	return true
}

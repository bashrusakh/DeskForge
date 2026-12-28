package internalcmd

import (
	"strconv"
	"strings"

	"rustdesk-server/api/model"
)

// Internal command grammar for the loopback-only policy channel between HBBS
// and the API. It mirrors the strictness of the HBBS/HBBR control ports in
// api/service/serverCmd.go and server/src/command_line.rs:
//
//	line       := peer-policy SP guid SP uuid    ; at most 1024 bytes
//	           /  admission SP guid SP operator-id SP route SP token SP switch-code
//	           /  deploy-policy SP peer-id SP uuid-hex SP pk-hex
//	           /  deploy-consume SP "1" SP peer-id SP uuid-hex SP pk-hex
//	guid       := 32 * lower-hex
//	uuid       := "-" / 1*128 lower-hex
//	operator-id := 1*10 decimal 0..4294967295
//	route      := "punch" / "relay" / "local" / "switch"
//	token      := "-" / 1*256 printable-ASCII-non-space
//	switch-code := "-" / 1*128 base64-char
//	base64-char := "A".."Z" / "a".."z" / "0".."9" / "+" / "/" / "="
//	peer-id    := 1*128 ( A-Z / a-z / 0-9 / "." / "_" / "-" )
//	uuid-hex   := "-" / 1*128 lower-hex (an even number of characters)
//	pk-hex     := 64 * lower-hex
//
// Tokens are separated by exactly one ASCII space and no control character is
// accepted within the line. Framing (one optional trailing '\n' or a
// half-close) is handled in server.go before this grammar is applied. A
// recognized policy command with malformed identifiers is answered with
// ERROR so HBBS fails closed; an unknown command gets an empty response,
// exactly like the HBBS command port. "-" denotes an empty UUID, token or
// switch code because an empty token cannot be represented in a
// space-separated line.
const (
	// MaxRequestBytes bounds one request line read from a connection; it is
	// the same 1024-byte read the HBBS/HBBR command ports use.
	MaxRequestBytes = 1024
	// peerPolicyCommand is the continuity command word.
	peerPolicyCommand = "peer-policy"
	// admissionCommand is the admission command word.
	admissionCommand = "admission"
	// deployPolicyCommand is the registration deployment command word.
	deployPolicyCommand = "deploy-policy"
	// deployConsumeCommand is the receipt-granting deployment consume command
	// word.
	deployConsumeCommand = "deploy-consume"
	// guidHexChars is the fixed GUID length: 16 bytes as lower-case hex.
	guidHexChars = 32
	// maxPeerUuidHexChars bounds the UUID argument: 64 bytes as lower-case hex.
	maxPeerUuidHexChars = 128
	// maxAdmissionTokenBytes bounds the session token argument.
	maxAdmissionTokenBytes = 256
	// maxAdmissionSwitchCodeBytes bounds the switch code argument.
	maxAdmissionSwitchCodeBytes = 128
	// maxPeerIdBytes bounds the peer id argument; it matches the HBBS peer id
	// bound.
	maxPeerIdBytes = 128
	// deployPkHexChars is one Ed25519 public key as lower-case hex.
	deployPkHexChars = 64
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
	if len(tokens[1]) != guidHexChars || !isLowerHex(tokens[1]) {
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

// Admission is one parsed admission request. It deliberately carries neither
// the session token nor the switch code: ParseAdmission returns both beside
// it, so no formatting of the parsed request can ever disclose them - not even
// fmt's erroring forms, which bypass a type's formatting methods.
type Admission struct {
	Guid       string
	OperatorId uint
	Route      model.AccessRoute
}

// ParseAdmission parses exactly
// "admission <guid> <operator-id> <route> <token> <switch-code>". It accepts a
// 32-character lower-case hexadecimal GUID, a decimal operator id in the
// uint32 range, one of the four reserved route names, either "-" or 1..256
// printable ASCII non-space token characters, and either "-" or 1..128
// standard-base64 switch-code characters. Exactly one ASCII space separates
// tokens and no control character is accepted.
//
// The presented session token and switch code are returned separately (empty
// for "-") and are the only secret-bearing values in the request: callers must
// pass them to the admission handler and never log or echo them. A rejected
// line returns no error carrying any input, so a malformed value is never
// echoed.
func ParseAdmission(line string) (request Admission, token, switchCode string, ok bool) {
	if len(line) == 0 || len(line) > MaxRequestBytes {
		return Admission{}, "", "", false
	}
	for i := 0; i < len(line); i++ {
		if line[i] < 0x20 || line[i] == 0x7f {
			return Admission{}, "", "", false
		}
	}
	tokens := strings.Split(line, " ")
	if len(tokens) != 6 || tokens[0] != admissionCommand {
		return Admission{}, "", "", false
	}
	guid := tokens[1]
	if len(guid) != guidHexChars || !isLowerHex(guid) {
		return Admission{}, "", "", false
	}
	if !isDecimal(tokens[2]) {
		return Admission{}, "", "", false
	}
	operatorId, err := strconv.ParseUint(tokens[2], 10, 32)
	if err != nil {
		return Admission{}, "", "", false
	}
	route := model.AccessRoute(tokens[3])
	switch route {
	case model.AccessRoutePunch, model.AccessRouteRelay, model.AccessRouteLocal, model.AccessRouteSwitch:
	default:
		return Admission{}, "", "", false
	}
	token = tokens[4]
	if token == "-" {
		token = ""
	} else if !validAdmissionToken(token) {
		return Admission{}, "", "", false
	}
	switchCode = tokens[5]
	if switchCode == "-" {
		switchCode = ""
	} else if !validSwitchCode(switchCode) {
		return Admission{}, "", "", false
	}
	return Admission{Guid: guid, OperatorId: uint(operatorId), Route: route}, token, switchCode, true
}

// isAdmissionCommand reports whether line starts with the admission command
// word, separated by a space or ending the line. Such a request is recognized
// and must be well formed; anything else is an unknown command.
func isAdmissionCommand(line string) bool {
	command, _, _ := strings.Cut(line, " ")
	return command == admissionCommand
}

// DeployPolicy is one parsed deploy-policy request. UuidHex is the empty string
// when the request carried "-".
type DeployPolicy struct {
	Id      string
	UuidHex string
	PkHex   string
}

// DeployConsume is one parsed deploy-consume v1 request. UuidHex is the empty
// string when the request carried "-".
type DeployConsume struct {
	Id      string
	UuidHex string
	PkHex   string
}

// ParseDeployPolicy parses exactly "deploy-policy <peer-id> <uuid-hex> <pk-hex>".
// The peer id uses the HBBS peer-id grammar, the UUID is either "-" or 1..128
// lower-case hex characters and the public key is exactly 64 lower-case hex
// characters. Exactly one ASCII space separates tokens and no control character
// is accepted.
func ParseDeployPolicy(line string) (DeployPolicy, bool) {
	tokens, ok := splitDeployLine(line, 4)
	if !ok || tokens[0] != deployPolicyCommand {
		return DeployPolicy{}, false
	}
	request, ok := parseDeployTuple(tokens[1], tokens[2], tokens[3])
	if !ok {
		return DeployPolicy{}, false
	}
	return request, true
}

// ParseDeployConsume parses exactly
// "deploy-consume 1 <peer-id> <uuid-hex> <pk-hex>". The version token must be
// exactly "1"; the peer id, UUID and public key use the deploy-policy grammar.
func ParseDeployConsume(line string) (DeployConsume, bool) {
	tokens, ok := splitDeployLine(line, 5)
	if !ok || tokens[0] != deployConsumeCommand || tokens[1] != "1" {
		return DeployConsume{}, false
	}
	request, ok := parseDeployTuple(tokens[2], tokens[3], tokens[4])
	if !ok {
		return DeployConsume{}, false
	}
	return DeployConsume{Id: request.Id, UuidHex: request.UuidHex, PkHex: request.PkHex}, true
}

// splitDeployLine applies the shared framing and token split of the deploy
// commands.
func splitDeployLine(line string, tokenCount int) ([]string, bool) {
	if len(line) == 0 || len(line) > MaxRequestBytes {
		return nil, false
	}
	for i := 0; i < len(line); i++ {
		if line[i] < 0x20 || line[i] == 0x7f {
			return nil, false
		}
	}
	tokens := strings.Split(line, " ")
	if len(tokens) != tokenCount {
		return nil, false
	}
	return tokens, true
}

func parseDeployTuple(idToken, uuidToken, pkToken string) (DeployPolicy, bool) {
	id := idToken
	if len(id) == 0 || len(id) > maxPeerIdBytes || !validPeerId(id) {
		return DeployPolicy{}, false
	}
	uuid := uuidToken
	if uuid == "-" {
		uuid = ""
	} else if len(uuid) == 0 || len(uuid) > maxPeerUuidHexChars || len(uuid)%2 != 0 || !isLowerHex(uuid) {
		return DeployPolicy{}, false
	}
	pk := pkToken
	if len(pk) != deployPkHexChars || !isLowerHex(pk) {
		return DeployPolicy{}, false
	}
	return DeployPolicy{Id: id, UuidHex: uuid, PkHex: pk}, true
}

// isDeployPolicyCommand reports whether line starts with the deploy-policy
// command word, separated by a space or ending the line. Such a request is
// recognized and must be well formed; anything else is an unknown command.
func isDeployPolicyCommand(line string) bool {
	command, _, _ := strings.Cut(line, " ")
	return command == deployPolicyCommand
}

// isDeployConsumeCommand reports whether line starts with the deploy-consume
// command word, separated by a space or ending the line.
func isDeployConsumeCommand(line string) bool {
	command, _, _ := strings.Cut(line, " ")
	return command == deployConsumeCommand
}

// validPeerId accepts the peer-id grammar shared with the HBBS command port:
// ASCII letters, digits, ".", "_" and "-". An empty value is vacuously accepted;
// callers check the length first.
func validPeerId(value string) bool {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// isDecimal accepts only a non-empty run of ASCII digits, so no sign, prefix
// or separator reaches the numeric parse.
func isDecimal(value string) bool {
	if len(value) == 0 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

// validAdmissionToken accepts 1..256 printable ASCII non-space characters.
// Control characters are already rejected for the whole line; this also
// rejects space and non-ASCII bytes.
func validAdmissionToken(token string) bool {
	if len(token) == 0 || len(token) > maxAdmissionTokenBytes {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] > '~' {
			return false
		}
	}
	return true
}

// validSwitchCode accepts 1..128 characters of the standard base64 alphabet
// (including padding). The code stays opaque here: it is only hashed for the
// verifier lookup, never decoded or logged.
func validSwitchCode(code string) bool {
	if len(code) == 0 || len(code) > maxAdmissionSwitchCodeBytes {
		return false
	}
	for i := 0; i < len(code); i++ {
		b := code[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') ||
			(b >= '0' && b <= '9') || b == '+' || b == '/' || b == '=' {
			continue
		}
		return false
	}
	return true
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

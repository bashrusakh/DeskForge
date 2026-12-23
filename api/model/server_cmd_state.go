package model

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"

	"gorm.io/gorm"
)

const ServerCmdStateIdentityKeyUniqueIndex = "idx_server_cmd_states_identity_key"

// ServerCmdState — персистентное состояние server-команд.
// SendCmd по сокету только проксирует команду в hbbs/hbbr и НИЧЕГО не хранит,
// поэтому RELAY_SERVERS / ALWAYS_USE_RELAY / MUST_LOGIN / blocklist, выставленные
// через админку, терялись при рестарте контейнера (откатывались к env/файлам).
// Здесь храним применённые set-команды и реаплеим их на старте.
//
// Семантика хранения:
//   - replace-команды (rs/aur/ml и произвольные с option) — одна строка на
//     (target, cmd), последнее значение побеждает;
//   - blocklist/blacklist — canonical add rows, one per active entry;
//     removing a subset or all removes the corresponding replay entries.
type ServerCmdState struct {
	IdModel
	Target      string  `json:"target" gorm:"size:16;index:idx_target_cmd;default:'';not null;"`
	Cmd         string  `json:"cmd" gorm:"size:64;index:idx_target_cmd;default:'';not null;"`
	Option      string  `json:"option" gorm:"type:text;"`
	IdentityKey *string `json:"-" gorm:"size:64;uniqueIndex:idx_server_cmd_states_identity_key"`
	TimeModel
}

// RelayListCommand matches the case-sensitive relay list commands accepted by
// hbbr. The short aliases are not case-folded: Ba/Br own blocklist while
// ba/br own blacklist.
func RelayListCommand(cmd string) (list string, add bool, ok bool) {
	switch cmd {
	case "blocklist-add", "Ba":
		return "blocklist", true, true
	case "blocklist-remove", "Br":
		return "blocklist", false, true
	case "blacklist-add", "ba":
		return "blacklist", true, true
	case "blacklist-remove", "br":
		return "blacklist", false, true
	default:
		return "", false, false
	}
}

// ServerCmdStateIdentityKey returns the SHA-256 hex identity of one persisted
// command row. Relay list adds/removes include the canonical list, direction
// and exact argument; generic add/remove commands keep the exact command case
// and argument; replace commands are unique per target and canonical command
// and ignore the argument so the last value wins.
func ServerCmdStateIdentityKey(target, cmd, option string) string {
	parts := []string{"v1", target}
	if target == ServerCmdTargetRelayServer {
		if list, add, ok := RelayListCommand(cmd); ok {
			direction := "remove"
			if add {
				direction = "add"
			}
			return hashServerCmdIdentity(append(parts, "relay-list", list, direction, option)...)
		}
	}
	if strings.HasSuffix(cmd, "-add") || strings.HasSuffix(cmd, "-remove") {
		return hashServerCmdIdentity(append(parts, "entry", cmd, option)...)
	}
	if target == ServerCmdTargetIdServer && (cmd == "rs" || cmd == "relay-servers") {
		cmd = "rs"
	}
	return hashServerCmdIdentity(append(parts, "replace", cmd)...)
}

func hashServerCmdIdentity(parts ...string) string {
	digest := sha256.New()
	var length [8]byte
	for _, part := range parts {
		binary.LittleEndian.PutUint64(length[:], uint64(len(part)))
		digest.Write(length[:])
		digest.Write([]byte(part))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (s *ServerCmdState) BeforeSave(tx *gorm.DB) error {
	key := ServerCmdStateIdentityKey(s.Target, s.Cmd, s.Option)
	s.IdentityKey = &key
	return nil
}

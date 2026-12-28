package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ServerCmdService struct{}

func (is *ServerCmdService) ListChecked(page, pageSize uint) (*model.ServerCmdList, error) {
	res := &model.ServerCmdList{ServerCmds: []*model.ServerCmd{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.ServerCmd{})
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.ServerCmds).Error; err != nil {
		return res, err
	}
	return res, nil
}

// Info
func (is *ServerCmdService) Info(id uint) *model.ServerCmd {
	u := &model.ServerCmd{}
	DB.Where("id = ?", id).First(u)
	return u
}

// Delete
func (is *ServerCmdService) Delete(u *model.ServerCmd) error {
	return DB.Delete(u).Error
}

// Create
func (is *ServerCmdService) Create(u *model.ServerCmd) error {
	res := DB.Create(u).Error
	return res
}

// PersistCommand records a validated command so it can be replayed after a
// restart. See PersistCmd for the state-machine semantics.
func (is *ServerCmdService) PersistCommand(command ServerCommand) error {
	if err := command.validate(); err != nil {
		return err
	}
	return is.PersistCmd(command.Target(), command.Cmd(), command.Option())
}

// persistCmd сохраняет применённую set-команду для последующего реаплея на старте.
// Пустой option — это read-команда (h/u/get-варианты), её не
// храним. Семантика:
//   - `<x>-remove`: удаляем соответствующую сохранённую `<x>-add` с тем же option;
//   - `<x>-add`: добавляем (без дублей);
//   - остальное (rs/aur/ml/произвольное): replace по (target, cmd).
const serverCmdStateChunkSize = 500

func (is *ServerCmdService) PersistCmd(target, cmd, option string) error {
	if cmd == "" || option == "" {
		return nil
	}
	if target == model.ServerCmdTargetIdServer && (cmd == "rs" || cmd == "relay-servers") {
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := deleteReplacedServerCmdStates(tx, target, cmd, option); err != nil {
				return err
			}
			return tx.Clauses(serverCmdStateReplaceUpsert()).
				Create(&model.ServerCmdState{Target: target, Cmd: "rs", Option: option}).Error
		})
	}
	if target == model.ServerCmdTargetRelayServer {
		if list, add, ok := model.RelayListCommand(cmd); ok {
			return persistRelayList(target, list, add, option)
		}
	}
	switch {
	case strings.HasSuffix(cmd, "-remove"):
		base := strings.TrimSuffix(cmd, "-remove")
		return DB.Where("target = ? AND cmd = ? AND option = ?", target, base+"-add", option).
			Delete(&model.ServerCmdState{}).Error
	case strings.HasSuffix(cmd, "-add"):
		identity := model.ServerCmdStateIdentityKey(target, cmd, option)
		legacy, err := matchingLegacyServerCmdStateIDs(DB, target, identity)
		if err != nil {
			return err
		}
		if len(legacy) > 0 {
			return nil
		}
		return DB.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "identity_key"}},
			DoNothing: true,
		}).Create(&model.ServerCmdState{Target: target, Cmd: cmd, Option: option}).Error
	default:
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := deleteReplacedServerCmdStates(tx, target, cmd, option); err != nil {
				return err
			}
			return tx.Clauses(serverCmdStateReplaceUpsert()).
				Create(&model.ServerCmdState{Target: target, Cmd: cmd, Option: option}).Error
		})
	}
}

func serverCmdStateReplaceUpsert() clause.OnConflict {
	return clause.OnConflict{
		Columns:   []clause.Column{{Name: "identity_key"}},
		DoUpdates: clause.AssignmentColumns([]string{"cmd", "option", "updated_at"}),
	}
}

// deleteReplacedServerCmdStates removes prior rows for the same canonical
// replace identity. The identity key is exact-case on every engine, unlike a
// SQL cmd equality that MySQL's common *_ci collations can widen; legacy rows
// whose key predates the backfill are matched in Go.
func deleteReplacedServerCmdStates(tx *gorm.DB, target, cmd, option string) error {
	identity := model.ServerCmdStateIdentityKey(target, cmd, option)
	if err := tx.Where("identity_key = ?", identity).Delete(&model.ServerCmdState{}).Error; err != nil {
		return err
	}
	ids, err := matchingLegacyServerCmdStateIDs(tx, target, identity)
	if err != nil {
		return err
	}
	return deleteServerCmdStateIDs(tx, ids)
}

// matchingLegacyServerCmdStateIDs finds pre-backfill rows by exact-case Go
// classification; SQL cmd equality cannot distinguish case on MySQL collations.
func matchingLegacyServerCmdStateIDs(db *gorm.DB, target, identity string) ([]uint, error) {
	var legacy []model.ServerCmdState
	if err := db.Select("id", "target", "cmd", "option").
		Where("target = ? AND identity_key IS NULL", target).Find(&legacy).Error; err != nil {
		return nil, err
	}
	var ids []uint
	for _, row := range legacy {
		if model.ServerCmdStateIdentityKey(row.Target, row.Cmd, row.Option) == identity {
			ids = append(ids, row.Id)
		}
	}
	return ids, nil
}

func deleteServerCmdStateIDs(tx *gorm.DB, ids []uint) error {
	for start := 0; start < len(ids); start += serverCmdStateChunkSize {
		end := min(start+serverCmdStateChunkSize, len(ids))
		if err := tx.Where("id IN ?", ids[start:end]).Delete(&model.ServerCmdState{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// hbbr uses cmd.trim().split(' ') and reads only the first argument.
func relayListArgument(option string) string {
	// Trim the complete wire command, not the argument in isolation:
	// an additional leading ASCII space is an empty first argument in hbbr.
	parts := strings.SplitN(strings.TrimSpace("cmd "+option), " ", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// normalizeRelayListIP mirrors hbb_common::try_into_v4 for relay policy keys.
// Check mapped addresses before IsLoopback: netip.IsLoopback unmaps them,
// whereas Rust's Ipv6Addr::is_loopback does not.
func normalizeRelayListIP(value string) string {
	addr, err := netip.ParseAddr(value)
	if err != nil || addr.Zone() != "" {
		return value
	}
	if addr.Is4In6() {
		return addr.Unmap().String()
	}
	if addr.Is4() || addr.IsLoopback() {
		return addr.String()
	}
	raw := addr.As16()
	for _, b := range raw[:12] {
		if b != 0 {
			return addr.String()
		}
	}
	return netip.AddrFrom4([4]byte{raw[12], raw[13], raw[14], raw[15]}).String()
}

func persistRelayList(target, list string, add bool, option string) error {
	option = relayListArgument(option)
	if option == "" {
		return nil
	}
	commands := []string{list + "-add", list + "-remove", "Ba", "Br"}
	if list == "blacklist" {
		commands = []string{list + "-add", list + "-remove", "ba", "br"}
	}
	canonicalAdd := list + "-add"
	return DB.Transaction(func(tx *gorm.DB) error {
		var rows []model.ServerCmdState
		if err := tx.Where("target = ? AND cmd IN ?", target, commands).Order("id asc").Find(&rows).Error; err != nil {
			return err
		}
		// Reconstruct legacy packed/aliased rows in replay order, then apply
		// the successful mutation. SQL collations can match Ba/Br and ba/br
		// case-insensitively, so classification stays exact-case in Go.
		active := make(map[string]bool)
		apply := func(insert bool, arg string) {
			if !insert && arg == "all" {
				clear(active)
				return
			}
			for _, ip := range strings.Split(arg, "|") {
				if ip == "" {
					continue
				}
				ip = normalizeRelayListIP(ip)
				if insert {
					active[ip] = true
				} else {
					delete(active, ip)
				}
			}
		}
		owned := make([]model.ServerCmdState, 0, len(rows))
		for _, row := range rows {
			rowList, insert, ok := model.RelayListCommand(row.Cmd)
			if !ok || rowList != list {
				continue
			}
			owned = append(owned, row)
			apply(insert, relayListArgument(row.Option))
		}
		apply(add, option)

		kept := make(map[string]bool)
		staleIDs := make([]uint, 0)
		for _, row := range owned {
			canonicalOption := relayListArgument(row.Option)
			canonical := row.Cmd == canonicalAdd &&
				canonicalOption != "" &&
				canonicalOption == row.Option &&
				normalizeRelayListIP(canonicalOption) == canonicalOption
			if canonical && active[row.Option] && !kept[row.Option] {
				kept[row.Option] = true
				continue
			}
			staleIDs = append(staleIDs, row.Id)
		}
		if err := deleteServerCmdStateIDs(tx, staleIDs); err != nil {
			return err
		}
		creates := make([]string, 0, len(active)-len(kept))
		for ip := range active {
			if !kept[ip] {
				creates = append(creates, ip)
			}
		}
		sort.Strings(creates)
		for start := 0; start < len(creates); start += serverCmdStateChunkSize {
			end := min(start+serverCmdStateChunkSize, len(creates))
			batch := make([]model.ServerCmdState, 0, end-start)
			for _, ip := range creates[start:end] {
				batch = append(batch, model.ServerCmdState{Target: target, Cmd: canonicalAdd, Option: ip})
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "identity_key"}},
				DoNothing: true,
			}).Create(&batch).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// AllCmdStates returns all persisted states in application order for replay
// and reports database failures.
func (is *ServerCmdService) AllCmdStates() ([]*model.ServerCmdState, error) {
	var states []*model.ServerCmdState
	if err := DB.Order("id asc").Find(&states).Error; err != nil {
		return nil, err
	}
	return states, nil
}

const (
	serverCommandTimeout   = 2 * time.Second
	maxCommandResponseSize = 1 << 20 // 1 MiB
)

// Local hbbs/hbbr control-command grammar. Keep in sync with
// server/src/command_line.rs, which parses the same lines in both daemons.
//
// A command line is at most 1024 UTF-8 bytes and is read once from a loopback
// TCP connection:
//
//	line     := command [ SP argument { SP argument } ]
//	command  := 1*( ALPHA / DIGIT / "-" )            ; at most 64 bytes
//	argument := token
//	token    := 1*( printable, non-space character ) ; no control characters
//
// Tokens are separated by exactly one ASCII space. The daemons ignore leading
// and trailing ASCII whitespace, but this boundary rejects any leading,
// trailing or non-space whitespace. Values:
//
//	IP        IPv4 or IPv6 address
//	IP-list   IP entries joined by "|"
//	index     decimal digits, at most 10000000
//	peer-id   1..128 characters from A-Z a-z 0-9 . _ -
//	guid      exactly 32 hexadecimal characters (16 bytes)
//	status    0 (enabled) or 1 (disabled)
//	offset    decimal digits, at most 1000000000
//	limit     decimal digits, 1..500
//	host-list comma-separated entries, each 1..253 characters from
//	          A-Z a-z 0-9 . _ : - [ ]
//	rate      non-negative decimal, at most 16 characters and 1000000 Mb/s
//	seconds   decimal digits, at most 1000000
//	Y/N       Y or N, case-insensitive
//	relay-uuid 1..64 printable non-space ASCII characters
//	subject-id decimal digits, at most 4294967295
//	relay-class free or pro
//	relay-scope "-" or 1..64 characters from A-Z a-z 0-9 . _ : -
//	channels  "-" or decimal digits, 1..1000000
//	bandwidth "-" or decimal digits, 1..1000000000 (kbit/s)
//
// hbbs (ID server): h | peer-counts | metrics | limits|l |
// peer-get id <peer-id> | peer-get guid <guid> |
// peer-list|peer-list-lean <offset> <limit> |
// peer-status <guid> <status> | peer-delete <guid> |
// peer-deploy-receipt 1 <guid> |
// relay-servers|rs [host-list] | ip-blocker|ib [index|IP] [-] |
// ip-changes|ic [index|peer-id] [-] | always-use-relay|aur [Y|N] |
// must-login|ml [Y|N] | test-geo|tg IP [IP]
//
// hbbr (relay server): h | metrics | limits|l | usage|u |
// blacklist-add|ba [IP-list] |
// blacklist-remove|br [all|IP-list] | blacklist|b [IP] |
// blocklist-add|Ba [IP-list] | blocklist-remove|Br [all|IP-list] |
// blocklist|B [IP] | downgrade-threshold|dt [rate] |
// downgrade-start-check|t [seconds] | limit-speed|ls [rate] |
// total-bandwidth|tb [rate] | single-bandwidth|sb [rate] |
// relay-grant <relay-uuid> <guid> <subject-id>
//
//	[<relay-class> <relay-scope> <channels> <bandwidth>]
//
// relay-grant is the internal HBBS-to-HBBR authorization push. Its grammar is
// mirrored here (relayGrantCommandRule) for parity and tests, but it is
// deliberately absent from the admin-sendable command catalog and rejected
// explicitly: only HBBS may authorize a relay pair, so the admin sendCmd
// surface must never be able to inject or extend a grant.
//
// Response ids are not command arguments: HBBS registration accepts arbitrary
// UTF-8, so peer-get/peer-list answers validate stored ids with
// ruleStoredPeerID (any non-empty UTF-8, at most 128 bytes).
const (
	maxServerCommandLineBytes   = 1024
	maxServerCommandNameBytes   = 64
	maxServerPeerIDBytes        = 128
	maxServerHostBytes          = 253
	maxServerIndex              = 10_000_000
	maxServerPeerListOffset     = 1_000_000_000
	maxServerPeerListLimit      = 500
	maxServerRate               = 1_000_000.0
	maxServerSeconds            = 1_000_000
	maxServerIPBytes            = 64
	maxServerRateBytes          = 16
	maxServerRelayUUIDBytes     = 64
	maxServerRelayScopeBytes    = 64
	maxServerRelayChannels      = 1_000_000
	maxServerRelayBandwidthKbps = 1_000_000_000
)

var (
	// ErrInvalidServerCommandTarget rejects targets other than the two
	// known hbbs/hbbr control ports.
	ErrInvalidServerCommandTarget = errors.New("invalid server command target")
	// ErrInvalidServerCommand rejects an empty or unsafe command name.
	ErrInvalidServerCommand = errors.New("invalid server command")
	// ErrInvalidServerCommandArgument rejects an argument that does not
	// match the grammar or that would add tokens to a known command.
	ErrInvalidServerCommandArgument = errors.New("invalid server command argument")
	// ErrServerCommandTooLong rejects lines the daemons would truncate.
	ErrServerCommandTooLong = errors.New("server command line too long")
	// ErrServerCommandResponseTooLarge rejects responses over the transport
	// limit so callers can tell an oversized answer from a dial/read failure.
	ErrServerCommandResponseTooLarge = errors.New("server command response too large")
)

// ServerCommand is a validated, single-line command for one local hbbs/hbbr
// control socket. Its zero value is invalid: use a constructor or
// ParseServerCommand.
type ServerCommand struct {
	target string
	name   string
	arg    string
}

func (c ServerCommand) Target() string { return c.target }
func (c ServerCommand) Cmd() string    { return c.name }
func (c ServerCommand) Option() string { return c.arg }

// Wire returns the exact text sent to the daemon.
func (c ServerCommand) Wire() string {
	if c.arg == "" {
		return c.name
	}
	return c.name + " " + c.arg
}

func (c ServerCommand) validate() error {
	parsed, err := ParseServerCommand(c.target, c.name, c.arg)
	if err != nil {
		return err
	}
	if parsed != c {
		return ErrInvalidServerCommand
	}
	return nil
}

// PeerGetByIdCommand reads one HBBS registration by peer id.
func PeerGetByIdCommand(id string) (ServerCommand, error) {
	return ParseServerCommand(model.ServerCmdTargetIdServer, "peer-get", "id "+id)
}

// PeerGetByGuidCommand reads one HBBS registration by its 16-byte GUID in hex.
func PeerGetByGuidCommand(hex string) (ServerCommand, error) {
	return ParseServerCommand(model.ServerCmdTargetIdServer, "peer-get", "guid "+hex)
}

// PeerListCommand reads one bounded page of HBBS registrations ordered by GUID.
func PeerListCommand(offset, limit int) (ServerCommand, error) {
	return ParseServerCommand(
		model.ServerCmdTargetIdServer,
		"peer-list",
		strconv.Itoa(offset)+" "+strconv.Itoa(limit),
	)
}

// PeerListLeanCommand reads one bounded page of HBBS registrations ordered by
// GUID without the whole-table total and online count.
func PeerListLeanCommand(offset, limit int) (ServerCommand, error) {
	return ParseServerCommand(
		model.ServerCmdTargetIdServer,
		"peer-list-lean",
		strconv.Itoa(offset)+" "+strconv.Itoa(limit),
	)
}

// PeerStatusCommand sets one HBBS registration's status by GUID. disabled
// writes the disabled marker (1); false writes the enabled marker (0).
func PeerStatusCommand(guid string, disabled bool) (ServerCommand, error) {
	flag := "0"
	if disabled {
		flag = "1"
	}
	return ParseServerCommand(model.ServerCmdTargetIdServer, "peer-status", guid+" "+flag)
}

// PeerDeleteCommand removes one HBBS registration by GUID.
func PeerDeleteCommand(guid string) (ServerCommand, error) {
	return ParseServerCommand(model.ServerCmdTargetIdServer, "peer-delete", guid)
}

// PeerDeployReceiptCommand reads the stored v1 deployment receipt for one
// registration GUID.
func PeerDeployReceiptCommand(guid string) (ServerCommand, error) {
	return ParseServerCommand(model.ServerCmdTargetIdServer, "peer-deploy-receipt", "1 "+guid)
}

// IdHelpCommand lists the hbbs control commands.
func IdHelpCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetIdServer, name: "h"}
}

// MustLoginCommand reads the current hbbs MUST_LOGIN switch. The daemon
// answers "MUST_LOGIN: true" (Y: login required) or "MUST_LOGIN: false" (N:
// anonymous access stays allowed).
func MustLoginCommand() (ServerCommand, error) {
	return ParseServerCommand(model.ServerCmdTargetIdServer, "must-login", "")
}

// RelayConfigCommand reads the configured relay list and whether standalone
// deployment locks it.
func RelayConfigCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetIdServer, name: "rsc"}
}

// RelayHelpCommand lists the hbbr control commands.
func RelayHelpCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetRelayServer, name: "h"}
}

// RelayUsageCommand reports current relay connections.
func RelayUsageCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetRelayServer, name: "usage"}
}

// RelayLimitSpeedCommand reads the per-connection speed limit.
func RelayLimitSpeedCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetRelayServer, name: "limit-speed"}
}

// RelayTotalBandwidthCommand reads the total bandwidth limit.
func RelayTotalBandwidthCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetRelayServer, name: "total-bandwidth"}
}

// RelaySingleBandwidthCommand reads the single-connection bandwidth limit.
func RelaySingleBandwidthCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetRelayServer, name: "single-bandwidth"}
}

// ParseServerCommand validates cmd and option against the grammar for target.
// The command name is kept as supplied: the daemons accept both long names and
// short aliases, and replay persistence keys on the exact name.
func ParseServerCommand(target, cmd, option string) (ServerCommand, error) {
	if target != model.ServerCmdTargetIdServer && target != model.ServerCmdTargetRelayServer {
		return ServerCommand{}, fmt.Errorf("%w: %q", ErrInvalidServerCommandTarget, target)
	}
	name, err := validateServerCommandName(cmd)
	if err != nil {
		return ServerCommand{}, err
	}
	// relay-grant authorizes a relay pair and is pushed only by HBBS over the
	// loopback command port. HBBR must parse it, but the admin sendCmd surface
	// must not be able to inject one, so it is rejected here by name (before
	// any argument validation) for every target even though its grammar is
	// mirrored. Persisted rows from an older version are skipped on replay.
	if name == "relay-grant" {
		return ServerCommand{}, fmt.Errorf(
			"%w: relay-grant is internal to HBBS and is never sent through the admin command channel",
			ErrInvalidServerCommand,
		)
	}
	if err := validateServerCommandOption(option); err != nil {
		return ServerCommand{}, err
	}
	wireLen := len(name)
	if option != "" {
		wireLen += 1 + len(option)
	}
	if wireLen > maxServerCommandLineBytes {
		return ServerCommand{}, fmt.Errorf("%w: %d bytes", ErrServerCommandTooLong, wireLen)
	}
	if rule, known := serverCommandRules(target)[name]; known {
		if err := rule.validate(name, option); err != nil {
			return ServerCommand{}, err
		}
	}
	// Unknown commands are still forwarded: both daemons ignore them and
	// return an empty response, so rejecting them here would change the
	// existing admin behavior. The lexical checks above keep the line
	// single-command and bounded.
	return ServerCommand{target: target, name: name, arg: option}, nil
}

func validateServerCommandName(cmd string) (string, error) {
	if cmd == "" {
		return "", fmt.Errorf("%w: name is empty", ErrInvalidServerCommand)
	}
	if len(cmd) > maxServerCommandNameBytes {
		return "", fmt.Errorf(
			"%w: name exceeds %d bytes",
			ErrInvalidServerCommand,
			maxServerCommandNameBytes,
		)
	}
	for i := 0; i < len(cmd); i++ {
		b := cmd[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '-' {
			continue
		}
		return "", fmt.Errorf("%w: %q", ErrInvalidServerCommand, cmd)
	}
	return cmd, nil
}

// validateServerCommandOption enforces the shared lexical rules for every
// command, known or not: valid UTF-8, no control or non-space whitespace, no
// leading/trailing space and no empty token.
func validateServerCommandOption(option string) error {
	if option == "" {
		return nil
	}
	if !utf8.ValidString(option) {
		return fmt.Errorf("%w: option is not valid UTF-8", ErrInvalidServerCommandArgument)
	}
	if strings.TrimSpace(option) != option {
		return fmt.Errorf("%w: option has leading or trailing whitespace", ErrInvalidServerCommandArgument)
	}
	for _, r := range option {
		if unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ') {
			return fmt.Errorf("%w: option contains %q", ErrInvalidServerCommandArgument, r)
		}
	}
	for _, arg := range strings.Split(option, " ") {
		if arg == "" {
			return fmt.Errorf("%w: option has an empty token", ErrInvalidServerCommandArgument)
		}
	}
	return nil
}

type argumentRule func(string) error

type commandRule struct {
	minArgs int
	maxArgs int
	rules   []argumentRule
	// checkArgs runs after the per-argument rules when an argument is only
	// valid in combination with an earlier one.
	checkArgs func([]string) error
}

func (r commandRule) validate(command, option string) error {
	if option == "" {
		if r.minArgs > 0 {
			return fmt.Errorf("%w: %s requires an argument", ErrInvalidServerCommandArgument, command)
		}
		return nil
	}
	args := strings.Split(option, " ")
	if len(args) < r.minArgs || len(args) > r.maxArgs {
		return fmt.Errorf(
			"%w: %s accepts %d to %d arguments, got %d",
			ErrInvalidServerCommandArgument,
			command,
			r.minArgs,
			r.maxArgs,
			len(args),
		)
	}
	for i, arg := range args {
		if arg == "" {
			return fmt.Errorf("%w: %s has an empty argument", ErrInvalidServerCommandArgument, command)
		}
		if i >= len(r.rules) || r.rules[i] == nil {
			return fmt.Errorf("%w: %s does not accept argument %q", ErrInvalidServerCommandArgument, command, arg)
		}
		if err := r.rules[i](arg); err != nil {
			return fmt.Errorf("%w: %s: %s", ErrInvalidServerCommandArgument, command, err)
		}
	}
	if r.checkArgs != nil {
		if err := r.checkArgs(args); err != nil {
			return fmt.Errorf("%w: %s: %s", ErrInvalidServerCommandArgument, command, err)
		}
	}
	return nil
}

func serverCommandRules(target string) map[string]commandRule {
	if target == model.ServerCmdTargetIdServer {
		return idServerCommandRules
	}
	return relayServerCommandRules
}

var idServerCommandRules = map[string]commandRule{
	"h":           {maxArgs: 0},
	"peer-counts": {maxArgs: 0},
	"peer-get": {
		minArgs:   2,
		maxArgs:   2,
		rules:     []argumentRule{ruleServerPeerGetSelector, ruleServerPeerGetValue},
		checkArgs: checkServerPeerGetArgs,
	},
	"peer-list": {
		minArgs: 2,
		maxArgs: 2,
		rules:   []argumentRule{ruleServerPeerListOffset, ruleServerPeerListLimit},
	},
	"peer-list-lean": {
		minArgs: 2,
		maxArgs: 2,
		rules:   []argumentRule{ruleServerPeerListOffset, ruleServerPeerListLimit},
	},
	"metrics": {maxArgs: 0},
	"limits":  {maxArgs: 0},
	"l":       {maxArgs: 0},
	"peer-status": {
		minArgs: 2,
		maxArgs: 2,
		rules:   []argumentRule{ruleServerPeerGuid, ruleServerPeerStatus},
	},
	"peer-delete": {
		minArgs: 1,
		maxArgs: 1,
		rules:   []argumentRule{ruleServerPeerGuid},
	},
	"peer-deploy-receipt": {
		minArgs: 2,
		maxArgs: 2,
		rules:   []argumentRule{ruleServerDeployReceiptVersion, ruleServerPeerGuid},
	},
	"relay-servers":    {maxArgs: 1, rules: []argumentRule{ruleServerHostList}},
	"rs":               {maxArgs: 1, rules: []argumentRule{ruleServerHostList}},
	"ip-blocker":       {maxArgs: 2, rules: []argumentRule{ruleServerIndexOrIP, ruleServerDash}},
	"ib":               {maxArgs: 2, rules: []argumentRule{ruleServerIndexOrIP, ruleServerDash}},
	"ip-changes":       {maxArgs: 2, rules: []argumentRule{ruleServerIndexOrPeerID, ruleServerDash}},
	"ic":               {maxArgs: 2, rules: []argumentRule{ruleServerIndexOrPeerID, ruleServerDash}},
	"always-use-relay": {maxArgs: 1, rules: []argumentRule{ruleServerYesNo}},
	"aur":              {maxArgs: 1, rules: []argumentRule{ruleServerYesNo}},
	"must-login":       {maxArgs: 1, rules: []argumentRule{ruleServerYesNo}},
	"ml":               {maxArgs: 1, rules: []argumentRule{ruleServerYesNo}},
	"test-geo":         {minArgs: 1, maxArgs: 2, rules: []argumentRule{ruleServerIP, ruleServerIP}},
	"tg":               {minArgs: 1, maxArgs: 2, rules: []argumentRule{ruleServerIP, ruleServerIP}},
}

var relayServerCommandRules = map[string]commandRule{
	"h":                     {maxArgs: 0},
	"metrics":               {maxArgs: 0},
	"limits":                {maxArgs: 0},
	"l":                     {maxArgs: 0},
	"usage":                 {maxArgs: 0},
	"u":                     {maxArgs: 0},
	"blacklist-add":         {maxArgs: 1, rules: []argumentRule{ruleServerIPList}},
	"ba":                    {maxArgs: 1, rules: []argumentRule{ruleServerIPList}},
	"blacklist-remove":      {maxArgs: 1, rules: []argumentRule{ruleServerIPListOrAll}},
	"br":                    {maxArgs: 1, rules: []argumentRule{ruleServerIPListOrAll}},
	"blacklist":             {maxArgs: 1, rules: []argumentRule{ruleServerIP}},
	"b":                     {maxArgs: 1, rules: []argumentRule{ruleServerIP}},
	"blocklist-add":         {maxArgs: 1, rules: []argumentRule{ruleServerIPList}},
	"Ba":                    {maxArgs: 1, rules: []argumentRule{ruleServerIPList}},
	"blocklist-remove":      {maxArgs: 1, rules: []argumentRule{ruleServerIPListOrAll}},
	"Br":                    {maxArgs: 1, rules: []argumentRule{ruleServerIPListOrAll}},
	"blocklist":             {maxArgs: 1, rules: []argumentRule{ruleServerIP}},
	"B":                     {maxArgs: 1, rules: []argumentRule{ruleServerIP}},
	"downgrade-threshold":   {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"dt":                    {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"downgrade-start-check": {maxArgs: 1, rules: []argumentRule{ruleServerSeconds}},
	"t":                     {maxArgs: 1, rules: []argumentRule{ruleServerSeconds}},
	"limit-speed":           {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"ls":                    {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"total-bandwidth":       {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"tb":                    {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"single-bandwidth":      {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
	"sb":                    {maxArgs: 1, rules: []argumentRule{ruleServerRate}},
}

// relayGrantCommandRule is the grammar mirror of HBBR's relay-grant line
// (server/src/command_line.rs). It documents and tests the wire grammar but is
// intentionally not part of relayServerCommandRules: the admin sendCmd path
// rejects relay-grant before validation (see ParseServerCommand).
var relayGrantCommandRule = commandRule{
	minArgs: 3,
	maxArgs: 7,
	rules: []argumentRule{
		ruleServerRelayUUID,
		ruleServerPeerGuid,
		ruleServerSubjectId,
		ruleServerRelayClass,
		ruleServerRelayScope,
		ruleServerRelayChannels,
		ruleServerRelayBandwidth,
	},
	checkArgs: checkServerRelayGrantArgs,
}

func ruleServerIP(arg string) error {
	if len(arg) > maxServerIPBytes || net.ParseIP(arg) == nil {
		return fmt.Errorf("invalid IP address %q", arg)
	}
	return nil
}

func ruleServerIPList(arg string) error {
	for _, ip := range strings.Split(arg, "|") {
		if err := ruleServerIP(ip); err != nil {
			return err
		}
	}
	return nil
}

func ruleServerIPListOrAll(arg string) error {
	if arg == "all" {
		return nil
	}
	return ruleServerIPList(arg)
}

func ruleServerHostList(arg string) error {
	for _, host := range strings.Split(arg, ",") {
		if host == "" || len(host) > maxServerHostBytes {
			return fmt.Errorf("invalid host %q", host)
		}
		for i := 0; i < len(host); i++ {
			b := host[i]
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
				(b >= '0' && b <= '9') ||
				b == '.' || b == '_' || b == ':' || b == '-' || b == '[' || b == ']' {
				continue
			}
			return fmt.Errorf("invalid host %q", host)
		}
	}
	return nil
}

func ruleServerYesNo(arg string) error {
	if strings.EqualFold(arg, "y") || strings.EqualFold(arg, "n") {
		return nil
	}
	return fmt.Errorf("expected Y or N, got %q", arg)
}

func ruleServerIndex(arg string) error {
	if !isASCIIDigits(arg) {
		return fmt.Errorf("invalid index %q", arg)
	}
	value, err := strconv.ParseUint(arg, 10, 32)
	if err != nil || value > maxServerIndex {
		return fmt.Errorf("invalid index %q", arg)
	}
	return nil
}

func ruleServerIndexOrIP(arg string) error {
	if isASCIIDigits(arg) {
		return ruleServerIndex(arg)
	}
	return ruleServerIP(arg)
}

func ruleServerPeerID(arg string) error {
	if arg == "" || len(arg) > maxServerPeerIDBytes {
		return fmt.Errorf("invalid peer id %q", arg)
	}
	for i := 0; i < len(arg); i++ {
		b := arg[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-' {
			continue
		}
		return fmt.Errorf("invalid peer id %q", arg)
	}
	return nil
}

// ruleStoredPeerID validates a peer id echoed by HBBS, not one claimed by a
// client or passed as a command argument. Registration accepts any id of at
// least 6 bytes (schema varchar(100)), and the daemon truncates it to
// maxServerPeerIDBytes on a character boundary, so the answer can carry
// arbitrary UTF-8. The narrower request grammar (ruleServerPeerID) must not
// reject a stored registration.
func ruleStoredPeerID(arg string) error {
	if arg == "" || len(arg) > maxServerPeerIDBytes || !utf8.ValidString(arg) {
		return fmt.Errorf("invalid stored peer id %q", arg)
	}
	return nil
}

func ruleServerIndexOrPeerID(arg string) error {
	if isASCIIDigits(arg) {
		if err := ruleServerIndex(arg); err == nil {
			return nil
		}
	}
	return ruleServerPeerID(arg)
}

func ruleServerPeerGetSelector(arg string) error {
	if arg != "id" && arg != "guid" {
		return fmt.Errorf("expected id or guid, got %q", arg)
	}
	return nil
}

// ruleServerPeerGetValue accepts either value shape; checkServerPeerGetArgs
// enforces the shape selected by the first argument.
func ruleServerPeerGetValue(arg string) error {
	if ruleServerPeerID(arg) == nil {
		return nil
	}
	return ruleServerPeerGuid(arg)
}

func checkServerPeerGetArgs(args []string) error {
	if args[0] == "guid" {
		return ruleServerPeerGuid(args[1])
	}
	return ruleServerPeerID(args[1])
}

func ruleServerPeerGuid(arg string) error {
	if len(arg) != peerGuidHexChars || !isHexString(arg) {
		return fmt.Errorf("invalid peer guid %q", arg)
	}
	return nil
}

// ruleServerPeerStatus accepts the registration status flag: 0 enabled,
// 1 disabled (the HBBS peer.status marker projection).
func ruleServerPeerStatus(arg string) error {
	if arg != "0" && arg != "1" {
		return fmt.Errorf("expected status 0 or 1, got %q", arg)
	}
	return nil
}

func ruleServerDeployReceiptVersion(arg string) error {
	if arg != "1" {
		return fmt.Errorf("expected receipt version 1, got %q", arg)
	}
	return nil
}

func ruleServerPeerListOffset(arg string) error {
	if !isASCIIDigits(arg) {
		return fmt.Errorf("invalid peer list offset %q", arg)
	}
	value, err := strconv.ParseUint(arg, 10, 32)
	if err != nil || value > maxServerPeerListOffset {
		return fmt.Errorf("invalid peer list offset %q", arg)
	}
	return nil
}

func ruleServerPeerListLimit(arg string) error {
	if !isASCIIDigits(arg) {
		return fmt.Errorf("invalid peer list limit %q", arg)
	}
	value, err := strconv.ParseUint(arg, 10, 32)
	if err != nil || value == 0 || value > maxServerPeerListLimit {
		return fmt.Errorf("invalid peer list limit %q", arg)
	}
	return nil
}

// isHexString accepts upper- and lower-case hexadecimal digits.
func isHexString(value string) bool {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
			continue
		}
		return false
	}
	return true
}

func ruleServerDash(arg string) error {
	if arg != "-" {
		return fmt.Errorf("expected %q, got %q", "-", arg)
	}
	return nil
}

func ruleServerRate(arg string) error {
	if len(arg) > maxServerRateBytes || !isDecimalNumber(arg) {
		return fmt.Errorf("invalid rate %q", arg)
	}
	value, err := strconv.ParseFloat(arg, 64)
	if err != nil || math.IsInf(value, 0) || math.IsNaN(value) || value > maxServerRate {
		return fmt.Errorf("invalid rate %q", arg)
	}
	return nil
}

func ruleServerSeconds(arg string) error {
	if !isASCIIDigits(arg) {
		return fmt.Errorf("invalid seconds %q", arg)
	}
	value, err := strconv.ParseUint(arg, 10, 64)
	if err != nil || value > maxServerSeconds {
		return fmt.Errorf("invalid seconds %q", arg)
	}
	return nil
}

// ruleServerRelayUUID mirrors parse_relay_uuid: 1..64 printable non-space
// ASCII bytes. It is a lookup key, not a credential.
func ruleServerRelayUUID(arg string) error {
	if len(arg) == 0 || len(arg) > maxServerRelayUUIDBytes {
		return fmt.Errorf("invalid relay uuid length")
	}
	for i := 0; i < len(arg); i++ {
		if arg[i] < 0x21 || arg[i] > 0x7e {
			return fmt.Errorf("invalid relay uuid")
		}
	}
	return nil
}

func ruleServerSubjectId(arg string) error {
	if !isASCIIDigits(arg) {
		return fmt.Errorf("invalid subject id %q", arg)
	}
	if _, err := strconv.ParseUint(arg, 10, 32); err != nil {
		return fmt.Errorf("invalid subject id %q", arg)
	}
	return nil
}

func ruleServerRelayClass(arg string) error {
	if arg != "free" && arg != "pro" {
		return fmt.Errorf("expected relay class free or pro, got %q", arg)
	}
	return nil
}

// ruleServerRelayScope mirrors the scope token grammar: "-" for none, or
// 1..64 characters from A-Z a-z 0-9 . _ : -.
func ruleServerRelayScope(arg string) error {
	if arg == "-" {
		return nil
	}
	if len(arg) == 0 || len(arg) > maxServerRelayScopeBytes {
		return fmt.Errorf("invalid relay scope length")
	}
	for i := 0; i < len(arg); i++ {
		b := arg[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == ':' || b == '-' {
			continue
		}
		return fmt.Errorf("invalid relay scope")
	}
	return nil
}

func ruleServerRelayChannels(arg string) error {
	return ruleServerRelayPositive(arg, maxServerRelayChannels, "channels")
}

func ruleServerRelayBandwidth(arg string) error {
	return ruleServerRelayPositive(arg, maxServerRelayBandwidthKbps, "bandwidth")
}

func ruleServerRelayPositive(arg string, max uint64, name string) error {
	if arg == "-" {
		return nil
	}
	if !isASCIIDigits(arg) {
		return fmt.Errorf("invalid relay %s %q", name, arg)
	}
	value, err := strconv.ParseUint(arg, 10, 64)
	if err != nil || value == 0 || value > max {
		return fmt.Errorf("invalid relay %s %q", name, arg)
	}
	return nil
}

// checkServerRelayGrantArgs accepts either the legacy three-argument grant
// (no commercial context) or the complete extended form. A Pro claim without
// a scope is rejected: never grant Pro on doubt.
func checkServerRelayGrantArgs(args []string) error {
	if len(args) != 3 && len(args) != 7 {
		return fmt.Errorf("relay-grant accepts 3 or 7 arguments, got %d", len(args))
	}
	if len(args) == 7 && args[3] == "pro" && args[4] == "-" {
		return fmt.Errorf("relay-grant: a pro context requires a scope")
	}
	// The anonymous pool cap is HBBR's own configuration, never the grant's.
	if len(args) == 7 && args[4] == "-" && args[5] != "-" {
		return fmt.Errorf("relay-grant: an unscoped context cannot carry a channel cap")
	}
	return nil
}

func isASCIIDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

// isDecimalNumber accepts exactly `digits [ "." digits ]`.
func isDecimalNumber(value string) bool {
	int, frac, hasFrac := strings.Cut(value, ".")
	if !isASCIIDigits(int) {
		return false
	}
	if hasFrac && !isASCIIDigits(frac) {
		return false
	}
	return true
}

type serverCommandDial func(network, address string, timeout time.Duration) (net.Conn, error)

// SendCmd sends one validated command to the local daemon. It falls back to
// IPv4 only when the IPv6 connection cannot be opened. Once a command has been
// sent, its outcome may be unknown; never replay it.
func (is *ServerCmdService) SendCmd(port int, command ServerCommand) (string, error) {
	return sendValidatedServerCommand(port, command, net.DialTimeout)
}

// SendRaw sends one command line without grammar validation. Only the legacy
// (non-managed) admin path uses it: a manually launched API server keeps the
// historical passthrough for commands the current grammar rejects. The line is
// still bounded and must remain a single control line.
func (is *ServerCmdService) SendRaw(port int, cmd, option string) (string, error) {
	line := strings.TrimSpace(strings.TrimSpace(cmd) + " " + option)
	if line == "" || len(line) > maxServerCommandLineBytes || strings.ContainsAny(line, "\r\n\x00") {
		return "", ErrInvalidServerCommand
	}
	return sendServerCommand(port, line, net.DialTimeout)
}

func sendValidatedServerCommand(
	port int,
	command ServerCommand,
	dial serverCommandDial,
) (string, error) {
	if err := command.validate(); err != nil {
		return "", err
	}
	return sendServerCommand(port, command.Wire(), dial)
}

func sendServerCommand(port int, cmd string, dial serverCommandDial) (string, error) {
	conn, err := dial("tcp6", fmt.Sprintf("[::1]:%d", port), serverCommandTimeout)
	if err != nil {
		conn, err = dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port), serverCommandTimeout)
		if err != nil {
			return "", fmt.Errorf("connect to server command port: %w", err)
		}
	}
	defer conn.Close()
	return exchangeServerCommand(conn, cmd, serverCommandTimeout)
}

// SendSocketCmd sends one validated command on the specified loopback address
// family.
func (is *ServerCmdService) SendSocketCmd(ty string, port int, command ServerCommand) (string, error) {
	if err := command.validate(); err != nil {
		return "", err
	}
	network, addr := "tcp6", "[::1]"
	if ty == "v4" {
		network, addr = "tcp4", "127.0.0.1"
	}
	conn, err := net.DialTimeout(network, fmt.Sprintf("%s:%d", addr, port), serverCommandTimeout)
	if err != nil {
		return "", fmt.Errorf("connect to server command port: %w", err)
	}
	defer conn.Close()
	return exchangeServerCommand(conn, command.Wire(), serverCommandTimeout)
}

// exchangeServerCommand accepts a complete EOF-terminated response, including
// an empty response. Read one byte beyond the limit to distinguish exactly
// 1 MiB from a truncated oversized response.
func exchangeServerCommand(conn net.Conn, cmd string, timeout time.Duration) (string, error) {
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return "", fmt.Errorf("set server command deadline: %w", err)
	}
	n, err := io.WriteString(conn, cmd)
	if err != nil {
		return "", fmt.Errorf("send server command (outcome unknown): %w", err)
	}
	if n != len(cmd) {
		return "", fmt.Errorf("send server command (outcome unknown): %w", io.ErrShortWrite)
	}
	resp, err := io.ReadAll(io.LimitReader(conn, maxCommandResponseSize+1))
	if err != nil {
		return "", fmt.Errorf("read incomplete server command response (outcome unknown): %w", err)
	}
	if len(resp) > maxCommandResponseSize {
		return "", fmt.Errorf("%w: exceeds %d bytes (outcome unknown)", ErrServerCommandResponseTooLarge, maxCommandResponseSize)
	}
	return string(resp), nil
}

// PeerRegistration is the non-secret HBBS registration projection. Guid is
// 32 lower-case hex characters; Id is the stored registration id (arbitrary
// UTF-8, at most 128 bytes) and Uuid is lower-case hex and may be empty. Pk is
// the registration public key as lower-case hex: peer-get answers carry it
// (empty when the stored key is not exactly one Ed25519 key), while peer-list
// answers may omit it (it stays empty there). It is public material, never a
// private key. Status is 0 for enabled and 1 for disabled,
// Online uses the same freshness predicate as admission, CreatedAt is unix
// seconds (0 when unavailable) and LastSeen is the last accepted registration
// in unix seconds (0 when unknown).
type PeerRegistration struct {
	Guid      string `json:"guid"`
	Id        string `json:"id"`
	Uuid      string `json:"uuid"`
	Pk        string `json:"pk"`
	Status    int    `json:"status"`
	Online    bool   `json:"online"`
	CreatedAt int64  `json:"created_at"`
	LastSeen  int64  `json:"last_seen"`
}

// PeerRegistrationPage is one bounded page ordered by GUID. Online is the
// total number of online registrations, not the count within Items.
type PeerRegistrationPage struct {
	Total  int                `json:"total"`
	Online int                `json:"online"`
	Offset int                `json:"offset"`
	Limit  int                `json:"limit"`
	Items  []PeerRegistration `json:"items"`
}

// PeerRegistrationLeanPage is one bounded page ordered by GUID without the
// registration total or the online count of the whole peer map. A caller
// detects the last page by a short Items list.
type PeerRegistrationLeanPage struct {
	Offset int
	Limit  int
	Items  []PeerRegistration
}

const (
	peerGuidHexChars    = 32
	maxPeerUuidHexBytes = 128
	// peerPkHexChars is one Ed25519 registration public key as lower-case
	// hex. HBBS emits an empty pk when the stored key is not exactly 32
	// bytes, so a well-formed answer carries either this many characters or
	// none.
	peerPkHexChars = 64
)

var (
	// ErrPeerNotFound means HBBS has no registration for the requested id/GUID.
	ErrPeerNotFound = errors.New("peer registration not found")
	// ErrPeerCommandFailed means HBBS answered with an explicit server error.
	ErrPeerCommandFailed = errors.New("peer command failed")
	// ErrPeerResponseMalformed means the answer was not a complete, valid
	// registration payload. It is never treated as an empty result.
	ErrPeerResponseMalformed = errors.New("malformed peer response")
)

// idServerCommandPort is the loopback control port of the local hbbs.
func idServerCommandPort() int {
	return global.Config.Admin.IdServerPort - 1
}

// PeerGetById reads one registration by peer id.
func (is *ServerCmdService) PeerGetById(id string) (*PeerRegistration, error) {
	command, err := PeerGetByIdCommand(id)
	if err != nil {
		return nil, err
	}
	return is.peerGet(command)
}

// PeerGetByGuid reads one registration by its 16-byte GUID in hex.
func (is *ServerCmdService) PeerGetByGuid(hex string) (*PeerRegistration, error) {
	command, err := PeerGetByGuidCommand(hex)
	if err != nil {
		return nil, err
	}
	return is.peerGet(command)
}

func (is *ServerCmdService) peerGet(command ServerCommand) (*PeerRegistration, error) {
	raw, err := is.SendCmd(idServerCommandPort(), command)
	if err != nil {
		return nil, peerCommandError(err)
	}
	return parsePeerGetResponse(raw)
}

// PeerListPage reads one page of registrations ordered by GUID.
func (is *ServerCmdService) PeerListPage(offset, limit int) (*PeerRegistrationPage, error) {
	command, err := PeerListCommand(offset, limit)
	if err != nil {
		return nil, err
	}
	raw, err := is.SendCmd(idServerCommandPort(), command)
	if err != nil {
		return nil, peerCommandError(err)
	}
	return parsePeerListResponse(raw, offset, limit)
}

// PeerListLeanPage reads one page of registrations ordered by GUID. Unlike
// PeerListPage the answer carries neither the registration total nor the
// online count of the whole peer map: HBBS resolves presence only for the
// returned items, so a caller stops on a short page.
func (is *ServerCmdService) PeerListLeanPage(offset, limit int) (*PeerRegistrationLeanPage, error) {
	command, err := PeerListLeanCommand(offset, limit)
	if err != nil {
		return nil, err
	}
	raw, err := is.SendCmd(idServerCommandPort(), command)
	if err != nil {
		return nil, peerCommandError(err)
	}
	return parsePeerListLeanResponse(raw, offset, limit)
}

// PeerMutationResult is the typed answer of a peer lifecycle command. The
// empty value is never returned by a successful parse.
type PeerMutationResult string

const (
	// PeerMutationApplied means the daemon confirmed the database change.
	PeerMutationApplied PeerMutationResult = "applied"
	// PeerMutationNotFound means no registration carries the GUID.
	PeerMutationNotFound PeerMutationResult = "not_found"
	// PeerMutationServerError means the daemon reported a database error.
	PeerMutationServerError PeerMutationResult = "server_error"
)

// PeerStatus sets or clears the disabled marker of one HBBS registration.
func (is *ServerCmdService) PeerStatus(guid string, disabled bool) (PeerMutationResult, error) {
	command, err := PeerStatusCommand(guid, disabled)
	if err != nil {
		return "", err
	}
	return is.peerMutation(command)
}

// PeerDelete removes one HBBS registration by GUID.
func (is *ServerCmdService) PeerDelete(guid string) (PeerMutationResult, error) {
	command, err := PeerDeleteCommand(guid)
	if err != nil {
		return "", err
	}
	return is.peerMutation(command)
}

func (is *ServerCmdService) peerMutation(command ServerCommand) (PeerMutationResult, error) {
	raw, err := is.SendCmd(idServerCommandPort(), command)
	if err != nil {
		return "", peerCommandError(err)
	}
	return parsePeerMutationResponse(raw)
}

// parsePeerMutationResponse accepts exactly the three short answers of a
// lifecycle command. Anything else is malformed, never a silent success.
func parsePeerMutationResponse(raw string) (PeerMutationResult, error) {
	switch strings.TrimSpace(raw) {
	case "OK":
		return PeerMutationApplied, nil
	case "NOT_FOUND":
		return PeerMutationNotFound, nil
	case "SERVER_ERROR":
		return PeerMutationServerError, nil
	case "":
		return "", fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)
	default:
		return "", fmt.Errorf("%w: unexpected mutation response", ErrPeerResponseMalformed)
	}
}

// GetPeerDeployReceipt reads the stored v1 deployment receipt for one GUID.
func (is *ServerCmdService) GetPeerDeployReceipt(guid string) (string, error) {
	command, err := PeerDeployReceiptCommand(guid)
	if err != nil {
		return "", err
	}
	raw, err := is.SendCmd(idServerCommandPort(), command)
	if err != nil {
		return "", peerCommandError(err)
	}
	return parsePeerDeployReceiptResponse(raw)
}

type peerDeployReceiptWire struct {
	V       *int    `json:"v"`
	Receipt *string `json:"receipt"`
}

// parsePeerDeployReceiptResponse accepts exactly the v1 receipt JSON answer.
// NOT_FOUND is returned as ErrPeerNotFound, SERVER_ERROR as
// ErrPeerCommandFailed, and every empty, malformed, oversized or unknown
// answer as ErrPeerResponseMalformed.
func parsePeerDeployReceiptResponse(raw string) (string, error) {
	const maxResponseBytes = 256
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "NOT_FOUND":
		return "", ErrPeerNotFound
	case "SERVER_ERROR":
		return "", fmt.Errorf("%w: server returned SERVER_ERROR", ErrPeerCommandFailed)
	case "":
		return "", fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)
	}
	if len(trimmed) > maxResponseBytes {
		return "", fmt.Errorf("%w: oversized receipt response", ErrPeerResponseMalformed)
	}
	var wire peerDeployReceiptWire
	if err := decodePeerJSON([]byte(trimmed), &wire); err != nil {
		return "", err
	}
	if wire.V == nil || wire.Receipt == nil || *wire.V != 1 {
		return "", fmt.Errorf("%w: invalid receipt version or fields", ErrPeerResponseMalformed)
	}
	if len(*wire.Receipt) == 0 || len(*wire.Receipt) > deployReceiptMaxBytes {
		return "", fmt.Errorf("%w: invalid receipt length", ErrPeerResponseMalformed)
	}
	return *wire.Receipt, nil
}

// peerCommandError classifies an oversized answer as a response problem; a
// dial, write, read or timeout error stays a transport error.
func peerCommandError(err error) error {
	if errors.Is(err, ErrServerCommandResponseTooLarge) {
		return fmt.Errorf("%w: %v", ErrPeerResponseMalformed, err)
	}
	return err
}

func parsePeerGetResponse(raw string) (*PeerRegistration, error) {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "NOT_FOUND":
		return nil, ErrPeerNotFound
	case "SERVER_ERROR":
		return nil, fmt.Errorf("%w: server returned SERVER_ERROR", ErrPeerCommandFailed)
	case "":
		return nil, fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)
	}
	registration, err := decodePeerRegistration([]byte(trimmed), true)
	if err != nil {
		return nil, err
	}
	return &registration, nil
}

func parsePeerListResponse(raw string, offset, limit int) (*PeerRegistrationPage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "SERVER_ERROR" {
		return nil, fmt.Errorf("%w: server returned SERVER_ERROR", ErrPeerCommandFailed)
	}
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)
	}
	var wire peerRegistrationPageWire
	if err := decodePeerJSON([]byte(trimmed), &wire); err != nil {
		return nil, err
	}
	if wire.Total == nil || wire.Online == nil || wire.Offset == nil || wire.Limit == nil || wire.Items == nil {
		return nil, fmt.Errorf("%w: missing page field", ErrPeerResponseMalformed)
	}
	if *wire.Total < 0 || *wire.Online < 0 {
		return nil, fmt.Errorf("%w: negative count", ErrPeerResponseMalformed)
	}
	if *wire.Offset != offset || *wire.Limit != limit {
		return nil, fmt.Errorf(
			"%w: paging window %d/%d, want %d/%d",
			ErrPeerResponseMalformed, *wire.Offset, *wire.Limit, offset, limit,
		)
	}
	if len(wire.Items) > limit {
		return nil, fmt.Errorf(
			"%w: %d items exceed limit %d",
			ErrPeerResponseMalformed, len(wire.Items), limit,
		)
	}
	items := make([]PeerRegistration, 0, len(wire.Items))
	for _, rawItem := range wire.Items {
		item, err := decodePeerRegistration(rawItem, false)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return &PeerRegistrationPage{
		Total:  *wire.Total,
		Online: *wire.Online,
		Offset: *wire.Offset,
		Limit:  *wire.Limit,
		Items:  items,
	}, nil
}

// parsePeerListLeanResponse validates one peer-list-lean answer. It has no
// total and no page-wide online count to validate; the echoed window and the
// per-item fields are checked exactly like the regular page.
func parsePeerListLeanResponse(raw string, offset, limit int) (*PeerRegistrationLeanPage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "SERVER_ERROR" {
		return nil, fmt.Errorf("%w: server returned SERVER_ERROR", ErrPeerCommandFailed)
	}
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)
	}
	var wire peerRegistrationLeanPageWire
	if err := decodePeerJSON([]byte(trimmed), &wire); err != nil {
		return nil, err
	}
	if wire.Offset == nil || wire.Limit == nil || wire.Items == nil {
		return nil, fmt.Errorf("%w: missing lean page field", ErrPeerResponseMalformed)
	}
	if *wire.Offset != offset || *wire.Limit != limit {
		return nil, fmt.Errorf(
			"%w: paging window %d/%d, want %d/%d",
			ErrPeerResponseMalformed, *wire.Offset, *wire.Limit, offset, limit,
		)
	}
	if len(wire.Items) > limit {
		return nil, fmt.Errorf(
			"%w: %d items exceed limit %d",
			ErrPeerResponseMalformed, len(wire.Items), limit,
		)
	}
	items := make([]PeerRegistration, 0, len(wire.Items))
	for _, rawItem := range wire.Items {
		item, err := decodePeerRegistrationLean(rawItem)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return &PeerRegistrationLeanPage{Offset: *wire.Offset, Limit: *wire.Limit, Items: items}, nil
}

type peerRegistrationWire struct {
	Guid      *string `json:"guid"`
	Id        *string `json:"id"`
	Uuid      *string `json:"uuid"`
	Pk        *string `json:"pk"`
	Status    *int    `json:"status"`
	Online    *bool   `json:"online"`
	CreatedAt *int64  `json:"created_at"`
	LastSeen  *int64  `json:"last_seen"`
}

type peerRegistrationPageWire struct {
	Total  *int              `json:"total"`
	Online *int              `json:"online"`
	Offset *int              `json:"offset"`
	Limit  *int              `json:"limit"`
	Items  []json.RawMessage `json:"items"`
}

// peerRegistrationLeanPageWire is the peer-list-lean answer: no total and no
// page-wide online count.
type peerRegistrationLeanPageWire struct {
	Offset *int              `json:"offset"`
	Limit  *int              `json:"limit"`
	Items  []json.RawMessage `json:"items"`
}

// peerRegistrationLeanWire is one peer-list-lean item: exactly the fields the
// projection sync consumes, without the public key or created_at.
type peerRegistrationLeanWire struct {
	Guid     *string `json:"guid"`
	Id       *string `json:"id"`
	Uuid     *string `json:"uuid"`
	Status   *int    `json:"status"`
	Online   *bool   `json:"online"`
	LastSeen *int64  `json:"last_seen"`
}

// validPeerPk accepts the empty key or exactly one Ed25519 key as lower-case
// hex. HBBS sends an empty pk when its stored key is not exactly 32 bytes.
func validPeerPk(pk string) bool {
	return pk == "" || (len(pk) == peerPkHexChars && isLowerHex(pk))
}

// decodePeerRegistration decodes one registration item. requirePk is set for
// peer-get, whose answer always carries the public key field; peer-list may
// omit it.
func decodePeerRegistration(data []byte, requirePk bool) (PeerRegistration, error) {
	var wire peerRegistrationWire
	if err := decodePeerJSON(data, &wire); err != nil {
		return PeerRegistration{}, err
	}
	if wire.Guid == nil || wire.Id == nil || wire.Uuid == nil ||
		wire.Status == nil || wire.Online == nil || wire.CreatedAt == nil ||
		wire.LastSeen == nil {
		return PeerRegistration{}, fmt.Errorf("%w: missing registration field", ErrPeerResponseMalformed)
	}
	pk := ""
	if wire.Pk != nil {
		pk = *wire.Pk
		// The answer is either absent (peer-list), empty, or exactly one
		// 32-byte key: a shorter, longer or non-hex value is malformed,
		// never truncated.
		if !validPeerPk(pk) {
			return PeerRegistration{}, fmt.Errorf("%w: invalid pk", ErrPeerResponseMalformed)
		}
	} else if requirePk {
		return PeerRegistration{}, fmt.Errorf("%w: missing registration field", ErrPeerResponseMalformed)
	}
	registration := PeerRegistration{
		Guid:      *wire.Guid,
		Id:        *wire.Id,
		Uuid:      *wire.Uuid,
		Pk:        pk,
		Status:    *wire.Status,
		Online:    *wire.Online,
		CreatedAt: *wire.CreatedAt,
		LastSeen:  *wire.LastSeen,
	}
	if err := registration.validate(); err != nil {
		return PeerRegistration{}, err
	}
	return registration, nil
}

// decodePeerRegistrationLean decodes one peer-list-lean item: the fields the
// projection sync consumes, without the public key or created_at.
func decodePeerRegistrationLean(data []byte) (PeerRegistration, error) {
	var wire peerRegistrationLeanWire
	if err := decodePeerJSON(data, &wire); err != nil {
		return PeerRegistration{}, err
	}
	if wire.Guid == nil || wire.Id == nil || wire.Uuid == nil ||
		wire.Status == nil || wire.Online == nil || wire.LastSeen == nil {
		return PeerRegistration{}, fmt.Errorf("%w: missing registration field", ErrPeerResponseMalformed)
	}
	registration := PeerRegistration{
		Guid:     *wire.Guid,
		Id:       *wire.Id,
		Uuid:     *wire.Uuid,
		Status:   *wire.Status,
		Online:   *wire.Online,
		LastSeen: *wire.LastSeen,
	}
	if err := registration.validate(); err != nil {
		return PeerRegistration{}, err
	}
	return registration, nil
}

func (p PeerRegistration) validate() error {
	if len(p.Guid) != peerGuidHexChars || !isLowerHex(p.Guid) {
		return fmt.Errorf("%w: invalid guid %q", ErrPeerResponseMalformed, p.Guid)
	}
	if err := ruleStoredPeerID(p.Id); err != nil {
		return fmt.Errorf("%w: id: %v", ErrPeerResponseMalformed, err)
	}
	if len(p.Uuid) > maxPeerUuidHexBytes || len(p.Uuid)%2 != 0 || !isLowerHex(p.Uuid) {
		return fmt.Errorf("%w: invalid uuid %q", ErrPeerResponseMalformed, p.Uuid)
	}
	if !validPeerPk(p.Pk) {
		return fmt.Errorf("%w: invalid pk", ErrPeerResponseMalformed)
	}
	if p.Status != 0 && p.Status != 1 {
		return fmt.Errorf("%w: invalid status %d", ErrPeerResponseMalformed, p.Status)
	}
	if p.CreatedAt < 0 {
		return fmt.Errorf("%w: invalid created_at %d", ErrPeerResponseMalformed, p.CreatedAt)
	}
	if p.LastSeen < 0 {
		return fmt.Errorf("%w: invalid last_seen %d", ErrPeerResponseMalformed, p.LastSeen)
	}
	return nil
}

// decodePeerJSON decodes exactly one JSON value, rejecting unknown, missing
// and trailing fields through the caller's pointer-field checks.
func decodePeerJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("%w: %v", ErrPeerResponseMalformed, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: trailing data", ErrPeerResponseMalformed)
	}
	return nil
}

// MustLoginReader reads the live HBBS MUST_LOGIN switch. It is a seam so
// policy initialization and the pre-activation report are testable without a
// running HBBS.
type MustLoginReader interface {
	MustLogin() (bool, error)
}

// ErrMustLoginResponseMalformed means the HBBS must-login answer was not the
// expected MUST_LOGIN line. It is never read as a default.
var ErrMustLoginResponseMalformed = errors.New("malformed must-login response")

// MustLogin reads the live HBBS MUST_LOGIN switch over the local loopback
// control port. true means Y (login required), false means N (anonymous
// access stays allowed).
func (is *ServerCmdService) MustLogin() (bool, error) {
	command, err := MustLoginCommand()
	if err != nil {
		return false, err
	}
	raw, err := is.SendCmd(idServerCommandPort(), command)
	if err != nil {
		return false, err
	}
	return ParseMustLoginResponse(raw)
}

// ParseMustLoginResponse parses hbbs's answer to a must-login read. The daemon
// prints the debug form of its boolean, "MUST_LOGIN: true" or
// "MUST_LOGIN: false"; the Y/N spellings are accepted with the same meaning.
// Anything else is malformed, never a default.
func ParseMustLoginResponse(raw string) (bool, error) {
	value, ok := strings.CutPrefix(strings.TrimSpace(raw), "MUST_LOGIN:")
	if !ok {
		return false, fmt.Errorf("%w: missing MUST_LOGIN prefix", ErrMustLoginResponseMalformed)
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "y":
		return true, nil
	case "false", "n":
		return false, nil
	default:
		return false, fmt.Errorf("%w: unexpected value", ErrMustLoginResponseMalformed)
	}
}

func (is *ServerCmdService) Update(f *model.ServerCmd) error {
	return DB.Model(f).Select("cmd", "alias", "option", "explain", "target").Updates(f).Error
}

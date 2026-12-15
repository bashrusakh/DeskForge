package service

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rustdesk-server/api/model"

	"gorm.io/gorm"
)

type ServerCmdService struct{}

func (is *ServerCmdService) ListChecked(page, pageSize uint) (*model.ServerCmdList, error) {
	res := &model.ServerCmdList{ServerCmds: []*model.ServerCmd{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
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
// restart. See persistCmd for the state-machine semantics.
func (is *ServerCmdService) PersistCommand(command ServerCommand) error {
	if err := command.validate(); err != nil {
		return err
	}
	return is.persistCmd(command.Target(), command.Cmd(), command.Option())
}

// persistCmd сохраняет применённую set-команду для последующего реаплея на старте.
// Пустой option — это read-команда (h/u/get-варианты), её не
// храним. Семантика:
//   - `<x>-remove`: удаляем соответствующую сохранённую `<x>-add` с тем же option;
//   - `<x>-add`: добавляем (без дублей);
//   - остальное (rs/aur/ml/произвольное): replace по (target, cmd).
func (is *ServerCmdService) persistCmd(target, cmd, option string) error {
	if cmd == "" || option == "" {
		return nil
	}
	if target == model.ServerCmdTargetIdServer && (cmd == "rs" || cmd == "relay-servers") {
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("target = ? AND cmd IN ?", target, []string{"rs", "relay-servers"}).Delete(&model.ServerCmdState{}).Error; err != nil {
				return err
			}
			return tx.Create(&model.ServerCmdState{Target: target, Cmd: "rs", Option: option}).Error
		})
	}
	if target == model.ServerCmdTargetRelayServer {
		if list, add, ok := relayListCommand(cmd); ok {
			return persistRelayList(target, list, add, option)
		}
	}
	switch {
	case strings.HasSuffix(cmd, "-remove"):
		base := strings.TrimSuffix(cmd, "-remove")
		return DB.Where("target = ? AND cmd = ? AND option = ?", target, base+"-add", option).
			Delete(&model.ServerCmdState{}).Error
	case strings.HasSuffix(cmd, "-add"):
		var n int64
		DB.Model(&model.ServerCmdState{}).
			Where("target = ? AND cmd = ? AND option = ?", target, cmd, option).Count(&n)
		if n > 0 {
			return nil
		}
		return DB.Create(&model.ServerCmdState{Target: target, Cmd: cmd, Option: option}).Error
	default:
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("target = ? AND cmd = ?", target, cmd).
				Delete(&model.ServerCmdState{}).Error; err != nil {
				return err
			}
			return tx.Create(&model.ServerCmdState{Target: target, Cmd: cmd, Option: option}).Error
		})
	}
}

// relayListCommand matches the case-sensitive commands accepted by hbbr.
func relayListCommand(cmd string) (list string, add bool, ok bool) {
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
	return DB.Transaction(func(tx *gorm.DB) error {
		var rows []model.ServerCmdState
		if err := tx.Where("target = ? AND cmd IN ?", target, commands).Order("id asc").Find(&rows).Error; err != nil {
			return err
		}
		// Reconstruct legacy packed/aliased rows in replay order, then apply
		// the successful mutation and write a canonical set of add commands.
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
		// SQL collations can match Ba/Br and ba/br case-insensitively
		// (for example MySQL's common *_ci collations). Classify in Go
		// with exact case and delete only IDs from the requested list.
		ids := make([]uint, 0, len(rows))
		for _, row := range rows {
			rowList, insert, ok := relayListCommand(row.Cmd)
			if !ok || rowList != list {
				continue
			}
			apply(insert, relayListArgument(row.Option))
			ids = append(ids, row.Id)
		}
		apply(add, option)
		for start := 0; start < len(ids); start += 500 {
			end := min(start+500, len(ids))
			if err := tx.Where("id IN ?", ids[start:end]).Delete(&model.ServerCmdState{}).Error; err != nil {
				return err
			}
		}
		for ip := range active {
			if err := tx.Create(&model.ServerCmdState{Target: target, Cmd: list + "-add", Option: ip}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// AllCmdStates — все сохранённые состояния в порядке применения (для реаплея).
func (is *ServerCmdService) AllCmdStates() []*model.ServerCmdState {
	var states []*model.ServerCmdState
	DB.Order("id asc").Find(&states)
	return states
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
//	host-list comma-separated entries, each 1..253 characters from
//	          A-Z a-z 0-9 . _ : - [ ]
//	rate      non-negative decimal, at most 16 characters and 1000000 Mb/s
//	seconds   decimal digits, at most 1000000
//	Y/N       Y or N, case-insensitive
//
// hbbs (ID server): h | peer-counts | relay-servers|rs [host-list] |
// ip-blocker|ib [index|IP] [-] | ip-changes|ic [index|peer-id] [-] |
// always-use-relay|aur [Y|N] | must-login|ml [Y|N] | test-geo|tg IP [IP]
//
// hbbr (relay server): h | usage|u | blacklist-add|ba [IP-list] |
// blacklist-remove|br [all|IP-list] | blacklist|b [IP] |
// blocklist-add|Ba [IP-list] | blocklist-remove|Br [all|IP-list] |
// blocklist|B [IP] | downgrade-threshold|dt [rate] |
// downgrade-start-check|t [seconds] | limit-speed|ls [rate] |
// total-bandwidth|tb [rate] | single-bandwidth|sb [rate]
const (
	maxServerCommandLineBytes = 1024
	maxServerCommandNameBytes = 64
	maxServerPeerIDBytes      = 128
	maxServerHostBytes        = 253
	maxServerIndex            = 10_000_000
	maxServerRate             = 1_000_000.0
	maxServerSeconds          = 1_000_000
	maxServerIPBytes          = 64
	maxServerRateBytes        = 16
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

// PeerCountsCommand reports registered and online ID counts.
func PeerCountsCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetIdServer, name: "peer-counts"}
}

// IdHelpCommand lists the hbbs control commands.
func IdHelpCommand() ServerCommand {
	return ServerCommand{target: model.ServerCmdTargetIdServer, name: "h"}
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
	return nil
}

func serverCommandRules(target string) map[string]commandRule {
	if target == model.ServerCmdTargetIdServer {
		return idServerCommandRules
	}
	return relayServerCommandRules
}

var idServerCommandRules = map[string]commandRule{
	"h":                {maxArgs: 0},
	"peer-counts":      {maxArgs: 0},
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

func ruleServerIndexOrPeerID(arg string) error {
	if isASCIIDigits(arg) {
		if err := ruleServerIndex(arg); err == nil {
			return nil
		}
	}
	return ruleServerPeerID(arg)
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
		return "", fmt.Errorf("server command response exceeds %d bytes (outcome unknown)", maxCommandResponseSize)
	}
	return string(resp), nil
}

func (is *ServerCmdService) Update(f *model.ServerCmd) error {
	return DB.Model(f).Select("cmd", "alias", "option", "explain", "target").Updates(f).Error
}

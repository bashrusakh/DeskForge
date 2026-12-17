package service

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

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

// PersistCmd сохраняет применённую set-команду для последующего реаплея на старте.
// Пустой option — это read-команда (h/u/get-варианты), её не
// храним. Семантика:
//   - `<x>-remove`: удаляем соответствующую сохранённую `<x>-add` с тем же option;
//   - `<x>-add`: добавляем (без дублей);
//   - остальное (rs/aur/ml/произвольное): replace по (target, cmd).
func (is *ServerCmdService) PersistCmd(target, cmd, option string) error {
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
	serverCommandTimeout = 2 * time.Second
	maxCommandResponseSize = 1 << 20 // 1 MiB
)

type serverCommandDial func(network, address string, timeout time.Duration) (net.Conn, error)

// SendCmd falls back to IPv4 only when the IPv6 connection cannot be opened.
// Once a command has been sent, its outcome may be unknown; never replay it.
func (is *ServerCmdService) SendCmd(port int, cmd string, arg string) (string, error) {
	return sendServerCommand(port, cmd+" "+arg, net.DialTimeout)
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

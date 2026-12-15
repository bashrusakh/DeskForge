package admin

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Dashboard struct{}

const onlinePeerWindow = 5 * time.Minute

// Stats returns aggregate counters for the authenticated admin dashboard.
// @Tags Dashboard
// @Summary Get dashboard statistics
// @Description Authenticated dashboard counters for users, peers, groups, and logins.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/dashboard/stats [get]
// @Security token
func (ct *Dashboard) Stats(c *gin.Context) {
	var totalUsers int64
	var totalPeers int64
	var totalGroups int64
	var totalLoginLogs int64
	var onlinePeers int64
	var recentLogins int64

	onlineSince := time.Now().Add(-onlinePeerWindow).Unix()
	recentSince := time.Now().UTC().Add(-24 * time.Hour)
	if global.DB.Model(&model.User{}).Count(&totalUsers).Error != nil ||
		global.DB.Model(&model.Peer{}).Count(&totalPeers).Error != nil ||
		global.DB.Model(&model.Group{}).Count(&totalGroups).Error != nil ||
		global.DB.Model(&model.LoginLog{}).Count(&totalLoginLogs).Error != nil ||
		global.DB.Model(&model.Peer{}).Where("last_online_time > ?", onlineSince).Count(&onlinePeers).Error != nil ||
		global.DB.Model(&model.LoginLog{}).Where("created_at > ?", recentSince).Count(&recentLogins).Error != nil {
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to load dashboard statistics")
		return
	}

	// HBBS registrations are independent of API inventory and user login.
	var registeredIDs, onlineIDs *int64
	if raw, err := service.AllService.ServerCmdService.SendCmd(global.Config.Admin.IdServerPort-1, service.PeerCountsCommand()); err == nil {
		registeredIDs, onlineIDs = parsePeerCounts(raw)
	}

	response.Success(c, gin.H{
		"registered_ids": registeredIDs,
		"online_ids":     onlineIDs,
		"total_users":   totalUsers,
		"total_peers":   totalPeers,
		"total_groups":  totalGroups,
		"online_peers":  onlinePeers,
		"total_logins":  totalLoginLogs,
		"recent_logins": recentLogins,
	})
}

// A failed or unsupported HBBS command is unknown, not zero devices.
func parsePeerCounts(raw string) (*int64, *int64) {
	parts := strings.Fields(raw)
	if len(parts) != 2 {
		return nil, nil
	}
	registered, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || registered < 0 {
		return nil, nil
	}
	online, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || online < 0 || online > registered {
		return nil, nil
	}
	return &registered, &online
}

// Unknown or malformed telemetry must never be reported as a measured zero.
func parseRelayValue(raw string) *float64 {
	v := strings.TrimSpace(raw)
	if !strings.HasSuffix(strings.ToLower(v), "mb/s") {
		return nil
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(v[:len(v)-4]), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return nil
	}
	return &n
}

func parseUsageNumber(raw, suffix string) (float64, bool) {
	if !strings.HasSuffix(raw, suffix) {
		return 0, false
	}
	n, err := strconv.ParseFloat(strings.TrimSuffix(raw, suffix), 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0
}

// A successful empty usage response means zero connections. An invalid row
// invalidates the snapshot rather than silently undercounting connections.
func parseRelayUsage(raw string) []usageRow {
	rows := []usageRow{}
	if strings.TrimSpace(raw) == "" {
		return rows
	}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		parts := strings.Fields(line)
		if len(parts) != 6 || !strings.HasSuffix(parts[0], ":") {
			return nil
		}
		ip := strings.TrimSuffix(parts[0], ":")
		if ip == "" || !strings.HasSuffix(parts[1], "s") {
			return nil
		}
		elapsed, err := strconv.ParseInt(strings.TrimSuffix(parts[1], "s"), 10, 64)
		total, totalOK := parseUsageNumber(parts[2], "MB")
		highest, highestOK := parseUsageNumber(parts[3], "kb/s")
		avg, avgOK := parseUsageNumber(parts[4], "kb/s")
		speed, speedOK := parseUsageNumber(parts[5], "kb/s")
		if err != nil || elapsed < 0 || !totalOK || !highestOK || !avgOK || !speedOK {
			return nil
		}
		rows = append(rows, usageRow{IP: ip, Time: elapsed, Total: total, Highest: highest, Avg: avg, Speed: speed})
	}
	return rows
}

type usageRow struct {
	IP      string  `json:"ip"`
	Time    int64   `json:"time"`
	Total   float64 `json:"total"`
	Highest float64 `json:"highest"`
	Avg     float64 `json:"avg"`
	Speed   float64 `json:"speed"`
}

// databaseReachable checks the configured API database, not the HBBS store.
func databaseReachable(ctx context.Context, db *gorm.DB) bool {
	if db == nil {
		return false
	}
	sqlDB, err := db.DB()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return sqlDB.PingContext(ctx) == nil
}

// Health returns the current RustDesk server health and bandwidth summary.
// @Tags Dashboard
// @Summary Get server health
// @Description Authenticated server health and bandwidth data for the admin dashboard.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/dashboard/health [get]
// @Security token
func (ct *Dashboard) Health(c *gin.Context) {
	idPort := global.Config.Admin.IdServerPort - 1
	relayPort := global.Config.Admin.RelayServerPort
	svc := service.AllService.ServerCmdService

	var (
		wg                                            sync.WaitGroup
		idOnline, relayOnline, usageOK, databaseOnline bool
		usageRaw, totalBWRaw, singleBWRaw, limitRaw     string
	)

	run := func(port int, command service.ServerCommand, ok *bool, out *string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.SendCmd(port, command)
			if ok != nil {
				*ok = err == nil
			}
			if out != nil && err == nil {
				*out = res
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		databaseOnline = databaseReachable(c.Request.Context(), global.DB)
	}()

	run(idPort, service.IdHelpCommand(), &idOnline, nil)
	run(relayPort, service.RelayHelpCommand(), &relayOnline, nil)
	run(relayPort, service.RelayUsageCommand(), &usageOK, &usageRaw)
	run(relayPort, service.RelayTotalBandwidthCommand(), nil, &totalBWRaw)
	run(relayPort, service.RelaySingleBandwidthCommand(), nil, &singleBWRaw)
	run(relayPort, service.RelayLimitSpeedCommand(), nil, &limitRaw)

	wg.Wait()

	var usage []usageRow
	var activeConns *int
	var currentTotalKbps, currentPeakKbps *float64
	if usageOK {
		usage = parseRelayUsage(usageRaw)
		if usage != nil {
			count, total, peak := len(usage), 0.0, 0.0
			for _, row := range usage {
				total += row.Speed
				if row.Speed > peak {
					peak = row.Speed
				}
			}
			if math.IsInf(total, 0) {
				usage = nil
			} else {
				activeConns, currentTotalKbps, currentPeakKbps = &count, &total, &peak
				sort.Slice(usage, func(i, j int) bool {
					return usage[i].Total > usage[j].Total
				})
				if len(usage) > 5 {
					usage = usage[:5]
				}
			}
		}
	}

	response.Success(c, gin.H{
		"id_server": gin.H{
			"online": idOnline,
			"port":   idPort,
		},
		"relay_server": gin.H{
			"online": relayOnline,
			"port":   relayPort,
		},
		"database":           gin.H{"online": databaseOnline},
		"usage":              usage,
		"active_connections": activeConns,
		"current_total_kbps": currentTotalKbps,
		"current_peak_kbps":  currentPeakKbps,
		"total_bandwidth":    parseRelayValue(totalBWRaw),
		"single_bandwidth":   parseRelayValue(singleBWRaw),
		"limit_speed":        parseRelayValue(limitRaw),
	})
}

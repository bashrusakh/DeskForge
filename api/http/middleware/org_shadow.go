package middleware

import (
	"sort"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/routeclass"
	"rustdesk-server/api/service"
)

const (
	orgShadowLogInterval = time.Second
	orgShadowMaxKeys     = 256
)

type orgShadowCounters struct {
	Requests              uint64
	RowsWouldFilter       uint64
	RoutesWithoutScope    uint64
	UnexpectedDivergences uint64
}

type orgShadowCell struct {
	RouteClass string
	ScopeKind  string
	Route      string
	orgShadowCounters
}

// OrgShadowCellSnapshot is one bounded aggregate cell of the stage-2 shadow
// collector.
type OrgShadowCellSnapshot struct {
	RouteClass            string
	ScopeKind             string
	Route                 string
	Requests              uint64
	RowsWouldFilter       uint64
	RoutesWithoutScope    uint64
	UnexpectedDivergences uint64
}

// OrgShadowSnapshot is the aggregate shadow view for tests and diagnostics.
type OrgShadowSnapshot struct {
	Requests              uint64
	RowsWouldFilter       uint64
	RoutesWithoutScope    uint64
	UnexpectedDivergences uint64
	Cells                 []OrgShadowCellSnapshot
}

var orgShadowState struct {
	mu          sync.Mutex
	cells       map[string]*orgShadowCell
	lastLogged  map[string]time.Time
	requests    uint64
	rowsFilter  uint64
	without     uint64
	divergences uint64
}

// ResetOrganizationShadow clears the process-lifetime shadow counters. It is
// used by tests; production never needs a reset.
func ResetOrganizationShadow() {
	orgShadowState.mu.Lock()
	defer orgShadowState.mu.Unlock()
	orgShadowState.cells = nil
	orgShadowState.lastLogged = nil
	orgShadowState.requests = 0
	orgShadowState.rowsFilter = 0
	orgShadowState.without = 0
	orgShadowState.divergences = 0
}

// OrganizationShadowSnapshot returns a deterministic copy of the shadow
// counters.
func OrganizationShadowSnapshot() OrgShadowSnapshot {
	orgShadowState.mu.Lock()
	defer orgShadowState.mu.Unlock()
	snapshot := OrgShadowSnapshot{
		Requests:              orgShadowState.requests,
		RowsWouldFilter:       orgShadowState.rowsFilter,
		RoutesWithoutScope:    orgShadowState.without,
		UnexpectedDivergences: orgShadowState.divergences,
		Cells:                 make([]OrgShadowCellSnapshot, 0, len(orgShadowState.cells)),
	}
	for _, cell := range orgShadowState.cells {
		snapshot.Cells = append(snapshot.Cells, OrgShadowCellSnapshot{
			RouteClass:            cell.RouteClass,
			ScopeKind:             cell.ScopeKind,
			Route:                 cell.Route,
			Requests:              cell.Requests,
			RowsWouldFilter:       cell.RowsWouldFilter,
			RoutesWithoutScope:    cell.RoutesWithoutScope,
			UnexpectedDivergences: cell.UnexpectedDivergences,
		})
	}
	sort.Slice(snapshot.Cells, func(i, j int) bool {
		if snapshot.Cells[i].RouteClass != snapshot.Cells[j].RouteClass {
			return snapshot.Cells[i].RouteClass < snapshot.Cells[j].RouteClass
		}
		if snapshot.Cells[i].ScopeKind != snapshot.Cells[j].ScopeKind {
			return snapshot.Cells[i].ScopeKind < snapshot.Cells[j].ScopeKind
		}
		return snapshot.Cells[i].Route < snapshot.Cells[j].Route
	})
	return snapshot
}

// OrgShadow records aggregate route-class and scope-kind counts for
// authenticated requests while the organization feature is off. A classified
// device API token bound to an organization is recorded with scope kind org;
// a legacy token without an organization keeps scope kind none. It never
// changes a request outcome and logs only fixed route templates and aggregate
// counters; no usernames, organization names, tokens, IPs, bodies, raw URLs or
// query parameters enter the collector or its log lines.
func OrgShadow() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !global.Config.App.OrganizationsEnabled {
			recordOrganizationShadow(c)
		}
		c.Next()
	}
}

func organizationShadowScopeKind(c *gin.Context) string {
	if service.AllService == nil {
		return service.ScopeKindInvalid
	}
	if token := service.AllService.DeviceTokenService.CurDeviceToken(c); token != nil {
		if token.OrganizationId > 0 {
			return service.ScopeKindOrg
		}
		return service.ScopeKindNone
	}
	if service.DB == nil {
		return service.ScopeKindInvalid
	}
	user := service.AllService.UserService.CurUser(c)
	if user == nil || user.Id == 0 {
		return service.ScopeKindInvalid
	}
	scope, err := service.ResolvePrincipalScope(service.DB.WithContext(c.Request.Context()), user.Id)
	if err != nil {
		return service.ScopeKindInvalid
	}
	return scope.Kind()
}

func recordOrganizationShadow(c *gin.Context) {
	if global.Config.App.OrganizationsEnabled {
		return
	}
	class, classified := routeclass.Classify(c.Request.Method, c.FullPath())
	routeName := c.Request.Method + " (unclassified)"
	classString := string(routeclass.ClassUnclassified)
	if classified {
		classString = string(class)
		routeName = c.Request.Method + " " + c.FullPath()
	}
	scopeKind := organizationShadowScopeKind(c)
	var routesWithoutScope uint64
	var divergences uint64
	if !classified {
		routesWithoutScope++
		divergences++
	}
	// The shadow is the flag-off observation control. rows_would_filter stays 0
	// because this probe does not traverse converted scoped handlers; it is not
	// used as Stage 4 isolation proof.
	var rowsWouldFilter uint64
	now := time.Now()

	orgShadowState.mu.Lock()
	if orgShadowState.cells == nil {
		orgShadowState.cells = make(map[string]*orgShadowCell)
	}
	if orgShadowState.lastLogged == nil {
		orgShadowState.lastLogged = make(map[string]time.Time)
	}
	key := classString + "|" + scopeKind + "|" + routeName
	if _, exists := orgShadowState.cells[key]; !exists && len(orgShadowState.cells) >= orgShadowMaxKeys {
		key = classString + "|" + scopeKind + "|*"
		routeName = "*"
	}
	cell := orgShadowState.cells[key]
	if cell == nil {
		cell = &orgShadowCell{RouteClass: classString, ScopeKind: scopeKind, Route: routeName}
		orgShadowState.cells[key] = cell
	}
	cell.Requests++
	cell.RowsWouldFilter += rowsWouldFilter
	cell.RoutesWithoutScope += routesWithoutScope
	cell.UnexpectedDivergences += divergences
	orgShadowState.requests++
	orgShadowState.rowsFilter += rowsWouldFilter
	orgShadowState.without += routesWithoutScope
	orgShadowState.divergences += divergences
	last := orgShadowState.lastLogged[key]
	shouldLog := global.Logger != nil && (last.IsZero() || now.Sub(last) >= orgShadowLogInterval)
	if shouldLog {
		orgShadowState.lastLogged[key] = now
	}
	logCell := *cell
	orgShadowState.mu.Unlock()

	if shouldLog {
		global.Logger.Info("organization shadow",
			"route_class", logCell.RouteClass,
			"scope_kind", logCell.ScopeKind,
			"route", logCell.Route,
			"requests", logCell.Requests,
			"rows_would_filter", logCell.RowsWouldFilter,
			"routes_without_scope", logCell.RoutesWithoutScope,
			"unexpected_divergences", logCell.UnexpectedDivergences,
		)
	}
}

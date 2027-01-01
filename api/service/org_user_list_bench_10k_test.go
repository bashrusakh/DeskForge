package service

// BenchmarkOrgUserList10k measures ListOrgUsersChecked for one organization
// with 10,000 enabled self-service org_member accounts.
//
// The setup creates a temporary SQLite database in WAL mode and seeds the
// target organization plus decoy rows in a second organization, organization
// 0, and target-organization rows that the member predicate must exclude. Each
// sub-benchmark times page 1 of the directory with the controller's default
// username ordering (id tie-break); the second also applies the controller's
// username LIKE filter. A GORM logger counts SQL statements and reports
// queries/op beside ns/op; the expected path is 3 statements: load the enabled
// organization, count members, and select the page.
//
// Scope and limitations: one organization with 10,000 synthetic users on a
// local SQLite/WAL file, read-only first-page queries, no MySQL/PostgreSQL or
// concurrent writers. This is a reproducible regression signal, not an SLA.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
)

const (
	orgListBenchUserCount    = 10_000
	orgListBenchPageSize     = 50
	orgListBenchFilter       = "bench-user-000"
	orgListBenchFiltered     = 100
	orgListBenchDecoyCount   = 100
	orgListBenchQueriesPerOp = 3
)

// orgListBenchOrganization is the minimal organizations table used by the
// benchmark, matching the columns read by loadEnabledOrganization.
type orgListBenchOrganization struct {
	Id        uint                  `gorm:"primaryKey"`
	Name      string                `gorm:"size:128;default:'';not null"`
	Status    int                   `gorm:"default:1;not null;index:idx_organizations_status"`
	SeatLimit int                   `gorm:"default:0;not null"`
	CreatedAt custom_types.AutoTime `gorm:"type:timestamp;"`
	UpdatedAt custom_types.AutoTime `gorm:"type:timestamp;"`
}

func (orgListBenchOrganization) TableName() string { return "organizations" }

// orgListBenchUser is the minimal users table needed by ListOrgUsersChecked:
// the identity/display columns plus the scope and organization-role columns.
type orgListBenchUser struct {
	Id             uint                  `gorm:"primaryKey"`
	Username       string                `gorm:"default:'';not null;uniqueIndex"`
	Email          string                `gorm:"default:'';not null;index"`
	Nickname       string                `gorm:"default:'';not null"`
	Role           model.Role            `gorm:"type:varchar(32);default:'self-service';not null;index"`
	OrganizationId uint                  `gorm:"column:organization_id;default:0;not null;index:idx_users_org;index:idx_users_org_role,priority:1;index:idx_users_org_status,priority:1;index:idx_users_org_role_status,priority:1"`
	OrgRole        string                `gorm:"column:org_role;type:varchar(32);default:'';not null;index:idx_users_org_role,priority:2;index:idx_users_org_role_status,priority:2"`
	Status         model.StatusCode      `gorm:"default:1;not null;index:idx_users_org_status,priority:2;index:idx_users_org_role_status,priority:3"`
	CreatedAt      custom_types.AutoTime `gorm:"type:timestamp;"`
	UpdatedAt      custom_types.AutoTime `gorm:"type:timestamp;"`
}

func (orgListBenchUser) TableName() string { return "users" }

// orgListBenchCountingLogger counts every statement GORM traces.
type orgListBenchCountingLogger struct {
	logger.Interface
	count *atomic.Int64
}

func (l orgListBenchCountingLogger) Trace(_ context.Context, _ time.Time, _ func() (string, int64), _ error) {
	l.count.Add(1)
}

func setupOrgUserListBench10k(b *testing.B) (*gorm.DB, uint, *atomic.Int64) {
	b.Helper()
	var count atomic.Int64
	counting := orgListBenchCountingLogger{
		Interface: logger.Default.LogMode(logger.Silent),
		count:     &count,
	}
	dbPath := filepath.Join(b.TempDir(), "org-user-list.db") +
		"?_txlock=immediate&_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL"
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: counting})
	if err != nil {
		b.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		b.Fatalf("get sqlite handle: %v", err)
	}
	b.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&orgListBenchOrganization{}, &orgListBenchUser{}); err != nil {
		b.Fatalf("migrate organization user tables: %v", err)
	}

	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stamped := custom_types.AutoTime(baseTime)
	target := orgListBenchOrganization{
		Name:      "Benchmark Target",
		Status:    model.OrganizationStatusEnabled,
		CreatedAt: stamped,
		UpdatedAt: stamped,
	}
	if err := db.Create(&target).Error; err != nil {
		b.Fatalf("create target organization: %v", err)
	}
	other := orgListBenchOrganization{
		Name:      "Benchmark Foreign",
		Status:    model.OrganizationStatusEnabled,
		CreatedAt: stamped,
		UpdatedAt: stamped,
	}
	if err := db.Create(&other).Error; err != nil {
		b.Fatalf("create foreign organization: %v", err)
	}

	nicknames := []string{"Ada", "Grace", "Linus", "Margaret", "Ken", "Barbara", "Dennis", "Frances"}
	rows := make([]orgListBenchUser, 0, orgListBenchUserCount+2*orgListBenchDecoyCount+4)
	for i := 0; i < orgListBenchUserCount; i++ {
		// Permute usernames so page order differs from insertion/id order.
		slot := (i * 7919) % orgListBenchUserCount
		created := baseTime.Add(time.Duration((slot*37)%(24*60)) * time.Minute)
		rows = append(rows, orgListBenchUser{
			Username:       fmt.Sprintf("bench-user-%05d", slot),
			Email:          fmt.Sprintf("bench.user.%05d@example.test", slot),
			Nickname:       fmt.Sprintf("%s member %05d", nicknames[i%len(nicknames)], slot),
			Role:           model.RoleSelfService,
			OrganizationId: target.Id,
			OrgRole:        model.OrgRoleMember,
			Status:         model.COMMON_STATUS_ENABLE,
			CreatedAt:      custom_types.AutoTime(created),
			UpdatedAt:      custom_types.AutoTime(created.Add(time.Hour)),
		})
	}
	for i := 0; i < orgListBenchDecoyCount; i++ {
		created := custom_types.AutoTime(baseTime.Add(time.Duration(i) * time.Minute))
		for _, decoy := range []struct {
			username string
			email    string
			nickname string
			orgID    uint
		}{
			{"decoy-org", "decoy.org", "Foreign member", other.Id},
			{"decoy-zero", "decoy.zero", "Unscoped member", 0},
		} {
			rows = append(rows, orgListBenchUser{
				Username:       fmt.Sprintf("%s-%05d", decoy.username, i),
				Email:          fmt.Sprintf("%s.%05d@example.test", decoy.email, i),
				Nickname:       fmt.Sprintf("%s %05d", decoy.nickname, i),
				Role:           model.RoleSelfService,
				OrganizationId: decoy.orgID,
				OrgRole:        model.OrgRoleMember,
				Status:         model.COMMON_STATUS_ENABLE,
				CreatedAt:      created,
				UpdatedAt:      created,
			})
		}
	}
	for _, decoy := range []struct {
		username string
		role     model.Role
		orgRole  string
	}{
		{"decoy-target-admin", model.RoleAdmin, model.OrgRoleAdmin},
		{"decoy-target-operator", model.RoleOperator, model.OrgRoleOperator},
		{"decoy-target-auditor", model.RoleAuditor, model.OrgRoleAuditor},
		{"decoy-invalid-role", model.RoleSelfService, "owner"},
	} {
		rows = append(rows, orgListBenchUser{
			Username:       decoy.username,
			Email:          decoy.username + "@example.test",
			Nickname:       "Target decoy " + decoy.username,
			Role:           decoy.role,
			OrganizationId: target.Id,
			OrgRole:        decoy.orgRole,
			Status:         model.COMMON_STATUS_ENABLE,
			CreatedAt:      stamped,
			UpdatedAt:      stamped,
		})
	}
	if err := db.CreateInBatches(rows, 500).Error; err != nil {
		b.Fatalf("insert %d organization user rows: %v", len(rows), err)
	}
	return db, target.Id, &count
}

// orgListBenchOrder mirrors the controller's default UserQuery ordering:
// username ascending with the id tie-break.
func orgListBenchOrder() clause.OrderBy {
	return clause.OrderBy{Columns: []clause.OrderByColumn{
		{Column: clause.Column{Name: "username"}},
		{Column: clause.Column{Name: "id"}},
	}}
}

func runOrgUserListBench(b *testing.B, db *gorm.DB, orgID uint, usernameFilter string, wantTotal int64, count *atomic.Int64) {
	b.Helper()
	scope, err := OrgScope(orgID)
	if err != nil {
		b.Fatalf("organization scope: %v", err)
	}
	order := orgListBenchOrder()
	where := func(tx *gorm.DB) {
		if usernameFilter != "" {
			tx.Where("username like ?", "%"+usernameFilter+"%")
		}
		// The controller also supports an email LIKE filter; this workload
		// exercises the default and username-filter paths only.
		tx.Clauses(order)
	}

	count.Store(0)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := ListOrgUsersChecked(db, scope, 1, orgListBenchPageSize, where)
		queries := count.Load()
		b.StopTimer()
		if err != nil {
			b.Fatalf("list organization users: %v", err)
		}
		if res == nil {
			b.Fatal("list organization users returned nil result")
		}
		if res.Total != wantTotal {
			b.Fatalf("total = %d, want %d", res.Total, wantTotal)
		}
		if len(res.Users) != orgListBenchPageSize {
			b.Fatalf("page len = %d, want %d", len(res.Users), orgListBenchPageSize)
		}
		for index, user := range res.Users {
			if user == nil {
				b.Fatalf("page row %d is nil", index)
			}
			if user.OrganizationId != orgID {
				b.Fatalf("row %q organization_id = %d, want %d", user.Username, user.OrganizationId, orgID)
			}
			if user.Role != model.RoleSelfService || user.OrgRole != model.OrgRoleMember {
				b.Fatalf("row %q role/org_role = %q/%q, want self-service/org_member", user.Username, user.Role, user.OrgRole)
			}
			if !strings.HasPrefix(user.Username, "bench-user-") {
				b.Fatalf("row %q leaked from a decoy row", user.Username)
			}
			if usernameFilter != "" && !strings.Contains(user.Username, usernameFilter) {
				b.Fatalf("row %q does not match filter %q", user.Username, usernameFilter)
			}
			if index > 0 {
				previous := res.Users[index-1]
				if previous.Username > user.Username ||
					(previous.Username == user.Username && previous.Id > user.Id) {
					b.Fatalf("page rows out of username/id order: %q (%d) before %q (%d)",
						previous.Username, previous.Id, user.Username, user.Id)
				}
			}
		}
		if queries != orgListBenchQueriesPerOp {
			b.Fatalf("queries = %d, want %d (load enabled organization + count + page select)",
				queries, orgListBenchQueriesPerOp)
		}
		b.ReportMetric(float64(queries), "queries/op")
		count.Store(0)
		b.StartTimer()
	}
}

func BenchmarkOrgUserList10k(b *testing.B) {
	db, orgID, count := setupOrgUserListBench10k(b)
	b.Run("unfiltered_page1", func(b *testing.B) {
		runOrgUserListBench(b, db, orgID, "", orgListBenchUserCount, count)
	})
	b.Run("username_filter_page1", func(b *testing.B) {
		runOrgUserListBench(b, db, orgID, orgListBenchFilter, orgListBenchFiltered, count)
	})
}

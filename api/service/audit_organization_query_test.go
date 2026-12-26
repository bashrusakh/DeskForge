package service

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// auditQueryCounter counts every statement GORM traces.
type auditQueryCounter struct {
	logger.Interface
	count atomic.Int64
}

func (l *auditQueryCounter) Trace(context.Context, time.Time, func() (string, int64), error) {
	l.count.Add(1)
}

// TestAuditEventOrganizationQueryBudget pins the per-event attribution work:
// the reporter and optional source share one table probe per table and one
// enabled-organization lookup per distinct organization instead of repeating
// both for each lookup.
func TestAuditEventOrganizationQueryBudget(t *testing.T) {
	env := newLoginAuditServiceEnv(t)
	orgA := env.createOrg("Query Org A", 0)
	orgB := env.createOrg("Query Org B", 0)
	memberA := env.createUser("query-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	memberB := env.createUser("query-member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	dgA := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "Query A devices"}
	if err := env.db.Create(dgA).Error; err != nil {
		t.Fatal(err)
	}
	guidReporter := fmt.Sprintf("%032x", 0xB101)
	addPeer := func(id, guid string, mutate func(*model.Peer)) {
		t.Helper()
		peer := &model.Peer{Id: id, Guid: &guid, MatchState: model.PeerMatchStateMatched}
		mutate(peer)
		mustCreatePeer(t, env.db, peer)
	}
	verified := func(ownerID uint) func(*model.Peer) {
		return func(p *model.Peer) {
			p.UserId = ownerID
			p.AssignmentState = model.PeerAssignmentStateVerified
		}
	}
	addPeer("query-reporter", guidReporter, verified(memberA.Id))
	addPeer("query-source-a", fmt.Sprintf("%032x", 0xB102), verified(memberA.Id))
	addPeer("query-source-b", fmt.Sprintf("%032x", 0xB103), verified(memberB.Id))
	addPeer("query-source-group-a", fmt.Sprintf("%032x", 0xB104), func(p *model.Peer) { p.GroupId = dgA.Id })
	dupID := "query-source-dup"
	for _, guid := range []string{fmt.Sprintf("%032x", 0xB105), fmt.Sprintf("%032x", 0xB106)} {
		addPeer(dupID, guid, verified(memberA.Id))
	}

	counter := &auditQueryCounter{Interface: logger.Default.LogMode(logger.Silent)}
	env.db.Config.Logger = counter
	audits := &AuditService{}
	connUUID := projectionBase64Uuid(0x71)
	cases := []struct {
		name    string
		file    bool
		from    string
		wantOrg uint
		max     int64
	}{
		{"connection same organization source", false, "query-source-a", orgA.Id, 8},
		{"connection cross organization source", false, "query-source-b", 0, 9},
		{"connection duplicate same-organization source", false, dupID, orgA.Id, 8},
		{"file same organization group source", true, "query-source-group-a", orgA.Id, 8},
		{"file cross organization source", true, "query-source-b", 0, 9},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			counter.count.Store(0)
			var err error
			if tc.file {
				err = audits.RecordAuditFile(&model.AuditFile{
					PeerId: "target", FromPeer: tc.from, Path: "/tmp/budget", Info: "{}",
					Uuid: "budget-file", ConnId: int64(200 + i), Nonce: fmt.Sprintf("budget-file-%d", i),
					RegistrationGuid: &guidReporter, Source: model.AuditSourceClient,
				})
			} else {
				err = audits.RecordAuditConn(&model.AuditConn{
					Action: model.AuditActionNew, ConnId: int64(100 + i), PeerId: "target",
					Uuid: connUUID, FromPeer: tc.from, Nonce: fmt.Sprintf("budget-conn-%d", i),
					RegistrationGuid: &guidReporter, Source: model.AuditSourceClient,
				})
			}
			if err != nil {
				t.Fatalf("record event: %v", err)
			}
			queries := counter.count.Load()
			t.Logf("%s query count = %d (max %d)", tc.name, queries, tc.max)
			if queries > tc.max {
				t.Fatalf("%s used %d queries, want <= %d", tc.name, queries, tc.max)
			}
			if tc.file {
				var row model.AuditFile
				if err := env.db.Where("nonce = ?", fmt.Sprintf("budget-file-%d", i)).First(&row).Error; err != nil {
					t.Fatal(err)
				}
				if row.OrganizationId != tc.wantOrg {
					t.Fatalf("%s organization = %d, want %d", tc.name, row.OrganizationId, tc.wantOrg)
				}
			} else {
				var row model.AuditConn
				if err := env.db.Where("nonce = ?", fmt.Sprintf("budget-conn-%d", i)).First(&row).Error; err != nil {
					t.Fatal(err)
				}
				if row.OrganizationId != tc.wantOrg {
					t.Fatalf("%s organization = %d, want %d", tc.name, row.OrganizationId, tc.wantOrg)
				}
			}
		})
	}
}

// TestAuditOrganizationMissingTablesAttribution pins compact-fixture behavior:
// absent peer/organization tables attribute 0 without issuing a failing query
// (which would abort an enclosing PostgreSQL transaction).
func TestAuditOrganizationMissingTablesAttribution(t *testing.T) {
	t.Run("missing organization table", func(t *testing.T) {
		env := newLoginAuditServiceEnv(t)
		org := env.createOrg("Missing Org Table", 0)
		member := env.createUser("missing-org-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		guid := fmt.Sprintf("%032x", 0xB201)
		mustCreatePeer(t, env.db, &model.Peer{
			Id: "missing-org-reporter", Guid: &guid, MatchState: model.PeerMatchStateMatched,
			UserId: member.Id, AssignmentState: model.PeerAssignmentStateVerified,
		})
		if err := env.db.Migrator().DropTable(&model.Organization{}); err != nil {
			t.Fatalf("drop organization table: %v", err)
		}
		err := env.db.Transaction(func(tx *gorm.DB) error {
			got, err := auditEventOrganization(tx, &guid, "")
			if err != nil {
				return err
			}
			if got != 0 {
				return fmt.Errorf("organization attribution = %d, want 0", got)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("missing organization table attribution: %v", err)
		}
		if err := (&AuditService{}).RecordAuditConn(&model.AuditConn{
			Action: model.AuditActionNew, ConnId: 1, PeerId: "target",
			Uuid: projectionBase64Uuid(0x72), RegistrationGuid: &guid,
			Nonce: "missing-org-table", Source: model.AuditSourceClient,
		}); err != nil {
			t.Fatalf("record audit conn with missing organization table: %v", err)
		}
		var stored model.AuditConn
		if err := env.db.Where("nonce = ?", "missing-org-table").First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.OrganizationId != 0 {
			t.Fatalf("missing organization table row organization = %d, want 0", stored.OrganizationId)
		}
	})

	t.Run("missing peer tables", func(t *testing.T) {
		env := newLoginAuditServiceEnv(t)
		for _, table := range []any{&model.Peer{}, &model.User{}, &model.DeviceGroup{}} {
			if env.db.Migrator().HasTable(table) {
				if err := env.db.Migrator().DropTable(table); err != nil {
					t.Fatalf("drop table %T: %v", table, err)
				}
			}
		}
		guid := fmt.Sprintf("%032x", 0xB202)
		err := env.db.Transaction(func(tx *gorm.DB) error {
			got, err := auditEventOrganization(tx, &guid, "missing-source")
			if err != nil {
				return err
			}
			if got != 0 {
				return fmt.Errorf("organization attribution = %d, want 0", got)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("missing peer table attribution: %v", err)
		}
	})
}

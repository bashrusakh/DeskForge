package service

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// pagingRegistrationSource exercises the pageable-source path:
// ListRegistrations must not be used when the source can page directly.
type pagingRegistrationSource struct {
	page func(offset, limit int) (*PeerRegistrationPage, error)
}

func (p pagingRegistrationSource) ListRegistrations() ([]PeerRegistration, error) {
	return nil, errors.New("ListRegistrations must not be called for a pageable source")
}

func (p pagingRegistrationSource) listRegistrationPage(offset, limit int) (*PeerRegistrationPage, error) {
	return p.page(offset, limit)
}

// confirmingRegistrationSource controls the point read independently of the
// paged snapshot, which is what a shifted HBBS window (or an unreachable HBBS)
// looks like.
type confirmingRegistrationSource struct {
	registrations []PeerRegistration
	get           func(guid string) (*PeerRegistration, error)
}

func (c confirmingRegistrationSource) ListRegistrations() ([]PeerRegistration, error) {
	return c.registrations, nil
}

func (c confirmingRegistrationSource) GetRegistration(guid string) (*PeerRegistration, error) {
	return c.get(guid)
}

func guidPtr(guid string) *string {
	return &guid
}

func statusPtr(status int) *int {
	return &status
}

// testPeerSnapshot is the fixed instant every sync test classifies presence
// at, so a second run over the same snapshot is exactly idempotent.
const testPeerSnapshot int64 = 1_700_000_000

func runPeerSync(t *testing.T, db *gorm.DB, source RegistrationSource) PeerSyncReport {
	t.Helper()
	return runPeerSyncAt(t, db, source, testPeerSnapshot)
}

func runPeerSyncAt(t *testing.T, db *gorm.DB, source RegistrationSource, snapshot int64) PeerSyncReport {
	t.Helper()
	report, err := syncPeerProjectionAt(db, source, snapshot)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return report
}

func countPeers(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.Peer{}).Count(&count).Error; err != nil {
		t.Fatalf("count peers: %v", err)
	}
	return count
}

// countPeerWrites registers statement counters for the peers table and returns
// a reader for them. It proves a run performed no INSERT/UPDATE on a peer row,
// which row comparison alone cannot (UpdateColumns never changes timestamps).
// The presence singleton is a separate row and is not counted.
func countPeerWrites(t *testing.T, db *gorm.DB) func() (creates, updates int) {
	t.Helper()
	var creates, updates int
	isPeerRow := func(tx *gorm.DB) bool {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		return table == "peers"
	}
	if err := db.Callback().Create().Before("gorm:create").Register("test:count_creates", func(tx *gorm.DB) {
		if isPeerRow(tx) {
			creates++
		}
	}); err != nil {
		t.Fatalf("register create counter: %v", err)
	}
	if err := db.Callback().Update().Before("gorm:update").Register("test:count_updates", func(tx *gorm.DB) {
		if isPeerRow(tx) {
			updates++
		}
	}); err != nil {
		t.Fatalf("register update counter: %v", err)
	}
	return func() (int, int) { return creates, updates }
}

func TestSyncPeerProjectionCreatesMatchedRow(t *testing.T) {
	db := newPeerProjectionDB(t)
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x51), Id: "100", Uuid: projectionHexUuid(51), Online: true, LastSeen: 123},
	}}
	report := runPeerSync(t, db, source)
	if report.Registrations != 1 || report.Created != 1 ||
		report.Updated != 0 || report.Gone != 0 || report.Unchanged != 0 {
		t.Fatalf("report = %+v", report)
	}
	var rows []model.Peer
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load peers: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := rows[0]
	assertPeerProjection(t, got, projectionGuid(0x51), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
	if got.Id != "100" || got.Uuid != projectionBase64Uuid(51) {
		t.Fatalf("identity = %q/%q, want base64 stored representation", got.Id, got.Uuid)
	}
	if !got.HbbsOnline || got.LastHbbsSeen != 123 {
		t.Fatalf("presence = %+v, want the HBBS online flag and last_seen", got)
	}
	if got.UserId != 0 || got.GroupId != 0 || got.Alias != "" || got.Hostname != "" ||
		got.Username != "" || got.Cpu != "" || got.Os != "" || got.Memory != "" ||
		got.Version != "" || got.LastOnlineTime != 0 || got.LastOnlineIp != "" {
		t.Fatalf("inserted row carries inventory: %+v", got)
	}
}

func TestSyncPeerProjectionFollowsGuid(t *testing.T) {
	t.Run("id change", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionHexUuid(52),
			Guid: guidPtr(projectionGuid(0x52)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		report := runPeerSync(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x52), Id: "200", Uuid: projectionHexUuid(52)},
		}})
		if report.Updated != 1 || report.Created != 0 || report.Gone != 0 || report.Unchanged != 0 {
			t.Fatalf("report = %+v", report)
		}
		if got := loadPeer(t, db, peer.RowId); got.Id != "200" {
			t.Fatalf("id = %q, want the HBBS id 200", got.Id)
		}
		if count := countPeers(t, db); count != 1 {
			t.Fatalf("peer count = %d, want the same row updated in place", count)
		}
	})

	t.Run("uuid representation", func(t *testing.T) {
		cases := []struct {
			name       string
			stored     string
			registered string
			want       string
			wantUpdate int
		}{
			{
				name:       "equal bytes base64 untouched",
				stored:     projectionBase64Uuid(53),
				registered: projectionHexUuid(53),
				want:       projectionBase64Uuid(53),
			},
			{
				name:       "equal bytes legacy hex untouched",
				stored:     projectionHexUuid(53),
				registered: strings.ToUpper(projectionHexUuid(53)),
				want:       projectionHexUuid(53),
			},
			{
				name:       "changed bytes written as base64",
				stored:     projectionBase64Uuid(53),
				registered: projectionHexUuid(73),
				want:       projectionBase64Uuid(73),
				wantUpdate: 1,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db := newPeerProjectionDB(t)
				peer := &model.Peer{
					Id: "100", Uuid: tc.stored,
					Guid: guidPtr(projectionGuid(0x53)), MatchState: model.PeerMatchStateMatched,
					// A confirmed status keeps this subtest about the UUID representation.
					HbbsStatus: statusPtr(0), HbbsStatusAt: testPeerSnapshot,
				}
				mustCreatePeer(t, db, peer)
				report := runPeerSync(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
					{Guid: projectionGuid(0x53), Id: "100", Uuid: tc.registered},
				}})
				if report.Updated != tc.wantUpdate || report.Presence != 0 {
					t.Fatalf("report = %+v", report)
				}
				if got := loadPeer(t, db, peer.RowId); got.Uuid != tc.want {
					t.Fatalf("uuid = %q, want %q", got.Uuid, tc.want)
				}
			})
		}
	})
}

func TestSyncPeerProjectionPreservesManagedFields(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(54),
		Guid: guidPtr(projectionGuid(0x54)), MatchState: model.PeerMatchStateMatched,
		QuarantineReason: PeerQuarantineReasonUnregistered,
		AssignmentState:  model.PeerAssignmentStateVerified,
		UserId:           7, GroupId: 3, Alias: "alias", Hostname: "host", Username: "user",
		Cpu: "cpu", Os: "os", Memory: "mem", Version: "1.0",
		LastOnlineTime: 1234, LastOnlineIp: "192.0.2.1",
	}
	mustCreatePeer(t, db, peer)
	before := loadPeer(t, db, peer.RowId)

	runPeerSync(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x54), Id: "100", Uuid: projectionHexUuid(54)},
	}})

	got := loadPeer(t, db, peer.RowId)
	assertPeerProjection(t, got, projectionGuid(0x54), model.PeerMatchStateMatched, "", model.PeerAssignmentStateVerified)
	if got.UserId != 7 || got.GroupId != 3 || got.Alias != "alias" || got.Hostname != "host" ||
		got.Username != "user" || got.Cpu != "cpu" || got.Os != "os" || got.Memory != "mem" ||
		got.Version != "1.0" || got.LastOnlineTime != 1234 || got.LastOnlineIp != "192.0.2.1" {
		t.Fatalf("managed fields changed: %+v", got)
	}
	if !time.Time(got.UpdatedAt).Equal(time.Time(before.UpdatedAt)) {
		t.Fatalf("updated_at changed from %v to %v", before.UpdatedAt, got.UpdatedAt)
	}
	if got.Uuid != peer.Uuid {
		t.Fatalf("uuid = %q, want the stored client representation %q kept", got.Uuid, peer.Uuid)
	}
}

func TestSyncPeerProjectionRegistrationGone(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := &model.Peer{
		Id: "100", Uuid: projectionHexUuid(55),
		Guid: guidPtr(projectionGuid(0x55)), MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
		UserId:          3, GroupId: 2, Alias: "alias", Hostname: "host", LastOnlineTime: 99,
	}
	mustCreatePeer(t, db, peer)

	report := runPeerSync(t, db, fakeRegistrationSource{})
	if report.Gone != 1 || report.Unchanged != 0 {
		t.Fatalf("report = %+v", report)
	}
	gone := loadPeer(t, db, peer.RowId)
	if gone.MatchState != model.PeerMatchStateRegistrationGone {
		t.Fatalf("match state = %d, want registration_gone", gone.MatchState)
	}
	if gone.Guid == nil || *gone.Guid != projectionGuid(0x55) {
		t.Fatalf("guid = %v, want the registration GUID kept", gone.Guid)
	}
	if gone.Id != "100" || gone.Uuid != projectionHexUuid(55) || gone.UserId != 3 ||
		gone.GroupId != 2 || gone.Alias != "alias" || gone.Hostname != "host" ||
		gone.LastOnlineTime != 99 || gone.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("metadata changed when marking gone: %+v", gone)
	}

	// The same GUID in a later complete snapshot reverses the state.
	report = runPeerSync(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x55), Id: "100", Uuid: projectionHexUuid(55)},
	}})
	if report.Updated != 1 || report.Gone != 0 || report.Created != 0 {
		t.Fatalf("restore report = %+v", report)
	}
	restored := loadPeer(t, db, peer.RowId)
	if restored.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("match state = %d, want matched after re-appearance", restored.MatchState)
	}
	if restored.AssignmentState != model.PeerAssignmentStateVerified || restored.UserId != 3 {
		t.Fatalf("restore changed management fields: %+v", restored)
	}
}

func TestSyncPeerProjectionBatchedGoneGuard(t *testing.T) {
	db := newPeerProjectionDB(t)
	guarded := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(91), Guid: guidPtr(projectionGuid(0x91)),
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		UserId: 5, Alias: "guarded", HbbsOnline: true, LastHbbsSeen: 77, HbbsStatus: statusPtr(1), HbbsStatusAt: testPeerSnapshot,
	}
	marked := &model.Peer{
		Id: "200", Uuid: projectionBase64Uuid(92), Guid: guidPtr(projectionGuid(0x92)),
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		UserId: 6, Alias: "marked", HbbsOnline: true, LastHbbsSeen: 88, HbbsStatus: statusPtr(1), HbbsStatusAt: testPeerSnapshot,
	}
	mustCreatePeer(t, db, guarded)
	mustCreatePeer(t, db, marked)

	// Change the guarded row's GUID between the table pass and the batched gone
	// UPDATE: its per-row (row_id, guid) guard must skip it.
	newGuid := projectionGuid(0x93)
	if err := db.Callback().Update().Before("gorm:update").Register("test:change_guid_before_gone_mark", func(tx *gorm.DB) {
		if updates, ok := tx.Statement.Dest.(map[string]any); !ok || updates["match_state"] != model.PeerMatchStateRegistrationGone {
			return
		}
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"UPDATE peers SET guid = ? WHERE row_id = ?", newGuid, guarded.RowId); err != nil {
			t.Errorf("simulate GUID change: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	writes := countPeerWrites(t, db)
	report := runPeerSync(t, db, fakeRegistrationSource{})
	if report.Gone != 1 || report.Unchanged+report.Updated+report.Created+report.Presence != 0 {
		t.Fatalf("report = %+v, want only the matching guard counted gone", report)
	}
	if _, updates := writes(); updates != 1 {
		t.Fatalf("peer UPDATE statements = %d, want one batched absent update", updates)
	}
	kept := loadPeer(t, db, guarded.RowId)
	if kept.Guid == nil || *kept.Guid != newGuid || kept.MatchState != model.PeerMatchStateMatched || !kept.HbbsOnline ||
		kept.LastHbbsSeen != 77 || kept.AssignmentState != model.PeerAssignmentStateVerified || kept.UserId != 5 || kept.Alias != "guarded" {
		t.Fatalf("changed-GUID row changed by guarded update: %+v", kept)
	}
	gone := loadPeer(t, db, marked.RowId)
	if gone.MatchState != model.PeerMatchStateRegistrationGone || gone.HbbsOnline || gone.LastHbbsSeen != 0 ||
		gone.HbbsStatus != nil || gone.HbbsStatusAt != 0 || gone.Guid == nil || *gone.Guid != projectionGuid(0x92) ||
		gone.Id != "200" || gone.Uuid != projectionBase64Uuid(92) ||
		gone.AssignmentState != model.PeerAssignmentStateVerified || gone.UserId != 6 || gone.Alias != "marked" {
		t.Fatalf("gone row projection or metadata changed: %+v", gone)
	}
}

func TestSyncPeerProjectionConfirmsAbsenceBeforeMarkingGone(t *testing.T) {
	t.Run("shifted snapshot keeps a live registration", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "stale", Uuid: projectionBase64Uuid(80),
			Guid: guidPtr(projectionGuid(0x80)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		// The snapshot's window shifted and contains another registration,
		// not this one.
		source := confirmingRegistrationSource{
			registrations: []PeerRegistration{
				{Guid: projectionGuid(0x8a), Id: "200", Uuid: projectionHexUuid(90)},
			},
			get: func(guid string) (*PeerRegistration, error) {
				if guid != projectionGuid(0x80) {
					return nil, fmt.Errorf("point read for %q, want %q", guid, projectionGuid(0x80))
				}
				return &PeerRegistration{Guid: guid, Id: "100", Uuid: projectionHexUuid(80)}, nil
			},
		}
		report := runPeerSync(t, db, source)
		if report.Gone != 0 || report.Created != 1 || report.Updated != 1 {
			t.Fatalf("report = %+v", report)
		}
		got := loadPeer(t, db, peer.RowId)
		if got.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("live registration marked gone from a shifted window: %+v", got)
		}
		if got.Id != "100" {
			t.Fatalf("id = %q, want the point-read identity applied", got.Id)
		}
	})

	t.Run("empty snapshot does not mass mark", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		rows := []*model.Peer{
			{Id: "100", Uuid: projectionBase64Uuid(81), Guid: guidPtr(projectionGuid(0x81)), MatchState: model.PeerMatchStateMatched},
			{Id: "200", Uuid: projectionBase64Uuid(82), Guid: guidPtr(projectionGuid(0x82)), MatchState: model.PeerMatchStateMatched},
		}
		for _, row := range rows {
			mustCreatePeer(t, db, row)
		}
		// Every GUID omitted from the empty snapshot is still registered.
		source := confirmingRegistrationSource{
			get: func(guid string) (*PeerRegistration, error) {
				return &PeerRegistration{Guid: guid, Id: "100", Uuid: ""}, nil
			},
		}
		report := runPeerSync(t, db, source)
		if report.Gone != 0 {
			t.Fatalf("report = %+v", report)
		}
		for _, row := range rows {
			if got := loadPeer(t, db, row.RowId); got.MatchState != model.PeerMatchStateMatched {
				t.Fatalf("row %d marked gone: %+v", row.RowId, got)
			}
		}
	})

	t.Run("true absence marks gone", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(83),
			Guid: guidPtr(projectionGuid(0x83)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		report := runPeerSync(t, db, confirmingRegistrationSource{
			get: func(guid string) (*PeerRegistration, error) { return nil, ErrPeerNotFound },
		})
		if report.Gone != 1 {
			t.Fatalf("report = %+v", report)
		}
		if got := loadPeer(t, db, peer.RowId); got.MatchState != model.PeerMatchStateRegistrationGone {
			t.Fatalf("match state = %d, want registration_gone", got.MatchState)
		}
	})

	t.Run("point read error marks nothing", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		rows := seedMatchedPeers(t, db, 2)
		writes := countPeerWrites(t, db)
		unreachable := errors.New("hbbs unreachable")
		_, err := SyncPeerProjection(db, confirmingRegistrationSource{
			get: func(guid string) (*PeerRegistration, error) {
				if guid == *rows[0].Guid {
					return nil, ErrPeerNotFound
				}
				return nil, unreachable
			},
		})
		if !errors.Is(err, unreachable) {
			t.Fatalf("error = %v, want the transport failure", err)
		}
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("failed confirmation wrote %d inserts and %d updates", creates, updates)
		}
		for _, row := range rows {
			if got := loadPeer(t, db, row.RowId); got.MatchState != model.PeerMatchStateMatched {
				t.Fatalf("row %d not left matched: %+v", row.RowId, got)
			}
		}
	})

	t.Run("no point read for snapshot GUIDs", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(86),
			Guid: guidPtr(projectionGuid(0x86)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		runPeerSync(t, db, confirmingRegistrationSource{
			registrations: []PeerRegistration{{Guid: projectionGuid(0x86), Id: "100", Uuid: projectionHexUuid(86)}},
			get: func(guid string) (*PeerRegistration, error) {
				t.Errorf("point read for %q, want none for a snapshot GUID", guid)
				return nil, ErrPeerNotFound
			},
		})
	})
}

// seedMatchedPeers creates total matched projection rows with distinct GUIDs.
func seedMatchedPeers(t *testing.T, db *gorm.DB, total int) []*model.Peer {
	t.Helper()
	rows := make([]*model.Peer, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, &model.Peer{
			Id: fmt.Sprintf("row-%d", i), Uuid: projectionBase64Uuid(byte(i + 1)),
			Guid: guidPtr(fmt.Sprintf("%032x", 0x900+i)), MatchState: model.PeerMatchStateMatched,
		})
	}
	if err := db.CreateInBatches(rows, peerProjectionBatchSize).Error; err != nil {
		t.Fatalf("seed peers: %v", err)
	}
	return rows
}

func TestSyncPeerProjectionPointReadAbortsPage(t *testing.T) {
	down := errors.New("hbbs unreachable")
	firstErr, secondErr := errors.New("first row failure"), errors.New("second row failure")
	firstStarted, secondStarted := make(chan struct{}), make(chan struct{})
	cases := []struct {
		name     string
		rows     int
		get      func(string) (*PeerRegistration, error)
		want     error
		wantText string
		bounded  bool
		reads    int64
	}{
		{"nil answer", 2, func(string) (*PeerRegistration, error) { return nil, nil }, ErrPeerResponseMalformed, "", false, -1},
		{"different GUID", 2, func(string) (*PeerRegistration, error) {
			return &PeerRegistration{Guid: projectionGuid(0x99)}, nil
		}, ErrPeerResponseMalformed, "", false, -1},
		{"transport error", 30, func(string) (*PeerRegistration, error) { return nil, down },
			down, "confirm registration by point read", true, -1},
		{"first row error wins", 3, func(guid string) (*PeerRegistration, error) {
			switch guid {
			case fmt.Sprintf("%032x", 0x901):
				close(firstStarted)
				select {
				case <-secondStarted:
				case <-time.After(5 * time.Second):
				}
				return nil, firstErr
			case fmt.Sprintf("%032x", 0x902):
				<-firstStarted
				close(secondStarted)
				return nil, secondErr
			}
			return nil, secondErr
		}, firstErr, "", false, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newPeerProjectionDB(t)
			rows := seedMatchedPeers(t, db, tc.rows)
			writes := countPeerWrites(t, db)
			var reads atomic.Int64
			report, err := syncPeerProjectionAt(db, confirmingRegistrationSource{
				registrations: []PeerRegistration{{Guid: *rows[0].Guid, Id: "snapshot", Uuid: projectionHexUuid(1)}},
				get: func(guid string) (*PeerRegistration, error) {
					reads.Add(1)
					return tc.get(guid)
				},
			}, testPeerSnapshot)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want %q", err, tc.wantText)
			}
			if tc.bounded && (reads.Load() < 1 || reads.Load() > peerSyncConfirmWorkers) {
				t.Fatalf("point reads = %d, want bounded by %d workers, not a page of %d",
					reads.Load(), peerSyncConfirmWorkers, tc.rows)
			}
			if tc.reads >= 0 && reads.Load() != tc.reads {
				t.Fatalf("point reads = %d, want %d", reads.Load(), tc.reads)
			}
			if report != (PeerSyncReport{}) {
				t.Fatalf("failed report = %+v, want empty", report)
			}
			if creates, updates := writes(); creates != 0 || updates != 0 {
				t.Fatalf("failed point read wrote %d inserts and %d updates", creates, updates)
			}
			for _, row := range rows {
				if got := loadPeer(t, db, row.RowId); got.Id != row.Id || got.MatchState != model.PeerMatchStateMatched ||
					got.HbbsOnline || got.LastHbbsSeen != 0 {
					t.Fatalf("row %d changed after an aborted page: %+v", row.RowId, got)
				}
			}
		})
	}
}

func TestSyncPeerProjectionConcurrentPointReads(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 16
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseReads := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseReads)

	rows := make([]*model.Peer, 0, total)
	found := make(map[string]int, total/2)
	for i := 0; i < total; i++ {
		guid := fmt.Sprintf("%032x", 0x200+i)
		rows = append(rows, &model.Peer{
			Id: fmt.Sprintf("old-%d", i), Uuid: projectionBase64Uuid(byte(i + 1)),
			Guid: guidPtr(guid), MatchState: model.PeerMatchStateMatched,
		})
		if i%2 == 0 {
			found[guid] = i
		}
	}
	if err := db.CreateInBatches(rows, peerProjectionBatchSize).Error; err != nil {
		t.Fatalf("seed peers: %v", err)
	}

	var mu sync.Mutex
	var active, maxActive, reads int
	started := make(chan struct{}, total)
	source := confirmingRegistrationSource{get: func(guid string) (*PeerRegistration, error) {
		mu.Lock()
		active++
		reads++
		maxActive = max(maxActive, active)
		mu.Unlock()
		defer func() { mu.Lock(); active--; mu.Unlock() }()
		started <- struct{}{}
		<-release
		index, ok := found[guid]
		if !ok {
			return nil, ErrPeerNotFound
		}
		return &PeerRegistration{
			Guid: guid, Id: fmt.Sprintf("point-%d", index), Uuid: projectionHexUuid(byte(index + 1)),
			Status: 1, Online: true, LastSeen: int64(index + 1),
		}, nil
	}}
	go func() {
		for i := 0; i < peerSyncConfirmWorkers; i++ {
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Errorf("only %d point reads started concurrently, want %d", i, peerSyncConfirmWorkers)
				releaseReads()
				return
			}
		}
		releaseReads()
	}()
	report := runPeerSync(t, db, source)
	mu.Lock()
	gotMax, gotReads := maxActive, reads
	mu.Unlock()
	if gotMax != peerSyncConfirmWorkers || gotReads != total {
		t.Fatalf("max concurrent point reads = %d, reads = %d; want %d and %d", gotMax, gotReads, peerSyncConfirmWorkers, total)
	}
	if report.Created != 0 || report.Updated != total/2 || report.Gone != total/2 || report.Unchanged != 0 || report.Presence != total/2 {
		t.Fatalf("report = %+v, want %d updated/present and %d gone", report, total/2, total/2)
	}
	var saved []model.Peer
	if err := db.Order("row_id").Find(&saved).Error; err != nil {
		t.Fatalf("load peers: %v", err)
	}
	for index, row := range saved {
		if index%2 == 0 {
			if row.MatchState != model.PeerMatchStateMatched || row.Id != fmt.Sprintf("point-%d", index) ||
				!row.HbbsOnline || row.LastHbbsSeen != int64(index+1) ||
				row.HbbsStatus == nil || *row.HbbsStatus != 1 || row.HbbsStatusAt != testPeerSnapshot {
				t.Fatalf("matched row %d = %+v, want its own point-read answer", index, row)
			}
		} else if row.MatchState != model.PeerMatchStateRegistrationGone ||
			row.HbbsOnline || row.LastHbbsSeen != 0 || row.HbbsStatus != nil || row.HbbsStatusAt != 0 {
			t.Fatalf("gone row %d = %+v", index, row)
		}
	}
}

func TestSyncPeerProjectionRequiresPointLookup(t *testing.T) {
	db := newPeerProjectionDB(t)
	writes := countPeerWrites(t, db)
	_, err := SyncPeerProjection(db, pagingRegistrationSource{page: func(offset, limit int) (*PeerRegistrationPage, error) {
		return &PeerRegistrationPage{Total: 0, Offset: offset, Limit: limit, Items: []PeerRegistration{}}, nil
	}})
	if err == nil || !strings.Contains(err.Error(), "cannot confirm") {
		t.Fatalf("error = %v, want a missing point-read capability diagnostic", err)
	}
	if creates, updates := writes(); creates != 0 || updates != 0 {
		t.Fatalf("source without point read wrote %d inserts and %d updates", creates, updates)
	}
}

// commandSequenceListener serves one loopback command connection per response,
// in order, and reports each received command. The projection sync opens a
// connection per command (one page read, then one point read).
func commandSequenceListener(t *testing.T, responses ...string) (int, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	commands := make(chan string, len(responses))
	go func() {
		for _, response := range responses {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, maxServerCommandLineBytes)
			n, err := conn.Read(buf)
			if err != nil {
				_ = conn.Close()
				return
			}
			commands <- string(buf[:n])
			_, _ = io.WriteString(conn, response)
			_ = conn.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, commands
}

// A peer-get answer carrying the bounded 32-byte registration key parses, so
// one stored oversized key cannot abort the absence confirmation of the whole
// projection sync. HBBS caps the field at exactly these 64 hex characters.
func TestSyncPeerProjectionAcceptsTheBoundedRegistrationKey(t *testing.T) {
	db := newPeerProjectionDB(t)
	guid := projectionGuid(0x87)
	peer := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(87),
		Guid: guidPtr(guid), MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)

	listResponse := `{"offset":0,"limit":500,"items":[]}`
	getResponse := fmt.Sprintf(
		`{"guid":%q,"id":"100","uuid":%q,"pk":%q,"status":0,"online":true,"created_at":0,"last_seen":0}`,
		guid, projectionHexUuid(87), strings.Repeat("ab", 32),
	)
	port, commands := commandSequenceListener(t, listResponse, getResponse)
	useIDServerPort(t, port)

	report := runPeerSync(t, db, ServerCmdRegistrationSource{Cmd: &ServerCmdService{}})
	if report.Gone != 0 {
		t.Fatalf("report = %+v, want the live registration kept", report)
	}
	assertWireCommand(t, commands, "peer-list-lean 0 500")
	assertWireCommand(t, commands, "peer-get guid "+guid)
	if got := loadPeer(t, db, peer.RowId); got.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("row marked gone after a bounded peer-get answer: %+v", got)
	}
}

func TestSyncPeerProjectionBatchesLargeSnapshot(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 250 // more than one write batch
	registrations := make([]PeerRegistration, 0, total)
	for i := 0; i < total; i++ {
		registrations = append(registrations, PeerRegistration{
			Guid: fmt.Sprintf("%032x", i+1),
			Id:   fmt.Sprintf("id-%d", i),
			Uuid: projectionHexUuid(byte(i)),
		})
	}
	chunks := (total + peerSyncWriteBatchSize - 1) / peerSyncWriteBatchSize
	writes := countPeerWrites(t, db)
	report := runPeerSync(t, db, fakeRegistrationSource{registrations: registrations})
	if report.Created != total {
		t.Fatalf("created = %d, want %d", report.Created, total)
	}
	if creates, updates := writes(); creates != chunks || updates != 0 {
		t.Fatalf("peer writes = %d inserts, %d updates, want %d batched inserts and no update", creates, updates, chunks)
	}
	if count := countPeers(t, db); count != total {
		t.Fatalf("peer count = %d, want %d", count, total)
	}
	second := runPeerSync(t, db, fakeRegistrationSource{registrations: registrations})
	if second.Created != 0 || second.Updated != 0 || second.Gone != 0 || second.Unchanged != total {
		t.Fatalf("second report = %+v", second)
	}
	if creates, updates := writes(); creates != chunks || updates != 0 {
		t.Fatalf("steady-state run writes = %d inserts, %d updates, want none", creates, updates)
	}
	// The gone pass is batched too: every registration disappears at HBBS.
	gone := runPeerSync(t, db, fakeRegistrationSource{})
	if gone.Gone != total {
		t.Fatalf("gone = %d, want %d", gone.Gone, total)
	}
	if creates, updates := writes(); creates != chunks || updates != chunks {
		t.Fatalf("gone writes = %d inserts, %d updates, want %d batched absent updates", creates, updates, chunks)
	}
}

func TestSyncPeerProjectionIncompleteSnapshotWritesNothing(t *testing.T) {
	t.Run("source failure", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionHexUuid(56),
			Guid: guidPtr(projectionGuid(0x56)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		writes := countPeerWrites(t, db)

		report, err := SyncPeerProjection(db, fakeRegistrationSource{err: errors.New("hbbs unreachable")})
		if err == nil {
			t.Fatal("sync succeeded with an unreachable source")
		}
		if report != (PeerSyncReport{}) {
			t.Fatalf("failed run reported results: %+v", report)
		}
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("failed run wrote %d inserts and %d updates", creates, updates)
		}
		got := loadPeer(t, db, peer.RowId)
		if got.MatchState != model.PeerMatchStateMatched || got.Id != "100" {
			t.Fatalf("row changed after a failed source read: %+v", got)
		}
	})

	t.Run("total change while paging", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		first := &model.Peer{
			Id: "old", Uuid: projectionHexUuid(57),
			Guid: guidPtr(projectionGuid(0x57)), MatchState: model.PeerMatchStateMatched,
		}
		absent := &model.Peer{
			Id: "absent", Uuid: projectionHexUuid(58),
			Guid: guidPtr(projectionGuid(0x58)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, first)
		mustCreatePeer(t, db, absent)
		writes := countPeerWrites(t, db)

		source := pagingRegistrationSource{page: func(offset, limit int) (*PeerRegistrationPage, error) {
			if offset == 0 {
				// A first page that would update "old" if applied eagerly.
				return &PeerRegistrationPage{Total: 2, Offset: offset, Limit: limit, Items: []PeerRegistration{
					{Guid: projectionGuid(0x57), Id: "new", Uuid: projectionHexUuid(57)},
				}}, nil
			}
			// HBBS is not snapshot: the total moved between pages.
			return &PeerRegistrationPage{Total: 3, Offset: offset, Limit: limit, Items: []PeerRegistration{
				{Guid: projectionGuid(0x59), Id: "third", Uuid: projectionHexUuid(59)},
			}}, nil
		}}
		_, err := SyncPeerProjection(db, source)
		if !errors.Is(err, ErrPeerResponseMalformed) || !strings.Contains(err.Error(), "total changed") {
			t.Fatalf("error = %v, want a retryable total-change diagnostic", err)
		}
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("incomplete snapshot wrote %d inserts and %d updates", creates, updates)
		}
		if got := loadPeer(t, db, first.RowId); got.Id != "old" || got.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("row applied from a partial snapshot: %+v", got)
		}
		if got := loadPeer(t, db, absent.RowId); got.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("row marked gone from a partial snapshot: %+v", got)
		}
	})
}

func TestSyncPeerProjectionLeavesQuarantinedRows(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(59),
		MatchState: model.PeerMatchStateQuarantined, QuarantineReason: PeerQuarantineReasonUnregistered,
		UserId: 1, AssignmentState: model.PeerAssignmentStateUnverified,
	}
	mustCreatePeer(t, db, peer)
	report := runPeerSync(t, db, fakeRegistrationSource{})
	if report.Gone != 0 || report.Unchanged != 0 || report.Updated != 0 {
		t.Fatalf("quarantined row counted: %+v", report)
	}
	got := loadPeer(t, db, peer.RowId)
	if got.Guid != nil || got.MatchState != model.PeerMatchStateQuarantined ||
		got.QuarantineReason != PeerQuarantineReasonUnregistered ||
		got.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("quarantined row changed: %+v", got)
	}
}

func TestSyncPeerProjectionRejectsDuplicateGuid(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := &model.Peer{
		Id: "100", Uuid: projectionHexUuid(60),
		Guid: guidPtr(projectionGuid(0x60)), MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	writes := countPeerWrites(t, db)
	_, err := SyncPeerProjection(db, fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x60), Id: "1", Uuid: projectionHexUuid(61)},
		{Guid: projectionGuid(0x60), Id: "2", Uuid: projectionHexUuid(62)},
	}})
	if err == nil {
		t.Fatal("duplicate GUID snapshot accepted")
	}
	if creates, updates := writes(); creates != 0 || updates != 0 {
		t.Fatalf("duplicate GUID snapshot wrote %d inserts and %d updates", creates, updates)
	}
	got := loadPeer(t, db, peer.RowId)
	if got.Id != "100" || got.Uuid != projectionHexUuid(60) || got.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("row changed after a rejected snapshot: %+v", got)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want 1", count)
	}
}

func TestSyncPeerProjectionIdempotent(t *testing.T) {
	db := newPeerProjectionDB(t)
	existing := &model.Peer{
		Id: "old", Uuid: projectionHexUuid(63),
		Guid: guidPtr(projectionGuid(0x63)), MatchState: model.PeerMatchStateMatched,
	}
	vanished := &model.Peer{
		Id: "vanished", Uuid: projectionHexUuid(64),
		Guid: guidPtr(projectionGuid(0x64)), MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, existing)
	mustCreatePeer(t, db, vanished)
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x63), Id: "new", Uuid: projectionHexUuid(63)},
		{Guid: projectionGuid(0x65), Id: "created", Uuid: projectionHexUuid(65)},
	}}

	first := runPeerSync(t, db, source)
	if first.Created != 1 || first.Updated != 1 || first.Gone != 1 || first.Unchanged != 0 {
		t.Fatalf("first report = %+v", first)
	}

	writes := countPeerWrites(t, db)
	second := runPeerSync(t, db, source)
	if creates, updates := writes(); creates != 0 || updates != 0 {
		t.Fatalf("second run wrote %d inserts and %d updates", creates, updates)
	}
	if second.Registrations != 2 || second.Created != 0 || second.Updated != 0 ||
		second.Gone != 0 || second.Unchanged != 3 {
		t.Fatalf("second report = %+v, want only unchanged", second)
	}
}

func TestSyncPeerProjectionRetriesConcurrentInsert(t *testing.T) {
	db := newPeerProjectionDB(t)
	registration := PeerRegistration{Guid: projectionGuid(0x6b), Id: "100", Uuid: projectionHexUuid(71)}
	// Simulate a concurrent writer that inserts the same unique GUID after
	// this sync's table pass read its page but before its own insert: the
	// first create must fail on the unique GUID and the update must be retried
	// against the conflicting row.
	fired := false
	if err := db.Callback().Query().After("gorm:query").Register("test:simulate_concurrent_insert", func(tx *gorm.DB) {
		if fired || !strings.Contains(tx.Statement.SQL.String(), "WHERE row_id > ") {
			return
		}
		fired = true
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"INSERT INTO peers (id, uuid, guid, match_state, assignment_state) VALUES (?, ?, ?, ?, ?)",
			"concurrent", projectionHexUuid(71), registration.Guid,
			model.PeerMatchStateMatched, model.PeerAssignmentStateNone,
		); err != nil {
			t.Errorf("simulate concurrent insert: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	report := runPeerSync(t, db, fakeRegistrationSource{registrations: []PeerRegistration{registration}})
	if report.Created != 0 || report.Updated != 1 || report.Gone != 0 {
		t.Fatalf("report = %+v, want the existing concurrent row updated", report)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want the single concurrent row", count)
	}
	var row model.Peer
	if err := db.First(&row).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	assertPeerProjection(t, row, registration.Guid, model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
	if row.Id != "100" || row.Uuid != projectionHexUuid(71) {
		t.Fatalf("retried update did not apply HBBS identity: %+v", row)
	}
}

func TestSyncPeerProjectionRetriesConcurrentInsertInBatch(t *testing.T) {
	db := newPeerProjectionDB(t)
	registrations := []PeerRegistration{
		{Guid: projectionGuid(0x72), Id: "100", Uuid: projectionHexUuid(0x72)},
		{Guid: projectionGuid(0x73), Id: "200", Uuid: projectionHexUuid(0x73)},
		{Guid: projectionGuid(0x74), Id: "300", Uuid: projectionHexUuid(0x74)},
	}
	// A concurrent writer inserts the middle GUID between the table pass and
	// the batch insert: the batch savepoint fails and the per-row fallback must
	// update the conflicting row instead.
	fired := false
	if err := db.Callback().Query().After("gorm:query").Register("test:simulate_concurrent_batch_insert", func(tx *gorm.DB) {
		if fired || !strings.Contains(tx.Statement.SQL.String(), "WHERE row_id > ") {
			return
		}
		fired = true
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"INSERT INTO peers (id, uuid, guid, match_state, assignment_state, hbbs_online, last_hbbs_seen, hbbs_status, hbbs_status_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			"concurrent", projectionBase64Uuid(0x73), registrations[1].Guid,
			model.PeerMatchStateMatched, model.PeerAssignmentStateNone, false, int64(0), 0, testPeerSnapshot,
		); err != nil {
			t.Errorf("simulate concurrent insert: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	writes := countPeerWrites(t, db)
	report := runPeerSync(t, db, fakeRegistrationSource{registrations: registrations})
	if report.Created != 2 || report.Updated != 1 || report.Unchanged != 0 || report.Gone != 0 || report.Presence != 0 {
		t.Fatalf("report = %+v, want two inserts and the conflicting row updated", report)
	}
	if creates, updates := writes(); creates != 1+len(registrations) || updates != 1 {
		t.Fatalf("peer writes = %d creates, %d updates, want one failed batch, %d fallback creates and one update",
			creates, updates, len(registrations))
	}
	var rows []model.Peer
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load peers: %v", err)
	}
	ids := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.Guid == nil {
			t.Fatalf("row %d has NULL GUID", row.RowId)
		}
		assertPeerProjection(t, row, *row.Guid, model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
		ids[row.Id] = true
	}
	for _, registration := range registrations {
		if !ids[registration.Id] {
			t.Fatalf("missing row with id %q", registration.Id)
		}
	}
}

func TestServerCmdRegistrationSourceRequiresService(t *testing.T) {
	source := ServerCmdRegistrationSource{}
	if _, err := source.ListRegistrations(); err == nil {
		t.Fatal("ListRegistrations accepted a missing server command service")
	}
	if _, err := source.listRegistrationPage(0, peerRegistrationPageSize); err == nil {
		t.Fatal("listRegistrationPage accepted a missing server command service")
	}
	if _, err := source.GetRegistration(projectionGuid(1)); err == nil {
		t.Fatal("GetRegistration accepted a missing server command service")
	}
}

func loadPresenceSyncedAt(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var snapshot model.PresenceSnapshot
	if err := db.Where("id = ?", model.PresenceSnapshotID).Take(&snapshot).Error; err != nil {
		t.Fatalf("load presence snapshot: %v", err)
	}
	return snapshot.SyncedAt
}

// The sync writes one presence snapshot per complete run: online grants expire
// exactly at the HBBS registration timeout, a steady-state tick writes no peer
// row, a changed online flag or last_seen is one peer write, a failed snapshot
// leaves the last state (which ages into unknown, never offline), and a
// confirmed gone registration clears presence.
func TestSyncPeerProjectionPresenceContract(t *testing.T) {
	db := newPeerProjectionDB(t)
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x70), Id: "100", Uuid: projectionHexUuid(70), Online: true, LastSeen: 500},
		{Guid: projectionGuid(0x71), Id: "200", Uuid: projectionHexUuid(71), Online: false, LastSeen: 400},
	}}
	runPeerSyncAt(t, db, source, testPeerSnapshot)

	var online, offline model.Peer
	if err := db.Where("id = ?", "100").First(&online).Error; err != nil {
		t.Fatalf("load online peer: %v", err)
	}
	if err := db.Where("id = ?", "200").First(&offline).Error; err != nil {
		t.Fatalf("load offline peer: %v", err)
	}
	if !online.HbbsOnline || online.LastHbbsSeen != 500 {
		t.Fatalf("online presence = %+v", online)
	}
	if offline.HbbsOnline || offline.LastHbbsSeen != 400 {
		t.Fatalf("offline presence = %+v", offline)
	}
	syncedAt := loadPresenceSyncedAt(t, db)
	if syncedAt != testPeerSnapshot {
		t.Fatalf("presence snapshot = %d, want %d", syncedAt, testPeerSnapshot)
	}

	// Exact boundary: one second before the window the snapshot is fresh, at
	// it the snapshot is exactly one window old and the state is unknown,
	// never offline.
	if got := model.PeerPresenceAt(online, syncedAt, testPeerSnapshot+model.PeerPresenceWindowSeconds-1); got != model.PeerPresenceOnline {
		t.Fatalf("presence before the boundary = %q", got)
	}
	if got := model.PeerPresenceAt(offline, syncedAt, testPeerSnapshot+model.PeerPresenceWindowSeconds-1); got != model.PeerPresenceOffline {
		t.Fatalf("offline presence before the boundary = %q", got)
	}
	if got := model.PeerPresenceAt(online, syncedAt, testPeerSnapshot+model.PeerPresenceWindowSeconds); got != model.PeerPresenceUnknown {
		t.Fatalf("presence at the boundary = %q", got)
	}

	// A second complete run over the same snapshot writes no peer row: only
	// the singleton is updated.
	writes := countPeerWrites(t, db)
	second := runPeerSyncAt(t, db, source, testPeerSnapshot)
	if creates, updates := writes(); creates != 0 || updates != 0 {
		t.Fatalf("steady-state run wrote %d peer inserts and %d peer updates", creates, updates)
	}
	if second.Presence != 0 || second.Created != 0 || second.Updated != 0 || second.Gone != 0 {
		t.Fatalf("steady-state report = %+v, want no peer changes", second)
	}

	// A changed online flag or last_seen is exactly one peer write.
	changed := runPeerSyncAt(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x70), Id: "100", Uuid: projectionHexUuid(70), Online: false, LastSeen: 501},
		{Guid: projectionGuid(0x71), Id: "200", Uuid: projectionHexUuid(71), Online: false, LastSeen: 400},
	}}, testPeerSnapshot+1)
	if changed.Presence != 1 {
		t.Fatalf("changed report = %+v, want one presence write", changed)
	}

	// HBBS unavailable: the run fails before writing, so the last snapshot
	// ages into unknown instead of being reported offline or zero.
	writes = countPeerWrites(t, db)
	if _, err := syncPeerProjectionAt(db, fakeRegistrationSource{err: errors.New("hbbs unavailable")}, testPeerSnapshot+5); err == nil {
		t.Fatal("sync succeeded with an unavailable source")
	}
	if creates, updates := writes(); creates != 0 || updates != 0 {
		t.Fatalf("failed snapshot wrote %d peer inserts and %d peer updates", creates, updates)
	}
	if got := loadPresenceSyncedAt(t, db); got != testPeerSnapshot+1 {
		t.Fatalf("failed run moved the presence snapshot to %d", got)
	}

	// Confirmed absence keeps the row but clears presence, and the completed
	// run advances the singleton.
	gone := runPeerSyncAt(t, db, fakeRegistrationSource{}, testPeerSnapshot+10)
	if gone.Gone != 2 {
		t.Fatalf("gone report = %+v", gone)
	}
	var cleared model.Peer
	if err := db.Where("id = ?", "100").First(&cleared).Error; err != nil {
		t.Fatalf("load cleared peer: %v", err)
	}
	if cleared.MatchState != model.PeerMatchStateRegistrationGone ||
		cleared.HbbsOnline || cleared.LastHbbsSeen != 0 {
		t.Fatalf("gone row kept presence: %+v", cleared)
	}
	if got := loadPresenceSyncedAt(t, db); got != testPeerSnapshot+10 {
		t.Fatalf("presence snapshot after the gone pass = %d, want %d", got, testPeerSnapshot+10)
	}
}

func TestSyncPeerProjectionStatusContract(t *testing.T) {
	t.Run("confirms once then steady state", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x80), Id: "100", Uuid: projectionHexUuid(80), Status: 1},
		}}
		runPeerSyncAt(t, db, source, testPeerSnapshot)
		var row model.Peer
		if err := db.Where("id = ?", "100").First(&row).Error; err != nil {
			t.Fatalf("load peer: %v", err)
		}
		if row.HbbsStatus == nil || *row.HbbsStatus != 1 || row.HbbsStatusAt != testPeerSnapshot {
			t.Fatalf("status projection = %v at %d, want 1 at %d", row.HbbsStatus, row.HbbsStatusAt, testPeerSnapshot)
		}

		// A steady-state run writes no peer row, at the same snapshot and at
		// a later one: an already confirmed status is not re-recorded.
		writes := countPeerWrites(t, db)
		second := runPeerSyncAt(t, db, source, testPeerSnapshot)
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("steady-state run wrote %d peer inserts and %d peer updates", creates, updates)
		}
		if second.Presence != 0 {
			t.Fatalf("steady-state report = %+v", second)
		}
		later := runPeerSyncAt(t, db, source, testPeerSnapshot+1)
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("later steady-state run wrote %d peer inserts and %d peer updates", creates, updates)
		}
		if later.Presence != 0 {
			t.Fatalf("later steady-state report = %+v", later)
		}

		// A changed status is one presence write carrying the confirming
		// instant.
		changed := runPeerSyncAt(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x80), Id: "100", Uuid: projectionHexUuid(80), Status: 0},
		}}, testPeerSnapshot+5)
		if changed.Presence != 1 {
			t.Fatalf("changed report = %+v, want one presence write", changed)
		}
		if err := db.Where("id = ?", "100").First(&row).Error; err != nil {
			t.Fatalf("load changed peer: %v", err)
		}
		if row.HbbsStatus == nil || *row.HbbsStatus != 0 || row.HbbsStatusAt != testPeerSnapshot+5 {
			t.Fatalf("changed status projection = %v at %d", row.HbbsStatus, row.HbbsStatusAt)
		}

		// A confirmed gone registration clears the status to unknown.
		runPeerSyncAt(t, db, fakeRegistrationSource{}, testPeerSnapshot+10)
		if err := db.Where("id = ?", "100").First(&row).Error; err != nil {
			t.Fatalf("load gone peer: %v", err)
		}
		if row.MatchState != model.PeerMatchStateRegistrationGone ||
			row.HbbsStatus != nil || row.HbbsStatusAt != 0 {
			t.Fatalf("gone row kept status: %+v", row)
		}
	})

	t.Run("unknown becomes confirmed even when the value is 0", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		// A migrated row: NULL marker and no instant, which is indistinguishable
		// from "enabled" unless the NULL is kept.
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(81),
			Guid: guidPtr(projectionGuid(0x81)), MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x81), Id: "100", Uuid: projectionHexUuid(81), Status: 0},
		}}
		first := runPeerSyncAt(t, db, source, testPeerSnapshot)
		if first.Presence != 1 {
			t.Fatalf("report = %+v, want the unknown status confirmed", first)
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.HbbsStatus == nil || *saved.HbbsStatus != 0 || saved.HbbsStatusAt != testPeerSnapshot {
			t.Fatalf("status projection = %v at %d, want enabled at %d", saved.HbbsStatus, saved.HbbsStatusAt, testPeerSnapshot)
		}
		writes := countPeerWrites(t, db)
		runPeerSyncAt(t, db, source, testPeerSnapshot+1)
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("second run wrote %d peer inserts and %d peer updates", creates, updates)
		}
	})

	t.Run("newer confirmation is not overwritten", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(82),
			Guid: guidPtr(projectionGuid(0x82)), MatchState: model.PeerMatchStateMatched,
			HbbsStatus: statusPtr(1), HbbsStatusAt: testPeerSnapshot + 100,
		}
		mustCreatePeer(t, db, peer)
		writes := countPeerWrites(t, db)
		// The snapshot was taken at testPeerSnapshot, before the admin
		// confirmation, so its registration status is older evidence.
		report := runPeerSyncAt(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x82), Id: "100", Uuid: projectionHexUuid(82), Status: 0},
		}}, testPeerSnapshot)
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("stale snapshot wrote %d peer inserts and %d peer updates", creates, updates)
		}
		if report.Presence != 0 {
			t.Fatalf("report = %+v, want no presence write", report)
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt != testPeerSnapshot+100 {
			t.Fatalf("newer confirmation overwritten: %+v", saved)
		}
	})
	t.Run("equal instant is not overwritten", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(83),
			Guid: guidPtr(projectionGuid(0x83)), MatchState: model.PeerMatchStateMatched,
			HbbsStatus: statusPtr(1), HbbsStatusAt: testPeerSnapshot,
		}
		mustCreatePeer(t, db, peer)
		writes := countPeerWrites(t, db)
		// The confirmation is exactly as old as the snapshot: it cannot be
		// ordered before it, so the snapshot must not overwrite it.
		report := runPeerSyncAt(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x83), Id: "100", Uuid: projectionHexUuid(83), Status: 0},
		}}, testPeerSnapshot)
		if creates, updates := writes(); creates != 0 || updates != 0 {
			t.Fatalf("equal-instant snapshot wrote %d peer inserts and %d peer updates", creates, updates)
		}
		if report.Presence != 0 {
			t.Fatalf("report = %+v, want no presence write", report)
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt != testPeerSnapshot {
			t.Fatalf("equal-instant confirmation overwritten: %+v", saved)
		}
	})

	t.Run("sql guard keeps an equal instant confirmed after the read", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(84),
			Guid: guidPtr(projectionGuid(0x84)), MatchState: model.PeerMatchStateMatched,
			HbbsStatus: statusPtr(1), HbbsStatusAt: testPeerSnapshot - 100,
		}
		mustCreatePeer(t, db, peer)
		// Simulate an admin confirmation landing between the projection read
		// and the sync's guarded update: the row now carries the snapshot
		// instant, so the SQL predicate alone decides whether it is
		// overwritten.
		fired := false
		if err := db.Callback().Update().Before("gorm:update").Register("test:simulate_concurrent_status_confirmation", func(tx *gorm.DB) {
			updates, ok := tx.Statement.Dest.(map[string]any)
			if !ok {
				return
			}
			if _, guarded := updates["hbbs_status_at"]; !guarded || fired {
				return
			}
			fired = true
			if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
				"UPDATE peers SET hbbs_status = ?, hbbs_status_at = ? WHERE row_id = ?",
				1, testPeerSnapshot, peer.RowId); err != nil {
				t.Errorf("simulate concurrent status confirmation: %v", err)
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}
		report := runPeerSyncAt(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0x84), Id: "100", Uuid: projectionHexUuid(84), Status: 0},
		}}, testPeerSnapshot)
		if !fired {
			t.Fatal("the simulated concurrent confirmation did not run")
		}
		if report.Presence != 0 {
			t.Fatalf("report = %+v, want the SQL guard to reject the equal instant", report)
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt != testPeerSnapshot {
			t.Fatalf("SQL guard overwrote an equal-instant confirmation: %+v", saved)
		}
	})
}

func TestSyncPeerProjectionReport(t *testing.T) {
	db := newPeerProjectionDB(t)
	rows := []*model.Peer{
		{Id: "1", Uuid: projectionHexUuid(66), Guid: guidPtr(projectionGuid(0x66)), MatchState: model.PeerMatchStateMatched,
			HbbsStatus: statusPtr(0), HbbsStatusAt: testPeerSnapshot},
		{Id: "2", Uuid: projectionBase64Uuid(67), Guid: guidPtr(projectionGuid(0x67)), MatchState: model.PeerMatchStateMatched,
			HbbsStatus: statusPtr(0), HbbsStatusAt: testPeerSnapshot},
		{Id: "3", Uuid: projectionHexUuid(68), Guid: guidPtr(projectionGuid(0x68)), MatchState: model.PeerMatchStateMatched},
		{Id: "9", Uuid: projectionBase64Uuid(69), MatchState: model.PeerMatchStateQuarantined, QuarantineReason: PeerQuarantineReasonUnregistered},
	}
	for _, row := range rows {
		mustCreatePeer(t, db, row)
	}
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x66), Id: "1", Uuid: projectionHexUuid(66)},
		{Guid: projectionGuid(0x67), Id: "2", Uuid: projectionHexUuid(67)},
		{Guid: projectionGuid(0x6a), Id: "4", Uuid: projectionHexUuid(70)},
	}}
	report := runPeerSync(t, db, source)
	// Rows 0x66 and 0x67 already carry the right bytes (hex and base64), so
	// neither identity is rewritten; the snapshot's presence equals theirs, so
	// they are unchanged. 0x68 is confirmed absent and 0x6a is inserted.
	if report.Registrations != 3 || report.Created != 1 || report.Updated != 0 ||
		report.Gone != 1 || report.Unchanged != 2 || report.Presence != 0 {
		t.Fatalf("report = %+v", report)
	}
	for _, fragment := range []string{
		"registrations=3", "created=1", "updated=0", "gone=1", "unchanged=2", "presence=0",
	} {
		if !strings.Contains(report.Log, fragment) {
			t.Fatalf("log %q missing %q", report.Log, fragment)
		}
	}
	for _, value := range []string{
		projectionGuid(0x66), projectionGuid(0x67), projectionGuid(0x68), projectionGuid(0x6a),
		projectionHexUuid(66), projectionBase64Uuid(67), projectionHexUuid(70),
	} {
		if strings.Contains(report.Log, value) {
			t.Fatalf("log leaks a registration value: %q", report.Log)
		}
	}
}

// seedPeerProjection creates total steady-state projection rows and returns the
// matching HBBS registrations. Every row already carries the values the
// snapshot confirms, so a tick over it must be a pure no-write steady state.
func seedPeerProjection(tb testing.TB, db *gorm.DB, total int) []PeerRegistration {
	tb.Helper()
	rows := make([]model.Peer, 0, total)
	registrations := make([]PeerRegistration, 0, total)
	for i := 0; i < total; i++ {
		raw := make([]byte, 16)
		binary.BigEndian.PutUint64(raw[8:], uint64(i+1))
		guid := fmt.Sprintf("%032x", i+1)
		rows = append(rows, model.Peer{
			Id:           fmt.Sprintf("id-%d", i),
			Uuid:         base64.StdEncoding.EncodeToString(raw),
			Guid:         guidPtr(guid),
			MatchState:   model.PeerMatchStateMatched,
			HbbsOnline:   i%2 == 0,
			LastHbbsSeen: int64(i),
			HbbsStatus:   statusPtr(0),
			HbbsStatusAt: testPeerSnapshot,
		})
		registrations = append(registrations, PeerRegistration{
			Guid: guid, Id: fmt.Sprintf("id-%d", i), Uuid: hex.EncodeToString(raw),
			Status: 0, Online: i%2 == 0, LastSeen: int64(i),
		})
	}
	if err := db.CreateInBatches(rows, 500).Error; err != nil {
		tb.Fatalf("seed peers: %v", err)
	}
	return registrations
}

// countingRegistrationSource is a pageable source with point reads. It counts
// both surfaces so a test can prove how many HBBS commands one sync spent; the
// sync must use the lean page, never the full one.
type countingRegistrationSource struct {
	registrations []PeerRegistration
	reads         *atomic.Int64
	leanPages     int
}

func (c *countingRegistrationSource) ListRegistrations() ([]PeerRegistration, error) {
	return nil, errors.New("ListRegistrations must not be called for a pageable source")
}

func (c *countingRegistrationSource) listRegistrationPage(offset, limit int) (*PeerRegistrationPage, error) {
	return nil, errors.New("the full page must not be used by the sync")
}

func (c *countingRegistrationSource) listRegistrationPageLean(offset, limit int) (*PeerRegistrationLeanPage, error) {
	c.leanPages++
	end := offset + limit
	if end > len(c.registrations) {
		end = len(c.registrations)
	}
	items := []PeerRegistration{}
	if offset < len(c.registrations) {
		items = c.registrations[offset:end]
	}
	return &PeerRegistrationLeanPage{Offset: offset, Limit: limit, Items: items}, nil
}

func (c *countingRegistrationSource) GetRegistration(guid string) (*PeerRegistration, error) {
	c.reads.Add(1)
	return nil, ErrPeerNotFound
}

// countPeerSelects counts SELECT statements on the peers table.
func countPeerSelects(t *testing.T, db *gorm.DB) func() int {
	t.Helper()
	selects := 0
	if err := db.Callback().Query().Before("gorm:query").Register("test:count_peer_selects", func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "peers" {
			selects++
		}
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}
	return func() int { return selects }
}

// A 10k-row tick must cost one bounded paged projection scan, not one indexed
// SELECT per registration, and no point read per already-gone row. It also
// stays write-free in steady state.
func TestSyncPeerProjectionLargeProjectionOneScan(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 10000
	const gone = 3
	registrations := seedPeerProjection(t, db, total)
	for i := 0; i < gone; i++ {
		mustCreatePeer(t, db, &model.Peer{
			Id:           fmt.Sprintf("gone-%d", i),
			Uuid:         projectionBase64Uuid(byte(i)),
			Guid:         guidPtr(fmt.Sprintf("%032x", 0xF00000+i)),
			MatchState:   model.PeerMatchStateRegistrationGone,
			HbbsStatusAt: testPeerSnapshot,
		})
	}

	selects := countPeerSelects(t, db)
	writes := countPeerWrites(t, db)
	var reads atomic.Int64
	report := runPeerSyncAt(t, db, &countingRegistrationSource{registrations: registrations, reads: &reads}, testPeerSnapshot)

	rows := total + gone
	wantPages := streamSelects(rows)
	if got := selects(); got != wantPages {
		t.Fatalf("peer SELECTs = %d, want %d: one paged projection scan of %d rows", got, wantPages, rows)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("point reads = %d, want 0: a registration_gone row needs no per-tick confirmation", got)
	}
	if creates, updates := writes(); creates != 0 || updates != 0 {
		t.Fatalf("steady-state tick wrote %d inserts and %d updates", creates, updates)
	}
	if report.Unchanged != rows || report.Created != 0 || report.Updated != 0 ||
		report.Gone != 0 || report.Presence != 0 {
		t.Fatalf("report = %+v", report)
	}
}

// BenchmarkSyncPeerProjection10kSteadyState measures one steady-state tick at
// 10k projection rows: the paged projection scan, the HBBS snapshot diff and
// the presence singleton write. Peer rows are already confirmed, so the tick
// writes no peer row.
func BenchmarkSyncPeerProjection10kSteadyState(b *testing.B) {
	db := newPeerProjectionDB(b)
	registrations := seedPeerProjection(b, db, 10000)
	source := fakeRegistrationSource{registrations: registrations}
	if _, err := syncPeerProjectionAt(db, source, testPeerSnapshot); err != nil {
		b.Fatalf("warm-up sync: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := syncPeerProjectionAt(db, source, testPeerSnapshot); err != nil {
			b.Fatalf("sync: %v", err)
		}
	}
}

// leanPagingSource offers both page forms: the sync must use the lean one.
type leanPagingSource struct {
	registrations []PeerRegistration
	leanOffsets   *[]int
}

func (s leanPagingSource) ListRegistrations() ([]PeerRegistration, error) {
	return nil, errors.New("ListRegistrations must not be called for a lean pageable source")
}

func (s leanPagingSource) listRegistrationPage(offset, limit int) (*PeerRegistrationPage, error) {
	return nil, errors.New("the full page must not be used by the sync")
}

func (s leanPagingSource) listRegistrationPageLean(offset, limit int) (*PeerRegistrationLeanPage, error) {
	if s.leanOffsets != nil {
		*s.leanOffsets = append(*s.leanOffsets, offset)
	}
	end := offset + limit
	if end > len(s.registrations) {
		end = len(s.registrations)
	}
	items := []PeerRegistration{}
	if offset < len(s.registrations) {
		items = s.registrations[offset:end]
	}
	return &PeerRegistrationLeanPage{Offset: offset, Limit: limit, Items: items}, nil
}

func (s leanPagingSource) GetRegistration(guid string) (*PeerRegistration, error) {
	return nil, errors.New("point read must not be needed for a complete lean snapshot")
}

// projectionScaleFixtures builds total distinct registrations and the matching
// pre-projected API rows. Every row carries a confirmed enabled status and the
// presence baseline (offline, last_hbbs_seen 0) so a run writes only what the
// test changes.
func projectionScaleFixtures(t *testing.T, db *gorm.DB, total int, lastSeen func(i int) int64) []PeerRegistration {
	t.Helper()
	registrations := make([]PeerRegistration, 0, total)
	rows := make([]*model.Peer, 0, total)
	for i := 0; i < total; i++ {
		guid := fmt.Sprintf("%032x", i+1)
		uuid := projectionHexUuid(byte(i % 200))
		id := fmt.Sprintf("id-%d", i)
		seen := int64(0)
		if lastSeen != nil {
			seen = lastSeen(i)
		}
		registrations = append(registrations, PeerRegistration{Guid: guid, Id: id, Uuid: uuid, LastSeen: seen})
		rows = append(rows, &model.Peer{
			Id: id, Uuid: uuid, Guid: guidPtr(guid),
			MatchState: model.PeerMatchStateMatched,
			HbbsStatus: statusPtr(0), HbbsStatusAt: testPeerSnapshot,
		})
	}
	if err := db.CreateInBatches(rows, peerProjectionBatchSize).Error; err != nil {
		t.Fatalf("seed %d peers: %v", total, err)
	}
	return registrations
}

// streamSelects is the number of bounded SELECTs one stream of total rows
// needs: a short page ends the stream, an exact multiple needs one empty page.
func streamSelects(total int) int {
	if total == 0 || total%peerProjectionBatchSize == 0 {
		return total/peerProjectionBatchSize + 1
	}
	return (total + peerProjectionBatchSize - 1) / peerProjectionBatchSize
}

// The ongoing sync collects through the lean page when the source offers it:
// no full page (and so no registration total) is requested.
func TestSyncPeerProjectionUsesLeanPage(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 1200
	registrations := projectionScaleFixtures(t, db, total, nil)
	var offsets []int
	report := runPeerSync(t, db, leanPagingSource{registrations: registrations, leanOffsets: &offsets})
	if want := []int{0, 500, 1000}; len(offsets) != len(want) || offsets[0] != want[0] || offsets[1] != want[1] || offsets[2] != want[2] {
		t.Fatalf("lean page offsets = %v, want %v", offsets, want)
	}
	if report.Registrations != total || report.Unchanged != total {
		t.Fatalf("report = %+v, want %d unchanged registrations", report, total)
	}
}

// One sync reads the API peer table once, in bounded pages: no per-registration
// SELECT and no extra empty read after the short page.
func TestSyncPeerProjectionReadsInBatches(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 1200
	registrations := projectionScaleFixtures(t, db, total, nil)
	var reads atomic.Int64
	source := &countingRegistrationSource{registrations: registrations, reads: &reads}
	selects := countPeerSelects(t, db)
	report := runPeerSync(t, db, source)

	if want := 3; source.leanPages != want {
		t.Fatalf("lean HBBS pages = %d, want %d", source.leanPages, want)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("point reads = %d, want none when every row is in the snapshot", got)
	}
	if want := streamSelects(total); selects() != want {
		t.Fatalf("peer SELECTs = %d, want %d (one pass, not one per registration)", selects(), want)
	}
	if report.Unchanged != total ||
		report.Created+report.Updated+report.Gone+report.Presence != 0 {
		t.Fatalf("report = %+v, want every row unchanged", report)
	}
}

// Presence changes are written by one statement per bounded chunk, not one
// UPDATE per row, and a repeated run at the same snapshot writes nothing.
func TestSyncPeerProjectionBatchesPresenceWrites(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 600 // two chunks of peerProjectionBatchSize
	registrations := projectionScaleFixtures(t, db, total, func(i int) int64 { return int64(i + 1) })
	for i := range registrations {
		registrations[i].Online = true
	}
	writes := countPeerWrites(t, db)
	report := runPeerSync(t, db, fakeRegistrationSource{registrations: registrations})
	if report.Presence != total || report.Updated != 0 || report.Created != 0 || report.Gone != 0 {
		t.Fatalf("report = %+v, want %d batched presence changes", report, total)
	}
	if _, updates := writes(); updates != 2 {
		t.Fatalf("peer UPDATE statements = %d, want 2 batches for %d changed rows", updates, total)
	}
	// Reload every row, not just the first: each chunk's CASE pairs each
	// row_id with its own values, so a mis-paired branch in the middle or at
	// the end of a chunk would pass a first-row-only check. Expected values
	// are unique per row.
	var saved []model.Peer
	if err := db.Order("row_id").Find(&saved).Error; err != nil {
		t.Fatalf("load peers: %v", err)
	}
	if len(saved) != total {
		t.Fatalf("rows = %d, want %d", len(saved), total)
	}
	wantSeen := make(map[string]int64, len(registrations))
	for _, registration := range registrations {
		wantSeen[registration.Id] = registration.LastSeen
	}
	for _, row := range saved {
		seen, ok := wantSeen[row.Id]
		if !ok || row.LastHbbsSeen != seen || !row.HbbsOnline {
			t.Fatalf("row %s presence = seen %d online %v, want %d/true", row.Id, row.LastHbbsSeen, row.HbbsOnline, seen)
		}
	}

	_, before := writes()
	second := runPeerSync(t, db, fakeRegistrationSource{registrations: registrations})
	if _, after := writes(); after != before || second.Presence != 0 {
		t.Fatalf("second run wrote presence again: report = %+v, updates %d -> %d", second, before, after)
	}
}

// Ten thousand devices is the sizing target: one tick reads the peer table in
// 21 bounded SELECTs (20 pages plus the empty page of an exact multiple) and
// writes the changed presence as one statement per 500-row page that has
// changes, not one per device.
func TestSyncPeerProjectionTenThousandDevices(t *testing.T) {
	db := newPeerProjectionDB(t)
	const total = 10000
	registrations := projectionScaleFixtures(t, db, total, func(i int) int64 { return int64(i + 1) })
	for i := range registrations {
		registrations[i].Online = true
	}
	var reads atomic.Int64
	source := &countingRegistrationSource{registrations: registrations, reads: &reads}
	selects := countPeerSelects(t, db)
	writes := countPeerWrites(t, db)
	report := runPeerSync(t, db, source)

	if want := streamSelects(total); selects() != want {
		t.Fatalf("peer SELECTs = %d, want %d", selects(), want)
	}
	wantUpdates := (total + peerProjectionBatchSize - 1) / peerProjectionBatchSize
	if _, updates := writes(); updates != wantUpdates {
		t.Fatalf("peer UPDATE statements = %d, want %d batched presence statements", updates, wantUpdates)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("point reads = %d, want none when every row is in the snapshot", got)
	}
	if report.Presence != total || report.Unchanged != 0 {
		t.Fatalf("report = %+v, want every presence row batched", report)
	}
}

type peerProjectionCrossEngine struct {
	name string
	env  string
	open func(string) gorm.Dialector
}

func peerProjectionCrossEngines(t *testing.T) []peerProjectionCrossEngine {
	t.Helper()
	return []peerProjectionCrossEngine{
		{"sqlite", "", func(string) gorm.Dialector { return sqlite.Open(filepath.Join(t.TempDir(), "cross-engine.db")) }},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector { return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256}) }},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", postgres.Open},
	}
}

func openPeerProjectionCrossEngineDB(t *testing.T, engine peerProjectionCrossEngine) *gorm.DB {
	t.Helper()
	dsn := ""
	if engine.env != "" {
		dsn = os.Getenv(engine.env)
		if dsn == "" {
			t.Skip("external test database not configured")
		}
	}
	db, err := gorm.Open(engine.open(dsn), &gorm.Config{
		Logger:                                   logger.Default.LogMode(logger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open %s: %v", engine.name, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get %s handle: %v", engine.name, err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if engine.name != "sqlite" {
		sqlDB.SetMaxOpenConns(1)
	}
	if err := db.AutoMigrate(&model.Peer{}); err != nil {
		t.Fatalf("migrate peers on %s: %v", engine.name, err)
	}
	cleanup := func() { _ = db.Where("id LIKE ?", "cross-engine-%").Delete(&model.Peer{}).Error }
	cleanup()
	t.Cleanup(cleanup)
	return db
}

// TestWritePeerPresenceChunkCrossEngine runs the batched CASE presence write on
// every engine the environment provides: SQLite always, MySQL and PostgreSQL
// when their test DSN is set. Distinct per-row values (both directions of the
// online flag, a middle and an end row) make a mis-paired CASE branch fail, and
// the statement must stay valid on PostgreSQL, where the ELSE anchor supplies
// the column type.
func TestWritePeerPresenceChunkCrossEngine(t *testing.T) {
	for _, engine := range peerProjectionCrossEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openPeerProjectionCrossEngineDB(t, engine)
			prefix := "cross-engine-presence-"

			want := []peerPresenceUpdate{
				{Online: true, LastSeen: 11},
				{Online: false, LastSeen: 3},
				{Online: true, LastSeen: 1_700_000_123},
				{Online: false, LastSeen: 0},
				{Online: true, LastSeen: 42},
			}
			rows := make([]*model.Peer, 0, len(want))
			for i := range want {
				row := &model.Peer{Id: fmt.Sprintf("%s%d", prefix, i)}
				if err := db.Create(row).Error; err != nil {
					t.Fatalf("seed %s row: %v", engine.name, err)
				}
				want[i].RowId = row.RowId
				rows = append(rows, row)
			}
			if err := writePeerPresenceChunk(db, want); err != nil {
				t.Fatalf("%s batched presence write: %v", engine.name, err)
			}
			for i, expected := range want {
				var saved model.Peer
				if err := db.Take(&saved, rows[i].RowId).Error; err != nil {
					t.Fatalf("reload %s row %d: %v", engine.name, i, err)
				}
				if saved.HbbsOnline != expected.Online || saved.LastHbbsSeen != expected.LastSeen {
					t.Fatalf(
						"%s row %d = online %v seen %d, want %v/%d",
						engine.name, i, saved.HbbsOnline, saved.LastHbbsSeen, expected.Online, expected.LastSeen,
					)
				}
			}
		})
	}
}

// TestWritePeerAbsentChunkCrossEngine verifies the batched absent UPDATE on
// the same engines: projection columns clear, a per-row (row_id, guid) guard
// skips a changed GUID, and metadata/assignment survive.
func TestWritePeerAbsentChunkCrossEngine(t *testing.T) {
	for _, engine := range peerProjectionCrossEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openPeerProjectionCrossEngineDB(t, engine)
			guids := []string{fmt.Sprintf("%032x", 0xA01), fmt.Sprintf("%032x", 0xA02)}
			rows := make([]*model.Peer, 0, len(guids))
			for i, guid := range guids {
				row := &model.Peer{
					Id: fmt.Sprintf("cross-engine-absent-%d", i), Uuid: projectionBase64Uuid(byte(0xA1 + i)),
					Guid: guidPtr(guid), MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified, UserId: uint(10 + i), Alias: fmt.Sprintf("alias-%d", i),
					HbbsOnline: true, LastHbbsSeen: int64(30 + i), HbbsStatus: statusPtr(1), HbbsStatusAt: 1234,
				}
				if err := db.Create(row).Error; err != nil {
					t.Fatalf("seed %s row: %v", engine.name, err)
				}
				rows = append(rows, row)
			}
			// Row 1 is confirmed with the wrong GUID, so its guard must skip it.
			affected, err := markPeerAbsentChunk(db, []peerAbsence{
				{RowId: rows[1].RowId, Guid: fmt.Sprintf("%032x", 0xA99)},
				{RowId: rows[0].RowId, Guid: guids[0]},
			})
			if err != nil || affected != 1 {
				t.Fatalf("%s absent write = %d, %v; want 1 guarded row", engine.name, affected, err)
			}
			gone := loadPeer(t, db, rows[0].RowId)
			if gone.MatchState != model.PeerMatchStateRegistrationGone || gone.HbbsOnline || gone.LastHbbsSeen != 0 ||
				gone.HbbsStatus != nil || gone.HbbsStatusAt != 0 || gone.Guid == nil || *gone.Guid != guids[0] ||
				gone.AssignmentState != model.PeerAssignmentStateVerified || gone.UserId != 10 || gone.Alias != "alias-0" {
				t.Fatalf("%s gone row = %+v", engine.name, gone)
			}
			kept := loadPeer(t, db, rows[1].RowId)
			if kept.MatchState != model.PeerMatchStateMatched || !kept.HbbsOnline || kept.LastHbbsSeen != 31 ||
				kept.HbbsStatus == nil || *kept.HbbsStatus != 1 || kept.HbbsStatusAt != 1234 ||
				kept.AssignmentState != model.PeerAssignmentStateVerified || kept.UserId != 11 || kept.Alias != "alias-1" {
				t.Fatalf("%s wrong-GUID row changed: %+v", engine.name, kept)
			}
		})
	}
}

// TestInsertPeerRegistrationBatchCrossEngine verifies the batched unseen
// registration insert on every configured engine: a unique GUID conflict rolls
// back the batch savepoint, leaves the outer transaction usable (the
// PostgreSQL recovery path), and falls back to the per-row savepoint path so
// the conflicting row updates and the other row inserts.
func TestInsertPeerRegistrationBatchCrossEngine(t *testing.T) {
	for _, engine := range peerProjectionCrossEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openPeerProjectionCrossEngineDB(t, engine)
			prefix := "cross-engine-batch-"
			existingGuid := fmt.Sprintf("%032x", 0xB01)
			newGuid := fmt.Sprintf("%032x", 0xB02)
			existing := &model.Peer{
				Id: prefix + "old", Uuid: projectionBase64Uuid(0xB1), Guid: guidPtr(existingGuid),
				MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
				UserId: 7, GroupId: 3, Alias: prefix + "alias", HbbsStatus: statusPtr(0), HbbsStatusAt: testPeerSnapshot,
			}
			if err := db.Create(existing).Error; err != nil {
				t.Fatalf("seed %s row: %v", engine.name, err)
			}
			registrations := []PeerRegistration{
				{Guid: existingGuid, Id: prefix + "g1", Uuid: projectionHexUuid(0xB1)},
				{Guid: newGuid, Id: prefix + "g2", Uuid: projectionHexUuid(0xB2), Online: true, LastSeen: 12},
			}
			prepared := make([]preparedPeerRegistration, 0, len(registrations))
			for _, registration := range registrations {
				ready, err := preparePeerRegistration(registration, testPeerSnapshot)
				if err != nil {
					t.Fatalf("%s prepare registration: %v", engine.name, err)
				}
				prepared = append(prepared, ready)
			}
			report := PeerSyncReport{}
			if err := db.Transaction(func(tx *gorm.DB) error {
				if err := insertPeerRegistrationBatch(tx, prepared, map[string]uint{}, &report); err != nil {
					return err
				}
				// The failed batch savepoint must leave the outer transaction
				// usable; PostgreSQL aborts it after a failed statement otherwise.
				var visible int64
				if err := tx.Model(&model.Peer{}).Where("guid IN ?", []string{existingGuid, newGuid}).
					Count(&visible).Error; err != nil {
					return err
				}
				if visible != 2 {
					return fmt.Errorf("rows visible in outer transaction = %d, want 2", visible)
				}
				return tx.Model(&model.Peer{}).Where("guid = ?", existingGuid).UpdateColumn("alias", prefix+"tx").Error
			}); err != nil {
				t.Fatalf("%s batch savepoint fallback: %v", engine.name, err)
			}
			if report.Created != 1 || report.Updated != 1 || report.Unchanged != 0 || report.Gone != 0 || report.Presence != 0 {
				t.Fatalf("%s report = %+v, want one created and one updated", engine.name, report)
			}
			var saved []model.Peer
			if err := db.Order("guid").Find(&saved).Error; err != nil {
				t.Fatalf("load %s rows: %v", engine.name, err)
			}
			if len(saved) != 2 {
				t.Fatalf("%s rows = %d, want 2", engine.name, len(saved))
			}
			if updated := saved[0]; updated.Id != prefix+"g1" || updated.Alias != prefix+"tx" ||
				updated.AssignmentState != model.PeerAssignmentStateVerified || updated.UserId != 7 ||
				updated.GroupId != 3 || updated.MatchState != model.PeerMatchStateMatched {
				t.Fatalf("%s updated row = %+v", engine.name, updated)
			}
			if inserted := saved[1]; inserted.Id != prefix+"g2" || inserted.Uuid != projectionBase64Uuid(0xB2) ||
				inserted.MatchState != model.PeerMatchStateMatched || inserted.AssignmentState != model.PeerAssignmentStateNone ||
				!inserted.HbbsOnline || inserted.LastHbbsSeen != 12 || inserted.HbbsStatus == nil ||
				*inserted.HbbsStatus != 0 || inserted.HbbsStatusAt != testPeerSnapshot {
				t.Fatalf("%s inserted row = %+v", engine.name, inserted)
			}
		})
	}
}

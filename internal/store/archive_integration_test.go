package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// newArchiveStore returns a store over a throwaway database, or skips the test when there
// is no MongoDB to use.
func newArchiveStore(t *testing.T) *MongoStore {
	t.Helper()
	uri := testMongoURI()
	if uri == "" {
		t.Skip("FISHOPS_TEST_MONGO_URI not set")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("neoline_archive_test_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	return &MongoStore{client: client, database: db}
}

// TestArchiveRowsRoundTrip runs the archive queries against a real MongoDB: a day is
// read whole and in order with fields this version does not know, its ids survive
// extended JSON, and a delete touches nothing outside the day.
func TestArchiveRowsRoundTrip(t *testing.T) {
	s := newArchiveStore(t)
	ctx := t.Context()
	for _, c := range []ArchiveCollection{ArchiveMonitorResults, ArchiveAuditLogs} {
		// Every run ensures the indexes again.
		for range 2 {
			if err := s.EnsureArchiveIndexes(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
	}

	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	next := day.AddDate(0, 0, 1)
	for i, at := range []time.Time{next, day.Add(5 * time.Hour), day, day.Add(-time.Millisecond)} {
		if _, err := s.results().InsertOne(ctx, bson.M{"id": i, "started_at": at, "from_a_newer_version": "kept"}); err != nil {
			t.Fatal(err)
		}
	}

	if at, ok, err := s.NextArchiveTime(ctx, ArchiveMonitorResults, time.Time{}); err != nil || !ok || !at.Equal(day.Add(-time.Millisecond)) {
		t.Errorf("earliest = %s, %t, %v", at, ok, err)
	}
	if _, ok, err := s.NextArchiveTime(ctx, ArchiveMonitorResults, next.Add(time.Hour)); err != nil || ok {
		t.Errorf("found a row after the last one: %t, %v", ok, err)
	}

	var ids []any
	var order []int32
	if err := s.StreamArchiveRows(ctx, ArchiveMonitorResults, day, next, func(raw bson.Raw) error {
		line, err := bson.MarshalExtJSON(raw, false, false)
		if err != nil {
			return err
		}
		var row struct {
			ID     any    `bson:"_id"`
			Number int32  `bson:"id"`
			Extra  string `bson:"from_a_newer_version"`
		}
		if err := bson.UnmarshalExtJSON(line, false, &row); err != nil {
			return err
		}
		if row.Extra != "kept" {
			t.Errorf("an unknown field was dropped: %s", line)
		}
		ids, order = append(ids, row.ID), append(order, row.Number)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != 2 || order[1] != 1 {
		t.Fatalf("day holds %v, want rows 2 and 1, oldest first", order)
	}

	if err := s.DeleteArchivedRows(ctx, ArchiveMonitorResults, next, next.AddDate(0, 0, 1), ids); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.results().CountDocuments(ctx, bson.M{}); n != 4 {
		t.Errorf("%d rows left after deleting ids from another day, want 4", n)
	}
	if err := s.DeleteArchivedRows(ctx, ArchiveMonitorResults, day, next, ids); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.results().CountDocuments(ctx, bson.M{}); n != 2 {
		t.Errorf("%d rows left, want the 2 on neighbouring days", n)
	}
}

// TestArchivePartRecords proves a part is recorded once, and that its record is only
// forgotten or purged by a caller that knows its object, and never forgotten once its
// purge has started.
func TestArchivePartRecords(t *testing.T) {
	s := newArchiveStore(t)
	ctx := t.Context()
	if err := s.EnsureArchiveIndexes(ctx, ArchiveAuditLogs); err != nil {
		t.Fatal(err)
	}

	part := func(day ArchiveDay, digest string) ArchivePart {
		return ArchivePart{ID: "audit_logs/" + string(day) + "/1", Collection: "audit_logs", Day: day, Part: 1, SHA256: digest}
	}
	save := func(p ArchivePart) bool {
		t.Helper()
		saved, err := s.SaveArchivePart(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	start := func(p ArchivePart) bool {
		t.Helper()
		started, err := s.StartArchivePurge(ctx, p, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return started
	}
	days := func() []ArchiveDay {
		t.Helper()
		parts, err := s.ListArchiveParts(ctx, ArchiveAuditLogs)
		if err != nil {
			t.Fatal(err)
		}
		var out []ArchiveDay
		for _, p := range parts {
			out = append(out, p.Day)
		}
		return out
	}

	purging, idle := part("2026-12-20", "a"), part("2026-12-21", "b")
	if !save(idle) || !save(purging) {
		t.Error("a new part was not saved")
	}
	other := part("2026-12-20", "from another replica")
	if save(other) {
		t.Error("a second replica replaced a recorded part")
	}
	if start(other) || start(part("2026-12-22", "c")) {
		t.Error("a purge started for an object that is not recorded")
	}
	if !start(purging) {
		t.Error("a recorded part's purge did not start")
	}

	for _, p := range []ArchivePart{purging, part("2026-12-21", "stale")} {
		if err := s.ForgetArchivePart(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if got := days(); !slices.Equal(got, []ArchiveDay{"2026-12-20", "2026-12-21"}) {
		t.Errorf("days = %v, want both records kept, oldest first", got)
	}
	if err := s.ForgetArchivePart(ctx, idle); err != nil {
		t.Fatal(err)
	}
	if got := days(); !slices.Equal(got, []ArchiveDay{"2026-12-20"}) {
		t.Errorf("days = %v, want the unusable part forgotten", got)
	}

	if err := s.MarkArchivePartPurged(ctx, purging.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	parts, err := s.ListArchiveParts(ctx, ArchiveAuditLogs)
	if err != nil || len(parts) != 1 || parts[0].SHA256 != "a" || parts[0].PurgeStartedAt == nil || parts[0].PurgedAt == nil {
		t.Errorf("parts = %+v, %v, want the first one purged", parts, err)
	}
}

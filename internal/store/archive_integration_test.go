package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestArchiveRowsRoundTrip runs the archive queries against a real MongoDB: a day is
// read whole and in order with fields this version does not know, its ids survive
// extended JSON, and a delete touches nothing outside the day.
func TestArchiveRowsRoundTrip(t *testing.T) {
	uri := testMongoURI()
	if uri == "" {
		t.Skip("FISHOPS_TEST_MONGO_URI not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("neoline_archive_test_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	s := &MongoStore{client: client, database: db}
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

// TestArchivePartRecords proves a part is recorded once, and that only an unpurged one
// can be forgotten.
func TestArchivePartRecords(t *testing.T) {
	uri := testMongoURI()
	if uri == "" {
		t.Skip("FISHOPS_TEST_MONGO_URI not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("neoline_archive_test_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	s := &MongoStore{client: client, database: db}
	if err := s.EnsureArchiveIndexes(ctx, ArchiveAuditLogs); err != nil {
		t.Fatal(err)
	}

	save := func(id, day, key string) bool {
		t.Helper()
		saved, err := s.SaveArchivePart(ctx, ArchivePart{ID: id, Collection: "audit_logs", Day: day, Part: 1, Key: key})
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	if !save("audit_logs/2026-12-21/1", "2026-12-21", "b") || !save("audit_logs/2026-12-20/1", "2026-12-20", "a") {
		t.Error("a new part was not saved")
	}
	if save("audit_logs/2026-12-20/1", "2026-12-20", "from another replica") {
		t.Error("a second replica replaced a recorded part")
	}
	if err := s.MarkArchivePartPurged(ctx, "audit_logs/2026-12-20/1", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"audit_logs/2026-12-20/1", "audit_logs/2026-12-21/1"} {
		if err := s.ForgetArchivePart(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	parts, err := s.ListArchiveParts(ctx, ArchiveAuditLogs)
	if err != nil || len(parts) != 1 || parts[0].Key != "a" || parts[0].PurgedAt == nil {
		t.Errorf("parts = %+v, %v, want only the purged one, unchanged", parts, err)
	}
}

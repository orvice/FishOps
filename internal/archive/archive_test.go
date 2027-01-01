package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// row is one stored document.
type row struct {
	ID bson.ObjectID `bson:"_id"`
	At time.Time     `bson:"at"`
	N  int           `bson:"n"`
}

// fakeStore is an in-memory Store for a single collection.
type fakeStore struct {
	rows  map[bson.ObjectID]row
	parts []store.ArchivePart
	// streamed, when set, runs once after a day has been read.
	streamed func()
}

func (f *fakeStore) EnsureArchiveIndexes(context.Context, store.ArchiveCollection) error { return nil }

func (f *fakeStore) between(from, to time.Time) []row {
	var out []row
	for _, r := range f.rows {
		if !r.At.Before(from) && r.At.Before(to) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func (f *fakeStore) NextArchiveTime(_ context.Context, _ store.ArchiveCollection, from time.Time) (time.Time, bool, error) {
	rows := f.between(from, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(rows) == 0 {
		return time.Time{}, false, nil
	}
	return rows[0].At, true, nil
}

func (f *fakeStore) StreamArchiveRows(_ context.Context, _ store.ArchiveCollection, from, to time.Time, fn func(bson.Raw) error) error {
	for _, r := range f.between(from, to) {
		raw, err := bson.Marshal(r)
		if err != nil {
			return err
		}
		if err := fn(raw); err != nil {
			return err
		}
	}
	if hook := f.streamed; hook != nil {
		f.streamed = nil
		hook()
	}
	return nil
}

func (f *fakeStore) DeleteArchivedRows(_ context.Context, _ store.ArchiveCollection, from, to time.Time, ids []any) error {
	for _, id := range ids {
		if r, ok := f.rows[id.(bson.ObjectID)]; ok && !r.At.Before(from) && r.At.Before(to) {
			delete(f.rows, r.ID)
		}
	}
	return nil
}

func (f *fakeStore) ListArchiveParts(context.Context, store.ArchiveCollection) ([]store.ArchivePart, error) {
	out := append([]store.ArchivePart(nil), f.parts...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) SaveArchivePart(_ context.Context, part store.ArchivePart) (bool, error) {
	for _, p := range f.parts {
		if p.ID == part.ID {
			return false, nil
		}
	}
	f.parts = append(f.parts, part)
	return true, nil
}

func (f *fakeStore) MarkArchivePartPurged(_ context.Context, id string, at time.Time) error {
	for i := range f.parts {
		if f.parts[i].ID == id {
			f.parts[i].PurgedAt = &at
		}
	}
	return nil
}

func (f *fakeStore) ForgetArchivePart(_ context.Context, id string) error {
	for i, p := range f.parts {
		if p.ID == id && p.PurgedAt == nil {
			f.parts = append(f.parts[:i], f.parts[i+1:]...)
			return nil
		}
	}
	return nil
}

// fakeObjects is an in-memory bucket store.
type fakeObjects struct {
	objects map[string][]byte
	// putErr and getErr fail every call.
	putErr, getErr error
	// mangle, when set, changes what is stored.
	mangle func([]byte) []byte
}

func (f *fakeObjects) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if f.putErr != nil {
		return nil, f.putErr
	}
	body, _ := io.ReadAll(in.Body)
	if f.mangle != nil {
		body = f.mangle(body)
	}
	f.objects[*in.Bucket+"/"+*in.Key] = body
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeObjects) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	body, ok := f.objects[*in.Bucket+"/"+*in.Key]
	if !ok {
		return nil, &types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(body))}, nil
}

type fixture struct {
	t       *testing.T
	store   *fakeStore
	objects *fakeObjects
	now     time.Time
}

// today is when the fixture runs; add counts days back from it.
var today = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{t: t, store: &fakeStore{rows: map[bson.ObjectID]row{}}, objects: &fakeObjects{objects: map[string][]byte{}}, now: today}
}

// add stores n rows on the day that is daysAgo days before today.
func (f *fixture) add(daysAgo, n int) {
	start := startOfDay(today).AddDate(0, 0, -daysAgo)
	for i := range n {
		r := row{ID: bson.NewObjectID(), At: start.Add(time.Duration(i) * time.Second), N: i}
		f.store.rows[r.ID] = r
	}
}

func (f *fixture) archiver(retentionDays int) *Archiver {
	a := New(f.store, "fishops", []Source{{
		Collection: store.ArchiveMonitorResults, Objects: f.objects, Bucket: "logs", RetentionDays: retentionDays,
	}}, slog.New(slog.DiscardHandler))
	a.now = func() time.Time { return f.now }
	return a
}

// run does one archive run.
func (f *fixture) run(retentionDays int) {
	a := f.archiver(retentionDays)
	a.runSource(f.t.Context(), a.sources[0])
}

// archived returns every row in the bucket, and fails on one stored twice.
func (f *fixture) archived() map[bson.ObjectID]row {
	f.t.Helper()
	out := map[bson.ObjectID]row{}
	for key, body := range f.objects.objects {
		unzipped, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			f.t.Fatalf("%s: %v", key, err)
		}
		text, err := io.ReadAll(unzipped)
		if err != nil {
			f.t.Fatalf("%s: %v", key, err)
		}
		for line := range strings.Lines(string(text)) {
			var r row
			if err := bson.UnmarshalExtJSON([]byte(line), false, &r); err != nil {
				f.t.Fatalf("%s: %v", key, err)
			}
			if _, twice := out[r.ID]; twice {
				f.t.Errorf("row %s is archived twice", r.ID.Hex())
			}
			out[r.ID] = r
		}
	}
	return out
}

// checkNothingLost fails when a row is neither in MongoDB nor in the bucket.
func (f *fixture) checkNothingLost(all map[bson.ObjectID]row) {
	f.t.Helper()
	archived := f.archived()
	for id, want := range all {
		if _, kept := f.store.rows[id]; kept {
			continue
		}
		if got, ok := archived[id]; !ok || got.N != want.N || !got.At.Equal(want.At) {
			f.t.Errorf("row %s was deleted without a faithful copy", id.Hex())
		}
	}
}

func (f *fixture) snapshot() map[bson.ObjectID]row {
	out := make(map[bson.ObjectID]row, len(f.store.rows))
	for id, r := range f.store.rows {
		out[id] = r
	}
	return out
}

// TestArchivesFinishedDaysOnly proves each finished day becomes one object, that today
// is left alone, and that a repeated run adds nothing.
func TestArchivesFinishedDaysOnly(t *testing.T) {
	f := newFixture(t)
	f.add(0, 5)
	f.add(1, 3)
	f.add(4, 2)
	f.run(0)
	f.run(0)

	if len(f.store.parts) != 2 || len(f.objects.objects) != 2 {
		t.Fatalf("parts = %+v, objects = %d, want one of each per finished day", f.store.parts, len(f.objects.objects))
	}
	part := f.store.parts[1]
	if part.Day != "2026-12-30" || part.Rows != 3 || part.Bucket != "logs" ||
		!strings.HasPrefix(part.Key, "fishops/monitor_results/2026/12/2026-12-30-") || !strings.HasSuffix(part.Key, ".jsonl.gz") {
		t.Errorf("part = %+v", part)
	}
	if len(f.archived()) != 5 || len(f.store.rows) != 10 {
		t.Errorf("%d rows archived and %d kept, want 5 and all 10", len(f.archived()), len(f.store.rows))
	}
}

// TestDaySettlesBeforeItIsArchived covers a probe that started before midnight and is
// written after it.
func TestDaySettlesBeforeItIsArchived(t *testing.T) {
	f := newFixture(t)
	f.add(1, 1)
	f.now = startOfDay(today).Add(settleTime - time.Second)
	f.run(0)
	if len(f.store.parts) != 0 {
		t.Error("yesterday was archived before it settled")
	}
	f.now = f.now.Add(time.Second)
	f.run(0)
	if len(f.store.parts) != 1 {
		t.Error("yesterday was not archived once it had settled")
	}
}

// TestPurgeKeepsTheRetention proves the boundary: 7 full days and today stay.
func TestPurgeKeepsTheRetention(t *testing.T) {
	f := newFixture(t)
	for daysAgo := range 12 {
		f.add(daysAgo, 2)
	}
	all := f.snapshot()
	f.run(7)
	if len(f.store.rows) != 16 {
		t.Errorf("%d rows kept, want 16: today and the 7 days before it", len(f.store.rows))
	}
	oldest := startOfDay(today).AddDate(0, 0, -7)
	for _, r := range f.store.rows {
		if r.At.Before(oldest) {
			t.Errorf("row from %s was kept", r.At)
		}
	}
	f.checkNothingLost(all)
}

// TestLargeDayIsPurgedCompletely crosses the delete batch size, including a day that is
// an exact multiple of it.
func TestLargeDayIsPurgedCompletely(t *testing.T) {
	f := newFixture(t)
	f.add(10, deleteBatch)
	f.add(11, deleteBatch+1)
	all := f.snapshot()
	f.run(7)
	if len(f.store.rows) != 0 {
		t.Errorf("%d rows left", len(f.store.rows))
	}
	f.checkNothingLost(all)
}

// TestNothingIsDeletedWhenS3Fails is the central promise: whatever goes wrong with S3,
// rows stay, and the next good run catches up.
func TestNothingIsDeletedWhenS3Fails(t *testing.T) {
	down := errors.New("connection refused")
	cases := map[string]struct{ fail, recover func(*fakeObjects) }{
		"upload fails":         {func(o *fakeObjects) { o.putErr = down }, func(o *fakeObjects) { o.putErr = nil }},
		"download fails":       {func(o *fakeObjects) { o.getErr = down }, func(o *fakeObjects) { o.getErr = nil }},
		"upload is cut short":  {func(o *fakeObjects) { o.mangle = func(b []byte) []byte { return b[:len(b)/2] } }, func(o *fakeObjects) { o.mangle = nil }},
		"upload stores others": {func(o *fakeObjects) { o.mangle = func([]byte) []byte { return []byte("error page") } }, func(o *fakeObjects) { o.mangle = nil }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.add(10, 3)
			all := f.snapshot()
			c.fail(f.objects)
			f.run(7)
			if len(f.store.rows) != 3 || len(f.store.parts) != 0 {
				t.Fatalf("%d rows and %d parts after the failure, want 3 and 0", len(f.store.rows), len(f.store.parts))
			}
			c.recover(f.objects)
			f.run(7)
			if len(f.store.rows) != 0 {
				t.Errorf("%d rows left after the recovery", len(f.store.rows))
			}
			f.checkNothingLost(all)
		})
	}
}

// TestLostObjectIsArchivedAgain covers an object that disappeared or changed between
// archiving and purging, and a bucket that was replaced.
func TestLostObjectIsArchivedAgain(t *testing.T) {
	cases := map[string]func(*fixture){
		"deleted": func(f *fixture) { clear(f.objects.objects) },
		"changed": func(f *fixture) {
			for key := range f.objects.objects {
				f.objects.objects[key] = []byte("not the archive")
			}
		},
		"other bucket": func(f *fixture) {
			f.store.parts[0].Bucket = "old"
			clear(f.objects.objects)
		},
	}
	for name, lose := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.add(10, 3)
			all := f.snapshot()
			f.run(0)
			lose(f)
			f.run(7)
			if len(f.store.rows) != 3 {
				t.Fatalf("%d rows left, want all 3: their copy is gone", len(f.store.rows))
			}
			f.run(7)
			if len(f.store.rows) != 0 {
				t.Errorf("%d rows left after archiving again", len(f.store.rows))
			}
			f.checkNothingLost(all)
		})
	}
}

// TestTemporaryReadFailureKeepsTheRecord proves an outage while purging does not throw
// away a good archive.
func TestTemporaryReadFailureKeepsTheRecord(t *testing.T) {
	f := newFixture(t)
	f.add(10, 3)
	f.run(0)
	f.objects.getErr = errors.New("503 slow down")
	f.run(7)
	if len(f.store.parts) != 1 || len(f.store.rows) != 3 {
		t.Errorf("parts = %+v, %d rows, want the record and every row kept", f.store.parts, len(f.store.rows))
	}
}

// TestLateRowsGetTheirOwnPart covers rows written to a day after it was archived: they
// are not deleted with it, and are archived next.
func TestLateRowsGetTheirOwnPart(t *testing.T) {
	f := newFixture(t)
	f.add(10, 3)
	f.run(0)
	f.add(10, 1)
	all := f.snapshot()
	f.run(7)
	if len(f.store.rows) != 1 {
		t.Fatalf("%d rows left, want only the late one", len(f.store.rows))
	}
	f.run(7)
	if len(f.store.rows) != 0 || len(f.store.parts) != 2 || f.store.parts[1].ID != "monitor_results/2026-12-21/2" {
		t.Errorf("rows = %d, parts = %+v, want the late row in a second part", len(f.store.rows), f.store.parts)
	}
	f.checkNothingLost(all)
}

// TestConcurrentReplicaCannotReplaceAnArchive has one replica read a day just as
// another finishes purging it, so the first uploads an object with rows missing.
func TestConcurrentReplicaCannotReplaceAnArchive(t *testing.T) {
	f := newFixture(t)
	f.add(10, 3)
	all := f.snapshot()

	// The slow replica has listed the parts, and reads the day after half of it is gone.
	slow := f.archiver(7)
	f.run(7)
	for id, r := range all {
		if r.N == 0 {
			f.store.rows[id] = r
		}
	}
	if err := slow.archiveDay(t.Context(), slow.sources[0], startOfDay(today).AddDate(0, 0, -10), 1); err != nil {
		t.Fatalf("slow replica: %v", err)
	}
	if len(f.store.parts) != 1 || f.store.parts[0].Rows != 3 {
		t.Fatalf("parts = %+v, want the complete one only", f.store.parts)
	}
	if _, err := fetch(t.Context(), slow.sources[0], f.store.parts[0]); err != nil {
		t.Errorf("the complete object was damaged: %v", err)
	}
}

// TestRowsDeletedElsewhereDoNotStopAPurge covers deleting a Server, which removes its
// results while their day is already archived.
func TestRowsDeletedElsewhereDoNotStopAPurge(t *testing.T) {
	f := newFixture(t)
	f.add(10, 3)
	all := f.snapshot()
	f.run(0)
	for id := range f.store.rows {
		delete(f.store.rows, id)
		break
	}
	f.run(7)
	if len(f.store.rows) != 0 || f.store.parts[0].PurgedAt == nil {
		t.Errorf("rows = %d, parts = %+v, want the day purged", len(f.store.rows), f.store.parts)
	}
	f.checkNothingLost(all)
}

// TestLongHistoryIsSpreadOverRuns bounds what one run does.
func TestLongHistoryIsSpreadOverRuns(t *testing.T) {
	f := newFixture(t)
	for daysAgo := 1; daysAgo <= maxDaysPerRun+5; daysAgo++ {
		f.add(daysAgo, 1)
	}
	f.run(0)
	if len(f.store.parts) != maxDaysPerRun {
		t.Errorf("first run archived %d days, want %d", len(f.store.parts), maxDaysPerRun)
	}
	f.run(0)
	if len(f.store.parts) != maxDaysPerRun+5 {
		t.Errorf("second run brought it to %d days, want all %d", len(f.store.parts), maxDaysPerRun+5)
	}
}

// TestRunStopsWithItsContext proves shutdown does not wait for the next tick.
func TestRunStopsWithItsContext(t *testing.T) {
	f := newFixture(t)
	f.add(1, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	f.store.streamed = cancel
	go func() {
		defer close(done)
		f.archiver(0).Run(ctx)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

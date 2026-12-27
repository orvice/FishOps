package ophistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/sshjob"
	"github.com/orvice/FishOps/internal/store"
)

var base = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

// fakeRecords applies windows the way the MongoDB queries do. The same scenarios
// run against a real database in internal/store/operation_history_test.go.
type fakeRecords struct {
	rotations  []store.IPRotationOperation
	audits     []store.AuditLog
	certs      []store.CertificateOperation
	jobResults map[string]store.AuditLog
	reads      []Source
	err        error
}

func window[T any](all []T, w store.OperationWindow, key func(T) (time.Time, string)) []T {
	var out []T
	for _, item := range all {
		at, id := key(item)
		if w.Start != nil && at.Before(*w.Start) || w.End != nil && !at.Before(*w.End) {
			continue
		}
		if b := w.Before; b != nil {
			keep := at.Before(b.At) || at.Equal(b.At) && (b.Inclusive || b.AfterID != "" && id < b.AfterID)
			if !keep {
				continue
			}
		}
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b T) int {
		at, aid := key(a)
		bt, bid := key(b)
		if c := bt.Compare(at); c != 0 {
			return c
		}
		return strings.Compare(bid, aid)
	})
	return out[:min(len(out), int(w.Limit))]
}

func (f *fakeRecords) ListServerIPRotationWindow(_ context.Context, _ string, w store.OperationWindow) ([]store.IPRotationOperation, error) {
	f.reads = append(f.reads, SourceIPRotation)
	return window(f.rotations, w, func(o store.IPRotationOperation) (time.Time, string) { return o.CreatedAt, o.ID }), f.err
}

func (f *fakeRecords) ListServerSSHExecutionWindow(_ context.Context, _ string, w store.OperationWindow) ([]store.AuditLog, error) {
	f.reads = append(f.reads, SourceSSH)
	return window(f.audits, w, func(o store.AuditLog) (time.Time, string) { return o.OccurredAt, o.ID }), f.err
}

func (f *fakeRecords) ListSSHJobResults(_ context.Context, ids []string) (map[string]store.AuditLog, error) {
	out := map[string]store.AuditLog{}
	for _, id := range ids {
		if row, ok := f.jobResults[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}

func (f *fakeRecords) ListServerCertificateWindow(_ context.Context, _ string, w store.OperationWindow) ([]store.CertificateOperation, error) {
	f.reads = append(f.reads, SourceCertificate)
	return window(f.certs, w, func(o store.CertificateOperation) (time.Time, string) { return o.CreatedAt, o.ID }), f.err
}

type fakeJobs map[string]sshjob.Meta

func (f fakeJobs) Status(_ context.Context, id string) (sshjob.Meta, error) {
	if id == "job-outage" {
		return sshjob.Meta{}, sshjob.ErrStoreUnavailable
	}
	if m, ok := f[id]; ok {
		return m, nil
	}
	return sshjob.Meta{}, sshjob.ErrNotFound
}

var everySource = []Source{SourceIPRotation, SourceSSH, SourceCertificate}

// mixedRecords has several records at the same instant, within and across
// sources, and reuses the same ids in every source.
func mixedRecords() *fakeRecords {
	f := &fakeRecords{}
	for i := range 12 {
		at := base.Add(time.Duration(i/4) * time.Minute)
		id := fmt.Sprintf("op-%02d", i)
		f.rotations = append(f.rotations, store.IPRotationOperation{ID: id, Status: "changed", CreatedAt: at})
		f.audits = append(f.audits, store.AuditLog{ID: id, Action: store.AuditActionSSHExec, Success: true, OccurredAt: at,
			Metadata: map[string]string{store.AuditMetaSSHStatus: []string{"succeeded", "failed"}[i%2]}})
		f.certs = append(f.certs, store.CertificateOperation{ID: id, Status: store.CertOpStatusFailed, CreatedAt: at})
	}
	return f
}

func keysOf(ops []Operation) []string {
	out := make([]string, 0, len(ops))
	for _, op := range ops {
		out = append(out, string(op.Source)+"/"+op.OperationID)
	}
	return out
}

func readAll(t *testing.T, s *Service, q Query) []Operation {
	t.Helper()
	var all []Operation
	for range 1000 {
		page, err := s.List(context.Background(), q)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if size := q.PageSize; size > 0 && len(page.Operations) > size {
			t.Fatalf("page has %d operations, want at most %d", len(page.Operations), size)
		}
		all = append(all, page.Operations...)
		if page.NextPageToken == "" {
			return all
		}
		q.PageToken = page.NextPageToken
	}
	t.Fatal("paging did not terminate")
	return nil
}

func TestPagingNeitherSkipsNorRepeatsAtAnyPageSize(t *testing.T) {
	s := New(mixedRecords(), nil)
	for _, outcomes := range [][]Outcome{nil, {OutcomeFailed}, {OutcomeSucceeded, OutcomeUnknown}} {
		want := keysOf(readAll(t, s, Query{Sources: everySource, Outcomes: outcomes, PageSize: maxPageSize}))
		if outcomes == nil && len(want) != 36 {
			t.Fatalf("full timeline has %d operations, want 36", len(want))
		}
		for size := 1; size <= 37; size++ {
			got := keysOf(readAll(t, s, Query{Sources: everySource, Outcomes: outcomes, PageSize: size}))
			if !slices.Equal(got, want) {
				t.Fatalf("outcomes %v, page size %d:\n got %v\nwant %v", outcomes, size, got, want)
			}
		}
	}
}

func TestPagingIsStableWhileNewRecordsArrive(t *testing.T) {
	f := mixedRecords()
	s := New(f, nil)
	want := keysOf(readAll(t, s, Query{Sources: everySource, PageSize: maxPageSize}))
	first, err := s.List(context.Background(), Query{Sources: everySource, PageSize: 5})
	if err != nil {
		t.Fatal(err)
	}
	f.rotations = append(f.rotations, store.IPRotationOperation{ID: "op-new", Status: "accepted", CreatedAt: base.Add(time.Hour)})
	rest := readAll(t, s, Query{Sources: everySource, PageSize: 5, PageToken: first.NextPageToken})
	if got := append(keysOf(first.Operations), keysOf(rest)...); !slices.Equal(got, want) {
		t.Fatalf("a new record shifted the pages:\n got %v\nwant %v", got, want)
	}
}

func TestSparseOutcomeFilterReturnsAResumableShortPage(t *testing.T) {
	f := &fakeRecords{}
	total := maxScanRounds*maxPageSize + 50
	for i := range total {
		status := "changed"
		if i == 0 {
			status = "failed"
		}
		f.rotations = append(f.rotations, store.IPRotationOperation{ID: fmt.Sprintf("op-%05d", i), Status: status, CreatedAt: base.Add(time.Duration(i) * time.Second)})
	}
	q := Query{Sources: everySource, Outcomes: []Outcome{OutcomeFailed}, PageSize: 10}
	page, err := New(f, nil).List(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Operations) != 0 || page.NextPageToken == "" {
		t.Fatalf("got %d operations, token %q; want an empty page that can be continued", len(page.Operations), page.NextPageToken)
	}
	if got := keysOf(readAll(t, New(f, nil), q)); !slices.Equal(got, []string{"ip_rotation/op-00000"}) {
		t.Fatalf("got %v, want the single oldest failure", got)
	}
}

func TestTimeRangeIncludesStartAndExcludesEnd(t *testing.T) {
	start, end := base.Add(time.Minute), base.Add(2*time.Minute)
	for _, op := range readAll(t, New(mixedRecords(), nil), Query{Sources: everySource, Start: &start, End: &end, PageSize: 3}) {
		if !op.StartedAt.Equal(start) {
			t.Fatalf("%s started at %v, outside [%v, %v)", op.OperationID, op.StartedAt, start, end)
		}
	}
}

func TestOnlyRequestedSourcesAreRead(t *testing.T) {
	f := mixedRecords()
	ops := readAll(t, New(f, nil), Query{Sources: []Source{SourceIPRotation}, PageSize: 5})
	if len(ops) != 12 {
		t.Fatalf("got %d operations, want 12", len(ops))
	}
	for _, source := range f.reads {
		if source != SourceIPRotation {
			t.Fatalf("read %s, which was not requested", source)
		}
	}
}

func TestInvalidPageTokens(t *testing.T) {
	for _, token := range []string{"%%%", "bm90LWpzb24", "e30", (&position{at: base, source: "other", id: "x"}).encode()} {
		if _, err := New(mixedRecords(), nil).List(context.Background(), Query{Sources: everySource, PageToken: token}); !errors.Is(err, ErrInvalidPageToken) {
			t.Errorf("token %q: err = %v, want ErrInvalidPageToken", token, err)
		}
	}
}

func TestReadFailureFailsThePage(t *testing.T) {
	want := errors.New("mongo down")
	if _, err := New(&fakeRecords{err: want}, nil).List(context.Background(), Query{Sources: everySource}); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func one(t *testing.T, f *fakeRecords, jobs Jobs) Operation {
	t.Helper()
	ops := readAll(t, New(f, jobs), Query{Sources: everySource})
	if len(ops) != 1 {
		t.Fatalf("got %d operations, want 1", len(ops))
	}
	return ops[0]
}

func TestRotationOutcomes(t *testing.T) {
	for status, want := range map[string]Outcome{
		"accepted":            OutcomeInProgress,
		"changed":             OutcomeSucceeded,
		"unchanged":           OutcomeFailed,
		"failed":              OutcomeFailed,
		"service_unrecovered": OutcomeNeedsAttention,
		"outcome_unknown":     OutcomeNeedsAttention,
		"recovery_failed":     OutcomeNeedsAttention,
		"from_the_future":     OutcomeUnknown,
	} {
		op := one(t, &fakeRecords{rotations: []store.IPRotationOperation{{ID: "r", Status: status, CreatedAt: base}}}, nil)
		if op.Outcome != want || op.RawStatus != status {
			t.Errorf("%s: outcome %s, raw %s; want %s", status, op.Outcome, op.RawStatus, want)
		}
	}
}

func TestCertificateOutcomesAndAttribution(t *testing.T) {
	for status, want := range map[string]Outcome{
		store.CertOpStatusPending:   OutcomeInProgress,
		store.CertOpStatusRunning:   OutcomeInProgress,
		store.CertOpStatusSucceeded: OutcomeSucceeded,
		store.CertOpStatusFailed:    OutcomeFailed,
	} {
		op := one(t, &fakeRecords{certs: []store.CertificateOperation{{ID: "c", Type: store.CertOpTypeRenew, Status: status, CreatedAt: base,
			Trigger: "automatic", Source: "system", ServerIDs: []string{"srv"}}}}, nil)
		if op.Outcome != want || op.Type != "renew" || op.Trigger != "automatic" || op.Entrypoint != "system" || op.ServerInferred {
			t.Errorf("%s: %+v, want outcome %s", status, op, want)
		}
	}
	legacy := one(t, &fakeRecords{certs: []store.CertificateOperation{{ID: "c", Status: store.CertOpStatusSucceeded, CreatedAt: base}}}, nil)
	if !legacy.ServerInferred || legacy.Actor != "" || legacy.Trigger != "" {
		t.Errorf("legacy record must be marked inferred with nothing invented: %+v", legacy)
	}
}

func TestSSHResults(t *testing.T) {
	exec := func(success bool, meta map[string]string) store.AuditLog {
		return store.AuditLog{ID: "a", Source: "mcp", Action: store.AuditActionSSHExec, TokenPrefix: "nlmcp_ab", Success: success, Metadata: meta, DurationMS: 1500, OccurredAt: base}
	}
	start := func(success bool, meta map[string]string) store.AuditLog {
		row := exec(success, meta)
		row.Action = store.AuditActionSSHExecStart
		return row
	}
	finishedAt := base.Add(time.Hour)
	results := map[string]store.AuditLog{
		"job-done": {ResourceID: "job-done", OccurredAt: finishedAt, Metadata: map[string]string{store.AuditMetaSSHStatus: "failed", store.AuditMetaSSHExitCode: "3"}},
		"job-lost": {ResourceID: "job-lost", OccurredAt: finishedAt, Metadata: map[string]string{store.AuditMetaSSHStatus: "lost"}},
	}
	jobs := fakeJobs{
		"job-running":  {Status: sshjob.StatusRunning},
		"job-canceled": {Status: sshjob.StatusCanceled, ExitCode: -1, FinishedAt: finishedAt},
	}
	job := func(id string) map[string]string { return map[string]string{store.AuditMetaSSHJobID: id} }

	for name, tc := range map[string]struct {
		row      store.AuditLog
		outcome  Outcome
		raw      string
		exit     int // -1: none
		finished bool
	}{
		"exec succeeded":              {exec(true, map[string]string{"ssh_status": "succeeded", "exit_code": "0"}), OutcomeSucceeded, "succeeded", 0, true},
		"exec exited nonzero":         {exec(true, map[string]string{"ssh_status": "failed", "exit_code": "2"}), OutcomeFailed, "failed", 2, true},
		"exec timed out":              {exec(false, map[string]string{"ssh_status": "timed_out"}), OutcomeFailed, "timed_out", -1, true},
		"old exec row, call returned": {exec(true, nil), OutcomeUnknown, "", -1, true},
		"old exec row, call failed":   {exec(false, nil), OutcomeFailed, "", -1, true},
		"job result recorded":         {start(true, job("job-done")), OutcomeFailed, "failed", 3, true},
		"job lost":                    {start(true, job("job-lost")), OutcomeUnknown, "lost", -1, true},
		"job running":                 {start(true, job("job-running")), OutcomeInProgress, "running", -1, false},
		"job result only in redis":    {start(true, job("job-canceled")), OutcomeCanceled, "canceled", -1, true},
		"job expired":                 {start(true, job("job-gone")), OutcomeUnknown, "", -1, false},
		"job store unreachable":       {start(true, job("job-outage")), OutcomeUnknown, "", -1, false},
		"old start row":               {start(true, nil), OutcomeUnknown, "", -1, false},
		"job refused":                 {start(false, nil), OutcomeFailed, "", -1, false},
	} {
		t.Run(name, func(t *testing.T) {
			op := one(t, &fakeRecords{audits: []store.AuditLog{tc.row}, jobResults: results}, jobs)
			if op.Outcome != tc.outcome || op.RawStatus != tc.raw {
				t.Errorf("outcome %s raw %q, want %s %q", op.Outcome, op.RawStatus, tc.outcome, tc.raw)
			}
			if got := op.ExitCode; tc.exit < 0 && got != nil || tc.exit >= 0 && (got == nil || *got != tc.exit) {
				t.Errorf("exit code = %v, want %d", got, tc.exit)
			}
			if (op.FinishedAt != nil) != tc.finished {
				t.Errorf("finished_at = %v, want set: %v", op.FinishedAt, tc.finished)
			}
			if op.Actor != "nlmcp_ab" || op.Entrypoint != "mcp" {
				t.Errorf("actor %q entrypoint %q", op.Actor, op.Entrypoint)
			}
		})
	}
}

func TestNothingSensitiveReachesAnOperation(t *testing.T) {
	const secret = "s3cr3t-value"
	f := &fakeRecords{
		audits: []store.AuditLog{{ID: "a", Source: "mcp", Action: store.AuditActionSSHExec, Success: false, OccurredAt: base, RemoteIP: "203.0.113.9",
			Error: "dial: " + secret, Metadata: map[string]string{"command": "mysql -p" + secret, "ssh_status": "failed"}}},
		rotations: []store.IPRotationOperation{{ID: "r", Status: "failed", CreatedAt: base, IdempotencyKey: secret, SlotKey: secret,
			Summary: "provider said token=" + secret + " at https://provider.example/" + secret}},
		certs: []store.CertificateOperation{{ID: "c", Status: store.CertOpStatusFailed, CreatedAt: base, LeaseOwner: secret,
			ErrorSummary:      "order https://ca.example/order/" + secret + " failed",
			PendingTXTRecords: []store.DNSChallengeRecord{{Token: secret, KeyAuth: secret}}}},
	}
	ops := readAll(t, New(f, nil), Query{Sources: everySource})
	if len(ops) != 3 {
		t.Fatalf("got %d operations, want 3", len(ops))
	}
	raw, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{secret, "mysql", "203.0.113.9", "provider.example", "ca.example"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("timeline leaks %q: %s", forbidden, raw)
		}
	}
}

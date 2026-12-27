package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/bootstrap"
	"github.com/orvice/FishOps/internal/ophistory"
	"github.com/orvice/FishOps/internal/sshjob"
	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const historyServer = "srv_tw1"

var (
	historyBase    = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	historySources = []ophistory.Source{ophistory.SourceIPRotation, ophistory.SourceSSH, ophistory.SourceCertificate}
)

func newHistoryStore(t *testing.T) (*store.MongoStore, *mongo.Database) {
	t.Helper()
	st, db := newAcceptanceStore(t)
	// Startup runs this on every boot, so it must be repeatable.
	for range 2 {
		if err := st.EnsureOperationHistoryIndexes(context.Background()); err != nil {
			t.Fatalf("ensure operation history indexes: %v", err)
		}
	}
	return st, db
}

func insert(t *testing.T, db *mongo.Database, collection string, docs ...any) {
	t.Helper()
	if _, err := db.Collection(collection).InsertMany(context.Background(), docs); err != nil {
		t.Fatalf("insert %s: %v", collection, err)
	}
}

func historyKeys(t *testing.T, st *store.MongoStore, q ophistory.Query) []string {
	t.Helper()
	q.ServerID = historyServer
	if q.Sources == nil {
		q.Sources = historySources
	}
	var keys []string
	for range 500 {
		page, err := ophistory.New(st, nil).List(context.Background(), q)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		for _, op := range page.Operations {
			keys = append(keys, string(op.Source)+"/"+op.OperationID)
		}
		if page.NextPageToken == "" {
			return keys
		}
		q.PageToken = page.NextPageToken
	}
	t.Fatal("paging did not terminate")
	return nil
}

func TestOperationHistoryPagingAgainstMongo(t *testing.T) {
	st, db := newHistoryStore(t)
	// Ids repeat across sources and four records per source share each instant.
	for i := range 12 {
		id, at := fmt.Sprintf("op-%02d", i), historyBase.Add(time.Duration(i/4)*time.Minute)
		insert(t, db, "ip_rotation_operations", store.IPRotationOperation{ID: id, ServerID: historyServer, IdempotencyKey: id, Status: "changed", CreatedAt: at})
		insert(t, db, "audit_logs", store.AuditLog{ID: id, Source: "mcp", Action: store.AuditActionSSHExec, ResourceType: "ssh", ResourceID: historyServer, Success: i%2 == 0, OccurredAt: at})
		insert(t, db, "certificate_operations", store.CertificateOperation{ID: id, ManagedCertificateID: "cert-" + id, Status: store.CertOpStatusFailed, ServerIDs: []string{historyServer}, CreatedAt: at})
	}
	full := historyKeys(t, st, ophistory.Query{PageSize: 200})
	if len(full) != 36 {
		t.Fatalf("full timeline has %d operations, want 36", len(full))
	}
	failed := historyKeys(t, st, ophistory.Query{PageSize: 200, Outcomes: []ophistory.Outcome{ophistory.OutcomeFailed}})
	if len(failed) != 18 {
		t.Fatalf("%d failed operations, want 18", len(failed))
	}
	for _, size := range []int{1, 2, 3, 5, 7, 11, 12, 13, 35, 36, 37} {
		if got := historyKeys(t, st, ophistory.Query{PageSize: size}); !slices.Equal(got, full) {
			t.Fatalf("page size %d:\n got %v\nwant %v", size, got, full)
		}
		if got := historyKeys(t, st, ophistory.Query{PageSize: size, Outcomes: []ophistory.Outcome{ophistory.OutcomeFailed}}); !slices.Equal(got, failed) {
			t.Fatalf("page size %d, failed only:\n got %v\nwant %v", size, got, failed)
		}
	}
	start, end := historyBase.Add(time.Minute), historyBase.Add(2*time.Minute)
	if got := historyKeys(t, st, ophistory.Query{PageSize: 5, Start: &start, End: &end}); len(got) != 12 {
		t.Fatalf("time range returned %d operations, want 12", len(got))
	}
}

func TestOperationHistorySSHSelection(t *testing.T) {
	st, db := newHistoryStore(t)
	row := func(id string, mutate func(*store.AuditLog)) store.AuditLog {
		r := store.AuditLog{ID: id, Source: "mcp", Action: store.AuditActionSSHExec, ResourceType: "ssh", ResourceID: historyServer, Success: true, OccurredAt: historyBase}
		mutate(&r)
		return r
	}
	api := func(path string, status int) func(*store.AuditLog) {
		return func(r *store.AuditLog) { r.Source, r.Action, r.Path, r.StatusCode = "api", "read", path, status }
	}
	insert(t, db, "audit_logs",
		row("keep-mcp-exec", func(*store.AuditLog) {}),
		row("keep-mcp-start", func(r *store.AuditLog) { r.Action = store.AuditActionSSHExecStart }),
		row("keep-api-exec", api(store.AuditPathSSHExec, 200)),
		row("keep-api-unreachable", api(store.AuditPathSSHExec, 503)),
		row("drop-api-denied", api(store.AuditPathSSHExec, 403)),
		row("drop-api-ssh-disabled", api(store.AuditPathSSHExec, 412)),
		row("drop-api-test", api("/neoline.v1.SshService/TestConnection", 200)),
		row("drop-mcp-test", func(r *store.AuditLog) { r.Action = "ssh_test_connection" }),
		row("drop-mcp-list", func(r *store.AuditLog) { r.Action = "ssh_job_list" }),
		row("drop-other-server", func(r *store.AuditLog) { r.ResourceID = "srv_vn1" }),
		row("drop-other-resource", func(r *store.AuditLog) { r.ResourceType = "server" }),
	)
	want := []string{"ssh/keep-mcp-start", "ssh/keep-mcp-exec", "ssh/keep-api-unreachable", "ssh/keep-api-exec"}
	if got := historyKeys(t, st, ophistory.Query{}); !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestOperationHistoryKeepsJobResultAfterTheJobExpires(t *testing.T) {
	st, db := newHistoryStore(t)
	insert(t, db, "audit_logs", store.AuditLog{ID: "aud_start", Source: "mcp", Action: store.AuditActionSSHExecStart, ResourceType: "ssh",
		ResourceID: historyServer, Success: true, OccurredAt: historyBase, Metadata: map[string]string{store.AuditMetaSSHJobID: "job-1"}})
	bootstrap.RecordSSHJobResults(st)(sshjob.Completion{
		JobID: "job-1", ServerID: historyServer, Status: sshjob.StatusFailed, ExitCode: 7, FinishedAt: historyBase.Add(time.Minute),
	})
	// No live job store: this is what a reader sees once Redis has dropped the job.
	page, err := ophistory.New(st, nil).List(context.Background(), ophistory.Query{ServerID: historyServer, Sources: historySources})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Operations) != 1 {
		t.Fatalf("got %d operations, want the job once: %+v", len(page.Operations), page.Operations)
	}
	op := page.Operations[0]
	if op.OperationID != "job-1" || op.Outcome != ophistory.OutcomeFailed || op.ExitCode == nil || *op.ExitCode != 7 ||
		op.FinishedAt == nil || !op.FinishedAt.Equal(historyBase.Add(time.Minute)) {
		t.Fatalf("job = %+v", op)
	}
}

func TestOperationHistoryCertificateAttribution(t *testing.T) {
	st, db := newHistoryStore(t)
	insert(t, db, "managed_certificates",
		store.ManagedCertificate{ID: "cert-here", Name: "here", ServerIDs: []string{historyServer}},
		store.ManagedCertificate{ID: "cert-elsewhere", Name: "elsewhere", ServerIDs: []string{"srv_vn1"}},
	)
	legacy := func(id, certID string) bson.M {
		return bson.M{"id": id, "managed_certificate_id": certID, "status": store.CertOpStatusSucceeded, "type": store.CertOpTypeIssue, "created_at": historyBase}
	}
	recorded := func(id, certID string, servers ...string) store.CertificateOperation {
		return store.CertificateOperation{ID: id, ManagedCertificateID: certID, Status: store.CertOpStatusSucceeded, Type: store.CertOpTypeRenew, ServerIDs: append([]string{}, servers...), CreatedAt: historyBase}
	}
	insert(t, db, "certificate_operations",
		legacy("a-legacy-here", "cert-here"),
		legacy("b-legacy-elsewhere", "cert-elsewhere"),
		// Assigned here then, reassigned since: still this Server's history.
		recorded("c-recorded-then", "cert-elsewhere", historyServer),
		// Assigned here now but not when it ran.
		recorded("d-recorded-before-assignment", "cert-here"),
	)
	want := []string{"certificate/c-recorded-then", "certificate/a-legacy-here"}
	if got := historyKeys(t, st, ophistory.Query{}); !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestCreateCertificateOperationRecordsAnEmptyAssignment(t *testing.T) {
	st, db := newHistoryStore(t)
	op, err := st.CreateCertificateOperation(context.Background(), store.CertificateOperation{ManagedCertificateID: "cert", Status: store.CertOpStatusSucceeded})
	if err != nil {
		t.Fatal(err)
	}
	// An empty list means "no servers"; null would read as "not recorded".
	n, err := db.Collection("certificate_operations").CountDocuments(context.Background(), bson.M{"id": op.ID, "server_ids": bson.M{"$type": "array"}})
	if err != nil || n != 1 {
		t.Fatalf("server_ids is not stored as an array (n=%d, err=%v)", n, err)
	}
}

package store

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Audit values that describe SSH executions. They are shared by the writers (the
// Connect and MCP audit layers, the job completion hook) and by the operation
// history reader.
const (
	AuditResourceSSH = "ssh"

	AuditActionSSHExec      = "ssh_exec"
	AuditActionSSHExecStart = "ssh_exec_start"
	// AuditActionSSHJobFinished is written once when an asynchronous job reaches
	// a terminal state. Its resource_id is the job id. Job state itself lives in
	// Redis and expires a day after the job ends, so this row is what keeps the
	// result available afterwards.
	AuditActionSSHJobFinished = "ssh_job_finished"

	// AuditPathSSHExec identifies a synchronous execution through the Connect
	// API, whose generic audit action does not name the method.
	AuditPathSSHExec = "/neoline.v1.SshService/Exec"

	AuditMetaSSHStatus   = "ssh_status"
	AuditMetaSSHExitCode = "exit_code"
	AuditMetaSSHJobID    = "job_id"
	AuditMetaServerID    = "server_id"
)

// sshNotExecutedStatusCodes are the API outcomes that prove no command was sent:
// invalid input, failed authentication or authorization, unknown server, SSH
// disabled, or rate limited.
var sshNotExecutedStatusCodes = []int{400, 401, 403, 404, 409, 412, 429}

// OperationWindow selects a slice of one source's records, newest first, ordered
// by start time and then id. Before resumes a previous read.
type OperationWindow struct {
	// Start is inclusive, End is exclusive. Nil means unbounded.
	Start, End *time.Time
	Before     *OperationPosition
	Limit      int64
}

// OperationPosition is a point in the (time, id) order.
type OperationPosition struct {
	At time.Time
	// Inclusive keeps every record at At. It is set for a source that sorts after
	// the one the previous page stopped in, whose records at At are still unread.
	Inclusive bool
	// AfterID keeps records at At whose id sorts after it, i.e. is smaller. Empty
	// drops every record at At.
	AfterID string
}

func (w OperationWindow) filter(timeField string, base bson.M) bson.M {
	and := []bson.M{base}
	if w.Start != nil {
		and = append(and, bson.M{timeField: bson.M{"$gte": *w.Start}})
	}
	if w.End != nil {
		and = append(and, bson.M{timeField: bson.M{"$lt": *w.End}})
	}
	if b := w.Before; b != nil {
		switch {
		case b.Inclusive:
			and = append(and, bson.M{timeField: bson.M{"$lte": b.At}})
		case b.AfterID != "":
			// The first condition is implied by the second, but only it gives the
			// index scan an upper bound; without it every page rescans the earlier ones.
			and = append(and, bson.M{timeField: bson.M{"$lte": b.At}}, bson.M{"$or": []bson.M{
				{timeField: bson.M{"$lt": b.At}},
				{timeField: b.At, "id": bson.M{"$lt": b.AfterID}},
			}})
		default:
			and = append(and, bson.M{timeField: bson.M{"$lt": b.At}})
		}
	}
	return bson.M{"$and": and}
}

func findOperationWindow[T any](ctx context.Context, coll *mongo.Collection, timeField string, base bson.M, w OperationWindow) ([]T, error) {
	cur, err := coll.Find(ctx, w.filter(timeField, base), options.Find().
		SetSort(bson.D{{Key: timeField, Value: -1}, {Key: "id", Value: -1}}).
		SetLimit(w.Limit))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []T
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListServerIPRotationWindow returns a Server's rotation operations in w.
func (s *MongoStore) ListServerIPRotationWindow(ctx context.Context, serverID string, w OperationWindow) ([]IPRotationOperation, error) {
	return findOperationWindow[IPRotationOperation](ctx, s.ipRotationOperations(), "created_at", bson.M{"server_id": serverID}, w)
}

// ListServerSSHExecutionWindow returns the audit rows of commands run on a
// Server in w. Connection tests, job reads and calls rejected before execution
// are left out.
func (s *MongoStore) ListServerSSHExecutionWindow(ctx context.Context, serverID string, w OperationWindow) ([]AuditLog, error) {
	return findOperationWindow[AuditLog](ctx, s.auditLogs(), "occurred_at", bson.M{
		"resource_type": AuditResourceSSH,
		"resource_id":   serverID,
		"status_code":   bson.M{"$nin": sshNotExecutedStatusCodes},
		"$or": []bson.M{
			{"action": bson.M{"$in": []string{AuditActionSSHExec, AuditActionSSHExecStart}}},
			{"path": AuditPathSSHExec},
		},
	}, w)
}

// ListSSHJobResults returns the recorded terminal rows of the given jobs, keyed
// by job id. Jobs without one are absent.
func (s *MongoStore) ListSSHJobResults(ctx context.Context, jobIDs []string) (map[string]AuditLog, error) {
	out := make(map[string]AuditLog, len(jobIDs))
	if len(jobIDs) == 0 {
		return out, nil
	}
	cur, err := s.auditLogs().Find(ctx, bson.M{
		"resource_type": AuditResourceSSH,
		"resource_id":   bson.M{"$in": jobIDs},
		"action":        AuditActionSSHJobFinished,
	})
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var rows []AuditLog
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ResourceID] = row
	}
	return out, nil
}

// ListServerCertificateWindow returns the certificate operations of a Server in
// w: those recorded with it, plus older records without recorded servers whose
// certificate is assigned to it now.
func (s *MongoStore) ListServerCertificateWindow(ctx context.Context, serverID string, w OperationWindow) ([]CertificateOperation, error) {
	var assigned []string
	if err := s.managedCertificates().Distinct(ctx, "id", bson.M{"server_ids": serverID}).Decode(&assigned); err != nil {
		return nil, err
	}
	base := bson.M{"server_ids": serverID}
	if len(assigned) > 0 {
		base = bson.M{"$or": []bson.M{
			{"server_ids": serverID},
			// Matches a missing or null field, never a recorded empty list.
			{"server_ids": nil, "managed_certificate_id": bson.M{"$in": assigned}},
		}}
	}
	return findOperationWindow[CertificateOperation](ctx, s.certificateOperations(), "created_at", base, w)
}

// EnsureOperationHistoryIndexes creates the indexes the operation history reads
// need beyond those the owning modules already have.
func (s *MongoStore) EnsureOperationHistoryIndexes(ctx context.Context) error {
	if _, err := s.auditLogs().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{
			{Key: "resource_type", Value: 1},
			{Key: "resource_id", Value: 1},
			{Key: "occurred_at", Value: -1},
			{Key: "id", Value: -1},
		},
		Options: options.Index().SetName("by_resource_occurred_at"),
	}); err != nil {
		return err
	}
	_, err := s.certificateOperations().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "server_ids", Value: 1}, {Key: "created_at", Value: -1}},
		Options: options.Index().SetName("server_created"),
	})
	return err
}

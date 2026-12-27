package bootstrap

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/orvice/FishOps/internal/sshjob"
	"github.com/orvice/FishOps/internal/store"
)

type auditSaver interface {
	SaveAuditLog(ctx context.Context, entry store.AuditLog) error
}

// RecordSSHJobResults returns a job completion hook that keeps each job's result
// in the audit log, because the job itself expires from Redis a day after it
// ends. The row holds the status and exit code only, never the command or its
// output. Like every audit write, a failure is logged and does not affect the job.
func RecordSSHJobResults(audit auditSaver) func(sshjob.Completion) {
	return func(c sshjob.Completion) {
		metadata := map[string]string{
			store.AuditMetaServerID:  c.ServerID,
			store.AuditMetaSSHStatus: string(c.Status),
		}
		// A negative code marks a job that never produced an exit status.
		if c.ExitCode >= 0 {
			metadata[store.AuditMetaSSHExitCode] = strconv.Itoa(c.ExitCode)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := audit.SaveAuditLog(ctx, store.AuditLog{
			Source:       "system",
			Action:       store.AuditActionSSHJobFinished,
			ResourceType: store.AuditResourceSSH,
			ResourceID:   c.JobID,
			Success:      c.Status == sshjob.StatusSucceeded,
			Metadata:     metadata,
			OccurredAt:   c.FinishedAt.UTC(),
		}); err != nil {
			slog.Error("save ssh job result", "job_id", c.JobID, "error", err.Error())
		}
	}
}

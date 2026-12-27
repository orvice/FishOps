package bootstrap

import (
	"context"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/sshjob"
	"github.com/orvice/FishOps/internal/store"
)

type savedAudits []store.AuditLog

func (s *savedAudits) SaveAuditLog(_ context.Context, e store.AuditLog) error {
	*s = append(*s, e)
	return nil
}

func TestRecordSSHJobResults(t *testing.T) {
	var saved savedAudits
	hook := RecordSSHJobResults(&saved)
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	hook(sshjob.Completion{JobID: "job-1", ServerID: "srv", Status: sshjob.StatusSucceeded, ExitCode: 0, FinishedAt: at})
	hook(sshjob.Completion{JobID: "job-2", ServerID: "srv", Status: sshjob.StatusTimedOut, ExitCode: -1, FinishedAt: at})

	ok, timedOut := saved[0], saved[1]
	if ok.Action != store.AuditActionSSHJobFinished || ok.ResourceType != "ssh" || ok.ResourceID != "job-1" || !ok.Success ||
		ok.Metadata["exit_code"] != "0" || ok.Metadata["ssh_status"] != "succeeded" || ok.Metadata["server_id"] != "srv" || !ok.OccurredAt.Equal(at) {
		t.Fatalf("succeeded row = %+v", ok)
	}
	if _, has := timedOut.Metadata["exit_code"]; has || timedOut.Success || timedOut.Metadata["ssh_status"] != "timed_out" {
		t.Fatalf("a job without an exit status must not record one: %+v", timedOut)
	}
}

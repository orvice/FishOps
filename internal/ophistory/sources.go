package ophistory

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/orvice/FishOps/internal/iprotation"
	"github.com/orvice/FishOps/internal/sshjob"
	"github.com/orvice/FishOps/internal/store"
)

const (
	typeRotate    = "rotate"
	typeExec      = "exec"
	typeExecAsync = "exec_async"
)

func (s *Service) rotations(ctx context.Context, serverID string, w store.OperationWindow) ([]Operation, error) {
	records, err := s.records.ListServerIPRotationWindow(ctx, serverID, w)
	if err != nil {
		return nil, err
	}
	ops := make([]Operation, 0, len(records))
	for _, r := range records {
		ops = append(ops, Operation{
			Source:      SourceIPRotation,
			OperationID: r.ID,
			recordID:    r.ID,
			Type:        typeRotate,
			Outcome:     rotationOutcome(iprotation.Status(r.Status)),
			RawStatus:   r.Status,
			Actor:       r.Authorization.Actor,
			Entrypoint:  r.Authorization.Source,
			Trigger:     r.Authorization.Trigger,
			Summary:     iprotation.RedactSummary(r.Summary),
			StartedAt:   r.CreatedAt,
			FinishedAt:  r.FinishedAt,
			PreviousIP:  r.PreviousIP,
			ResultIP:    r.ResultIP,
		})
	}
	return ops, nil
}

func rotationOutcome(status iprotation.Status) Outcome {
	switch status {
	case iprotation.StatusAccepted:
		return OutcomeInProgress
	case iprotation.StatusChanged:
		return OutcomeSucceeded
	case iprotation.StatusUnchanged, iprotation.StatusFailed:
		// The provider confirmed the address did not change, which is not what a
		// rotation was asked to do.
		return OutcomeFailed
	case iprotation.StatusOutcomeUnknown, iprotation.StatusServiceUnrecovered, iprotation.StatusRecoveryFailed:
		return OutcomeNeedsAttention
	default:
		return OutcomeUnknown
	}
}

func (s *Service) certificates(ctx context.Context, serverID string, w store.OperationWindow) ([]Operation, error) {
	records, err := s.records.ListServerCertificateWindow(ctx, serverID, w)
	if err != nil {
		return nil, err
	}
	ops := make([]Operation, 0, len(records))
	for _, r := range records {
		op := Operation{
			Source:               SourceCertificate,
			OperationID:          r.ID,
			recordID:             r.ID,
			Outcome:              certificateOutcome(r.Status),
			RawStatus:            r.Status,
			Type:                 certificateType(r.Type),
			Actor:                r.Actor,
			Entrypoint:           r.Source,
			Trigger:              r.Trigger,
			Summary:              iprotation.RedactSummary(firstNonEmpty(r.ErrorSummary, r.Warning)),
			StartedAt:            r.CreatedAt,
			FinishedAt:           r.FinishedAt,
			ManagedCertificateID: r.ManagedCertificateID,
			ServerInferred:       r.ServerIDs == nil,
		}
		if len(r.ConfigSnapshot.Domains) > 0 {
			op.PrimaryDomain = r.ConfigSnapshot.Domains[0]
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func certificateType(t string) string {
	switch t {
	case store.CertOpTypeIssue:
		return "issue"
	case store.CertOpTypeRenew:
		return "renew"
	case store.CertOpTypeRevoke:
		return "revoke"
	default:
		return ""
	}
}

func certificateOutcome(status string) Outcome {
	switch status {
	case store.CertOpStatusPending, store.CertOpStatusRunning:
		return OutcomeInProgress
	case store.CertOpStatusSucceeded:
		return OutcomeSucceeded
	case store.CertOpStatusFailed:
		return OutcomeFailed
	default:
		return OutcomeUnknown
	}
}

// sshExecutions lists commands by their audit row, the only durable record that
// names both the caller and the Server. The command itself is deliberately not
// read out of the row: it can contain secrets.
func (s *Service) sshExecutions(ctx context.Context, serverID string, w store.OperationWindow) ([]Operation, error) {
	rows, err := s.records.ListServerSSHExecutionWindow(ctx, serverID, w)
	if err != nil {
		return nil, err
	}
	var jobIDs []string
	for _, row := range rows {
		if id := row.Metadata[store.AuditMetaSSHJobID]; id != "" {
			jobIDs = append(jobIDs, id)
		}
	}
	results, err := s.records.ListSSHJobResults(ctx, jobIDs)
	if err != nil {
		return nil, err
	}
	ops := make([]Operation, 0, len(rows))
	for _, row := range rows {
		op := Operation{
			Source:      SourceSSH,
			OperationID: row.ID,
			recordID:    row.ID,
			Type:        typeExec,
			Actor:       firstNonEmpty(row.ActorEmail, row.TokenPrefix),
			Entrypoint:  row.Source,
			// Every SSH entry point is a direct request.
			Trigger:   string(iprotation.TriggerManual),
			StartedAt: row.OccurredAt,
		}
		if row.Action == store.AuditActionSSHExecStart {
			op.Type = typeExecAsync
		}
		if jobID := row.Metadata[store.AuditMetaSSHJobID]; jobID != "" {
			op.OperationID = jobID
			s.applyJobResult(ctx, &op, jobID, results)
		} else {
			applyExecResult(&op, row)
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// applyExecResult reads the result of a command that has no job: a synchronous
// one, or a job that was refused or predates job links.
func applyExecResult(op *Operation, row store.AuditLog) {
	op.RawStatus = row.Metadata[store.AuditMetaSSHStatus]
	op.ExitCode = parseExitCode(row.Metadata)
	switch {
	case op.RawStatus != "":
		op.Outcome = sshOutcome(sshjob.Status(op.RawStatus))
	case !row.Success:
		op.Outcome = OutcomeFailed
	default:
		// Older rows only say the call returned, not how the command exited.
		op.Outcome = OutcomeUnknown
	}
	if op.Type == typeExec {
		finished := row.OccurredAt.Add(time.Duration(row.DurationMS) * time.Millisecond)
		op.FinishedAt = &finished
	}
}

func (s *Service) applyJobResult(ctx context.Context, op *Operation, jobID string, results map[string]store.AuditLog) {
	op.Outcome = OutcomeUnknown
	if row, ok := results[jobID]; ok {
		op.RawStatus = row.Metadata[store.AuditMetaSSHStatus]
		op.Outcome = sshOutcome(sshjob.Status(op.RawStatus))
		op.ExitCode = parseExitCode(row.Metadata)
		finished := row.OccurredAt
		op.FinishedAt = &finished
		return
	}
	if s.jobs == nil {
		return
	}
	meta, err := s.jobs.Status(ctx, jobID)
	if err != nil {
		// The timeline stays useful without live job state, so an unreachable job
		// store degrades this entry to unknown instead of failing the page.
		if !errors.Is(err, sshjob.ErrNotFound) {
			s.log.WarnContext(ctx, "read ssh job status", "job_id", jobID, "error", err)
		}
		return
	}
	op.RawStatus = string(meta.Status)
	op.Outcome = sshOutcome(meta.Status)
	if meta.Status.Terminal() {
		if meta.ExitCode >= 0 {
			op.ExitCode = &meta.ExitCode
		}
		if !meta.FinishedAt.IsZero() {
			op.FinishedAt = &meta.FinishedAt
		}
	}
}

func sshOutcome(status sshjob.Status) Outcome {
	switch status {
	case sshjob.StatusRunning:
		return OutcomeInProgress
	case sshjob.StatusSucceeded:
		return OutcomeSucceeded
	case sshjob.StatusFailed, sshjob.StatusTimedOut:
		return OutcomeFailed
	case sshjob.StatusCanceled:
		return OutcomeCanceled
	default:
		// Lost: the replica running it died, so nobody saw how it ended.
		return OutcomeUnknown
	}
}

func parseExitCode(metadata map[string]string) *int {
	code, err := strconv.Atoi(metadata[store.AuditMetaSSHExitCode])
	if err != nil {
		return nil
	}
	return &code
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

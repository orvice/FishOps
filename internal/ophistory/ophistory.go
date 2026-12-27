// Package ophistory presents the operation records other modules own as one
// read-only, per-Server timeline. It keeps no records of its own and offers no
// way to start, retry or change an operation.
package ophistory

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/orvice/FishOps/internal/sshjob"
	"github.com/orvice/FishOps/internal/store"
)

// Source names the module that owns a record. Ids are unique per source only.
type Source string

const (
	SourceCertificate Source = "certificate"
	SourceIPRotation  Source = "ip_rotation"
	SourceSSH         Source = "ssh"
)

// sourceOrder breaks ties between records that started at the same instant. Page
// tokens depend on it, so append new sources instead of reordering.
var sourceOrder = []Source{SourceIPRotation, SourceSSH, SourceCertificate}

// Outcome is the cross-module reading of a record's own status.
type Outcome string

const (
	OutcomeInProgress     Outcome = "in_progress"
	OutcomeSucceeded      Outcome = "succeeded"
	OutcomeFailed         Outcome = "failed"
	OutcomeCanceled       Outcome = "canceled"
	OutcomeNeedsAttention Outcome = "needs_attention"
	OutcomeUnknown        Outcome = "unknown"
)

// Operation is one redacted timeline entry. It has no field for commands,
// command output, endpoints, credentials or certificate material.
type Operation struct {
	Source      Source
	OperationID string
	Type        string
	Outcome     Outcome
	// RawStatus is the owning module's status, empty when not recorded.
	RawStatus string
	// Actor, Entrypoint and Trigger are empty when not recorded.
	Actor      string
	Entrypoint string
	Trigger    string
	Summary    string
	StartedAt  time.Time
	FinishedAt *time.Time

	ExitCode             *int
	PreviousIP           string
	ResultIP             string
	ManagedCertificateID string
	PrimaryDomain        string
	// ServerInferred marks a record matched through its certificate's current
	// assignment because it predates server attribution.
	ServerInferred bool

	// recordID orders and resumes within a source. It differs from OperationID for
	// asynchronous SSH jobs, which are listed by the audit row that started them.
	recordID string
}

// ErrInvalidPageToken is returned for a token this package did not issue.
var ErrInvalidPageToken = errors.New("invalid page_token")

const (
	defaultPageSize = 50
	maxPageSize     = 200
	// maxScanRounds bounds one request when an outcome filter skips most records;
	// the caller continues with the returned token.
	maxScanRounds = 5
)

// Query selects a page. Sources must already be limited to what the caller may
// view: records outside it are never read.
type Query struct {
	ServerID   string
	Sources    []Source
	Outcomes   []Outcome
	Start, End *time.Time
	PageSize   int
	PageToken  string
}

// Page is one page of a timeline, newest first.
type Page struct {
	Operations    []Operation
	NextPageToken string
}

// Records reads the owning modules' collections.
type Records interface {
	ListServerIPRotationWindow(ctx context.Context, serverID string, w store.OperationWindow) ([]store.IPRotationOperation, error)
	ListServerSSHExecutionWindow(ctx context.Context, serverID string, w store.OperationWindow) ([]store.AuditLog, error)
	ListSSHJobResults(ctx context.Context, jobIDs []string) (map[string]store.AuditLog, error)
	ListServerCertificateWindow(ctx context.Context, serverID string, w store.OperationWindow) ([]store.CertificateOperation, error)
}

// Jobs reports the live state of asynchronous SSH jobs. *sshjob.Manager
// implements it.
type Jobs interface {
	Status(ctx context.Context, jobID string) (sshjob.Meta, error)
}

// Service builds timelines.
type Service struct {
	records Records
	jobs    Jobs
	log     *slog.Logger
}

// New returns a Service. jobs may be nil when asynchronous SSH is not enabled.
func New(records Records, jobs Jobs) *Service {
	return &Service{records: records, jobs: jobs, log: slog.Default().With("component", "ophistory")}
}

// List returns one page of a Server's timeline.
func (s *Service) List(ctx context.Context, q Query) (Page, error) {
	pos, err := decodeToken(q.PageToken)
	if err != nil {
		return Page{}, err
	}
	size := q.PageSize
	if size <= 0 {
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	batch := size + 1
	if len(q.Outcomes) > 0 {
		// Outcomes are derived after reading, so read ahead further.
		batch = maxPageSize + 1
	}

	var page Page
	for range maxScanRounds {
		ops, err := s.nextBatch(ctx, q, pos, batch)
		if err != nil {
			return Page{}, err
		}
		// The extra record only proves that more follow.
		more := len(ops) == batch
		if more {
			ops = ops[:batch-1]
		}
		for i, op := range ops {
			pos = &position{at: op.StartedAt, source: op.Source, id: op.recordID}
			if len(q.Outcomes) > 0 && !slices.Contains(q.Outcomes, op.Outcome) {
				continue
			}
			page.Operations = append(page.Operations, op)
			if len(page.Operations) == size {
				if more || i < len(ops)-1 {
					page.NextPageToken = pos.encode()
				}
				return page, nil
			}
		}
		if !more {
			return page, nil
		}
	}
	page.NextPageToken = pos.encode()
	return page, nil
}

// nextBatch returns up to limit records after pos across the queried sources.
// Every source contributes its own next limit records, so the first limit of the
// merged list are exactly the timeline's next ones.
func (s *Service) nextBatch(ctx context.Context, q Query, pos *position, limit int) ([]Operation, error) {
	var ops []Operation
	for rank, source := range sourceOrder {
		if !slices.Contains(q.Sources, source) {
			continue
		}
		window := store.OperationWindow{Start: q.Start, End: q.End, Limit: int64(limit), Before: pos.within(rank)}
		var (
			got []Operation
			err error
		)
		switch source {
		case SourceIPRotation:
			got, err = s.rotations(ctx, q.ServerID, window)
		case SourceSSH:
			got, err = s.sshExecutions(ctx, q.ServerID, window)
		case SourceCertificate:
			got, err = s.certificates(ctx, q.ServerID, window)
		}
		if err != nil {
			return nil, err
		}
		ops = append(ops, got...)
	}
	slices.SortFunc(ops, compareOperations)
	if len(ops) > limit {
		ops = ops[:limit]
	}
	return ops, nil
}

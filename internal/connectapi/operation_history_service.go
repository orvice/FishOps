package connectapi

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/ophistory"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

// WithOperationHistory attaches the read-only operation timeline. Without it
// ListServerOperations answers failed_precondition rather than an empty timeline.
func WithOperationHistory(history *ophistory.Service) Option {
	return func(s *Service) { s.operationHistory = history }
}

// operationHistorySources returns the sources role may see on a timeline. Each
// follows the read rule of the module that owns the records, so the timeline
// never shows a caller something the module itself would refuse.
func operationHistorySources(role string) []ophistory.Source {
	var sources []ophistory.Source
	if hasIPRotationPermission(role, ipRotationPermView) {
		sources = append(sources, ophistory.SourceIPRotation)
	}
	if role == store.RoleAdmin {
		sources = append(sources, ophistory.SourceSSH, ophistory.SourceCertificate)
	}
	return sources
}

func isOperationHistoryProcedure(procedure string) bool {
	service, _ := splitProcedure(procedure)
	return service == "OperationHistoryService"
}

func (s *Service) ListServerOperations(ctx context.Context, req *connect.Request[pb.ListServerOperationsRequest]) (*connect.Response[pb.ListServerOperationsResponse], error) {
	if s.operationHistory == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("operation history is not available"))
	}
	serverID := req.Msg.GetServerId()
	if serverID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("server_id is required"))
	}
	session, _ := sessionFromContext(ctx)
	available := operationHistorySources(session.Role)
	sources := available
	if requested := req.Msg.GetSources(); len(requested) > 0 {
		sources = make([]ophistory.Source, 0, len(requested))
		for _, p := range requested {
			source, ok := operationSourceFromProto[p]
			if !ok {
				return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid source %v", p))
			}
			if !slices.Contains(available, source) {
				return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("source %s is not visible to this role", source))
			}
			sources = append(sources, source)
		}
	}
	var outcomes []ophistory.Outcome
	for _, p := range req.Msg.GetOutcomes() {
		outcome, ok := operationOutcomeFromProto[p]
		if !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid outcome %v", p))
		}
		outcomes = append(outcomes, outcome)
	}
	if _, err := s.store.GetServer(ctx, serverID); err != nil {
		return nil, toConnectError(err)
	}
	page, err := s.operationHistory.List(ctx, ophistory.Query{
		ServerID:  serverID,
		Sources:   sources,
		Outcomes:  outcomes,
		Start:     tsToTimePtr(req.Msg.GetStartTime()),
		End:       tsToTimePtr(req.Msg.GetEndTime()),
		PageSize:  int(min(req.Msg.GetPageSize(), 1000)),
		PageToken: req.Msg.GetPageToken(),
	})
	if errors.Is(err, ophistory.ErrInvalidPageToken) {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err != nil {
		return nil, toConnectError(err)
	}
	out := &pb.ListServerOperationsResponse{NextPageToken: page.NextPageToken}
	for _, source := range available {
		out.AvailableSources = append(out.AvailableSources, operationSourceToProto(source))
	}
	for _, op := range page.Operations {
		out.Operations = append(out.Operations, serverOperationToProto(serverID, op))
	}
	return connect.NewResponse(out), nil
}

var operationSourceFromProto = map[pb.OperationHistorySource]ophistory.Source{
	pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_IP_ROTATION: ophistory.SourceIPRotation,
	pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_SSH:         ophistory.SourceSSH,
	pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_CERTIFICATE: ophistory.SourceCertificate,
}

var operationOutcomeFromProto = map[pb.OperationOutcome]ophistory.Outcome{
	pb.OperationOutcome_OPERATION_OUTCOME_IN_PROGRESS:     ophistory.OutcomeInProgress,
	pb.OperationOutcome_OPERATION_OUTCOME_SUCCEEDED:       ophistory.OutcomeSucceeded,
	pb.OperationOutcome_OPERATION_OUTCOME_FAILED:          ophistory.OutcomeFailed,
	pb.OperationOutcome_OPERATION_OUTCOME_CANCELED:        ophistory.OutcomeCanceled,
	pb.OperationOutcome_OPERATION_OUTCOME_NEEDS_ATTENTION: ophistory.OutcomeNeedsAttention,
	pb.OperationOutcome_OPERATION_OUTCOME_UNKNOWN:         ophistory.OutcomeUnknown,
}

func operationSourceToProto(source ophistory.Source) pb.OperationHistorySource {
	for p, s := range operationSourceFromProto {
		if s == source {
			return p
		}
	}
	return pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_UNSPECIFIED
}

func operationOutcomeToProto(outcome ophistory.Outcome) pb.OperationOutcome {
	for p, o := range operationOutcomeFromProto {
		if o == outcome {
			return p
		}
	}
	return pb.OperationOutcome_OPERATION_OUTCOME_UNSPECIFIED
}

func operationTriggerToProto(trigger string) pb.OperationTrigger {
	switch trigger {
	case "manual":
		return pb.OperationTrigger_OPERATION_TRIGGER_MANUAL
	case "automatic":
		return pb.OperationTrigger_OPERATION_TRIGGER_AUTOMATIC
	case "approval":
		return pb.OperationTrigger_OPERATION_TRIGGER_APPROVAL
	default:
		return pb.OperationTrigger_OPERATION_TRIGGER_UNSPECIFIED
	}
}

func serverOperationToProto(serverID string, op ophistory.Operation) *pb.ServerOperation {
	out := &pb.ServerOperation{
		Source:               operationSourceToProto(op.Source),
		OperationId:          op.OperationID,
		ServerId:             serverID,
		Type:                 op.Type,
		Outcome:              operationOutcomeToProto(op.Outcome),
		RawStatus:            op.RawStatus,
		Actor:                op.Actor,
		Entrypoint:           op.Entrypoint,
		Trigger:              operationTriggerToProto(op.Trigger),
		Summary:              op.Summary,
		StartedAt:            timeToTS(op.StartedAt),
		PreviousIp:           op.PreviousIP,
		ResultIp:             op.ResultIP,
		ManagedCertificateId: op.ManagedCertificateID,
		PrimaryDomain:        op.PrimaryDomain,
		ServerInferred:       op.ServerInferred,
	}
	if op.FinishedAt != nil {
		out.FinishedAt = timeToTS(*op.FinishedAt)
	}
	if op.ExitCode != nil {
		code := int32(*op.ExitCode)
		out.ExitCode = &code
	}
	return out
}

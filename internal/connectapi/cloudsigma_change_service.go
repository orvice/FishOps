package connectapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/change"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

// WithCloudSigmaChanges attaches the controlled address change. Without it every
// server reports that it has no CloudSigma binding.
func WithCloudSigmaChanges(svc *change.Service) Option {
	return func(s *Service) { s.cloudSigmaChanges = svc }
}

var errCloudSigmaUnbound = connect.NewError(connect.CodeFailedPrecondition, errors.New("this server has no enabled CloudSigma binding"))

// cloudSigmaChangeError maps the change and cloudsigma errors. Their messages are
// built from fixed strings and codes, so they are safe to return.
func cloudSigmaChangeError(err error) error {
	var refused *change.NotEligibleError
	var upstream *cloudsigma.Error
	switch {
	case errors.Is(err, cloudsigma.ErrUnboundInstance), errors.Is(err, cloudsigma.ErrBindingsDisabled):
		return errCloudSigmaUnbound
	case errors.As(err, &refused), errors.Is(err, change.ErrInFlight), errors.Is(err, change.ErrNotRecoverable), errors.Is(err, change.ErrDefinitionChanged):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, change.ErrInvalidRequest):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, change.ErrIdempotencyConflict):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, change.ErrStale):
		return connect.NewError(connect.CodeAborted, err)
	case errors.Is(err, change.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.As(err, &upstream):
		return connect.NewError(connect.CodeUnavailable, errors.New("CloudSigma could not be read"))
	default:
		return toConnectError(err)
	}
}

func (s *Service) GetCloudSigmaChangeSettings(_ context.Context, req *connect.Request[pb.GetCloudSigmaChangeSettingsRequest]) (*connect.Response[pb.GetCloudSigmaChangeSettingsResponse], error) {
	out := &pb.CloudSigmaChangeSettings{}
	if s.cloudSigmaChanges != nil {
		settings, err := s.cloudSigmaChanges.Settings(req.Msg.GetServerId())
		if err == nil {
			out = cloudSigmaSettingsToProto(settings)
		} else if !errors.Is(err, cloudsigma.ErrUnboundInstance) && !errors.Is(err, cloudsigma.ErrBindingsDisabled) {
			return nil, cloudSigmaChangeError(err)
		}
	}
	return connect.NewResponse(&pb.GetCloudSigmaChangeSettingsResponse{Settings: out}), nil
}

func (s *Service) PreflightCloudSigmaChange(ctx context.Context, req *connect.Request[pb.PreflightCloudSigmaChangeRequest]) (*connect.Response[pb.PreflightCloudSigmaChangeResponse], error) {
	if s.cloudSigmaChanges == nil {
		return nil, errCloudSigmaUnbound
	}
	plan, err := s.cloudSigmaChanges.Preflight(ctx, req.Msg.GetServerId(), cloudSigmaModeFromProto[req.Msg.GetMode()], req.Msg.GetTargetIp())
	if err != nil {
		return nil, cloudSigmaChangeError(err)
	}
	return connect.NewResponse(&pb.PreflightCloudSigmaChangeResponse{Plan: cloudSigmaPlanToProto(plan)}), nil
}

func (s *Service) SubmitCloudSigmaChange(ctx context.Context, req *connect.Request[pb.SubmitCloudSigmaChangeRequest]) (*connect.Response[pb.SubmitCloudSigmaChangeResponse], error) {
	if s.cloudSigmaChanges == nil {
		return nil, errCloudSigmaUnbound
	}
	session, _ := sessionFromContext(ctx)
	submit := change.SubmitRequest{
		ServerID:          req.Msg.GetServerId(),
		Mode:              cloudSigmaModeFromProto[req.Msg.GetMode()],
		TargetIP:          req.Msg.GetTargetIp(),
		ExpectedCurrentIP: req.Msg.GetExpectedCurrentIp(),
		IdempotencyKey:    req.Msg.GetIdempotencyKey(),
		Window:            time.Duration(req.Msg.GetWindowSeconds()) * time.Second,
		Reason:            req.Msg.GetReason(),
		Actor:             session.Email,
	}
	for _, ack := range req.Msg.GetAcknowledgements() {
		value, ok := cloudSigmaAckFromProto[ack]
		if !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid acknowledgement %v", ack))
		}
		submit.Acknowledgements = append(submit.Acknowledgements, value)
	}
	recordAuditMetadata(ctx, "mode", string(submit.Mode))
	op, replayed, err := s.cloudSigmaChanges.Submit(ctx, submit)
	if err != nil {
		return nil, cloudSigmaChangeError(err)
	}
	recordAuditMetadata(ctx, "operation_id", op.ID)
	return connect.NewResponse(&pb.SubmitCloudSigmaChangeResponse{Change: cloudSigmaChangeToProto(op), Replayed: replayed}), nil
}

func (s *Service) GetCloudSigmaChange(ctx context.Context, req *connect.Request[pb.GetCloudSigmaChangeRequest]) (*connect.Response[pb.GetCloudSigmaChangeResponse], error) {
	if s.cloudSigmaChanges == nil {
		return nil, errCloudSigmaUnbound
	}
	op, err := s.cloudSigmaChanges.Get(ctx, req.Msg.GetServerId(), req.Msg.GetOperationId())
	if err != nil {
		return nil, cloudSigmaChangeError(err)
	}
	return connect.NewResponse(&pb.GetCloudSigmaChangeResponse{Change: cloudSigmaChangeToProto(op)}), nil
}

func (s *Service) ListCloudSigmaChanges(ctx context.Context, req *connect.Request[pb.ListCloudSigmaChangesRequest]) (*connect.Response[pb.ListCloudSigmaChangesResponse], error) {
	if s.cloudSigmaChanges == nil {
		return connect.NewResponse(&pb.ListCloudSigmaChangesResponse{}), nil
	}
	ops, next, err := s.cloudSigmaChanges.List(ctx, req.Msg.GetServerId(), pageLimit(req.Msg.GetPageSize()), req.Msg.GetPageToken())
	if err != nil {
		return nil, cloudSigmaChangeError(err)
	}
	out := &pb.ListCloudSigmaChangesResponse{NextPageToken: next}
	for _, op := range ops {
		out.Changes = append(out.Changes, cloudSigmaChangeToProto(op))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) RecoverCloudSigmaChange(ctx context.Context, req *connect.Request[pb.RecoverCloudSigmaChangeRequest]) (*connect.Response[pb.RecoverCloudSigmaChangeResponse], error) {
	if s.cloudSigmaChanges == nil {
		return nil, errCloudSigmaUnbound
	}
	var recovery func(ctx context.Context, serverID, id, actor string) (change.Operation, error)
	switch req.Msg.GetAction() {
	case pb.CloudSigmaChangeRecovery_CLOUD_SIGMA_CHANGE_RECOVERY_START:
		recordAuditMetadata(ctx, "recovery", "start")
		recovery = s.cloudSigmaChanges.RecoverStart
	case pb.CloudSigmaChangeRecovery_CLOUD_SIGMA_CHANGE_RECOVERY_CLOSE:
		recordAuditMetadata(ctx, "recovery", "close")
		recovery = s.cloudSigmaChanges.Close
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("action is required"))
	}
	session, _ := sessionFromContext(ctx)
	op, err := recovery(ctx, req.Msg.GetServerId(), req.Msg.GetOperationId(), session.Email)
	if err != nil {
		return nil, cloudSigmaChangeError(err)
	}
	return connect.NewResponse(&pb.RecoverCloudSigmaChangeResponse{Change: cloudSigmaChangeToProto(op)}), nil
}

var cloudSigmaModeFromProto = map[pb.CloudSigmaChangeMode]change.Mode{
	pb.CloudSigmaChangeMode_CLOUD_SIGMA_CHANGE_MODE_RENEW_DYNAMIC: change.ModeRenewDynamic,
	pb.CloudSigmaChangeMode_CLOUD_SIGMA_CHANGE_MODE_SWITCH_STATIC: change.ModeSwitchStatic,
}

var cloudSigmaAckFromProto = map[pb.CloudSigmaChangeAcknowledgement]change.Acknowledgement{
	pb.CloudSigmaChangeAcknowledgement_CLOUD_SIGMA_CHANGE_ACKNOWLEDGEMENT_DOWNTIME:           change.AckDowntime,
	pb.CloudSigmaChangeAcknowledgement_CLOUD_SIGMA_CHANGE_ACKNOWLEDGEMENT_COST:               change.AckCost,
	pb.CloudSigmaChangeAcknowledgement_CLOUD_SIGMA_CHANGE_ACKNOWLEDGEMENT_ROLLBACK_LIMITS:    change.AckRollback,
	pb.CloudSigmaChangeAcknowledgement_CLOUD_SIGMA_CHANGE_ACKNOWLEDGEMENT_OUT_OF_BAND_ACCESS: change.AckOutOfBand,
}

var cloudSigmaStatusToProto = map[change.Status]pb.CloudSigmaChangeStatus{
	change.StatusRunning:            pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_RUNNING,
	change.StatusNeedsAttention:     pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_NEEDS_ATTENTION,
	change.StatusSucceeded:          pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_SUCCEEDED,
	change.StatusUnchanged:          pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_UNCHANGED,
	change.StatusServiceUnrecovered: pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_SERVICE_UNRECOVERED,
	change.StatusAborted:            pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_ABORTED,
	change.StatusClosed:             pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_CLOSED,
}

func cloudSigmaModeToProto(mode change.Mode) pb.CloudSigmaChangeMode {
	for p, m := range cloudSigmaModeFromProto {
		if m == mode {
			return p
		}
	}
	return pb.CloudSigmaChangeMode_CLOUD_SIGMA_CHANGE_MODE_UNSPECIFIED
}

func cloudSigmaSettingsToProto(settings cloudsigma.ChangeSettings) *pb.CloudSigmaChangeSettings {
	out := &pb.CloudSigmaChangeSettings{
		Configured: true, ChangeEnabled: settings.Enabled,
		DdnsHostname: settings.DDNSHostname, TlsEndpoint: settings.TLSEndpoint,
	}
	// Only the host, as for the other rotation: the path may be private.
	if u, err := url.Parse(settings.VerifyHTTPSURL); err == nil {
		out.VerifyHttpsHost = u.Host
	}
	return out
}

func cloudSigmaRollbackToProto(rollback *change.Rollback) *pb.CloudSigmaChangeRollback {
	if rollback == nil {
		return nil
	}
	return &pb.CloudSigmaChangeRollback{
		State: string(rollback.State), Reason: string(rollback.Reason), CheckedAt: timeToTS(rollback.CheckedAt),
	}
}

func cloudSigmaPlanToProto(plan change.Plan) *pb.CloudSigmaChangePlan {
	out := &pb.CloudSigmaChangePlan{
		InstanceStatus: plan.InstanceStatus,
		CurrentIp:      plan.CurrentIP,
		AssignmentMode: string(plan.Report.Mode),
		Rollback:       cloudSigmaRollbackToProto(&plan.Rollback),
		Settings:       cloudSigmaSettingsToProto(plan.Settings),
	}
	for _, block := range plan.Blocks {
		out.Blocks = append(out.Blocks, string(block))
		if block == change.CodePreflightBlocked {
			for _, reason := range plan.Report.BlockingReasons {
				out.PreflightReasons = append(out.PreflightReasons, string(reason))
			}
		}
	}
	if plan.Target != nil {
		out.Target = &pb.CloudSigmaChangeTarget{
			Ipv4: plan.Target.IPv4, Owned: plan.Target.Owned(), SubscriptionStatus: plan.Target.SubscriptionStatus,
			SubscriptionEnds: plan.Target.SubscriptionEnds, AutoRenew: plan.Target.AutoRenew, Holder: string(plan.Target.Holder),
		}
	}
	for _, required := range change.RequiredAcknowledgements {
		for p, ack := range cloudSigmaAckFromProto {
			if ack == required {
				out.RequiredAcknowledgements = append(out.RequiredAcknowledgements, p)
			}
		}
	}
	return out
}

func cloudSigmaChangeToProto(op change.Operation) *pb.CloudSigmaChange {
	out := &pb.CloudSigmaChange{
		OperationId:     op.ID,
		ServerId:        op.ServerID,
		Mode:            cloudSigmaModeToProto(op.Mode),
		Status:          cloudSigmaStatusToProto[op.Status],
		Phase:           string(op.Phase),
		Code:            string(op.Code),
		PreviousIp:      op.PreviousIP,
		TargetIp:        op.TargetIP,
		ResultIp:        op.ResultIP,
		AddressOutcome:  string(op.Address),
		InstanceStatus:  op.InstanceStatus,
		ObservedAt:      timeToTSPtr(op.ObservedAt),
		Rollback:        cloudSigmaRollbackToProto(op.Rollback),
		Actor:           op.Actor,
		Reason:          op.Reason,
		AuthorizedUntil: timeToTS(op.AuthorizedUntil),
		ClosedBy:        op.ClosedBy,
		CreatedAt:       timeToTS(op.CreatedAt),
		FinishedAt:      timeToTSPtr(op.FinishedAt),
		CanStart:        op.CanStart(),
	}
	for _, write := range op.Writes {
		out.Writes = append(out.Writes, &pb.CloudSigmaChangeWrite{
			Kind: string(write.Kind), State: string(write.State), HttpStatus: int32(write.HTTPStatus),
			Reason: string(write.Reason), AuthorizedBy: write.AuthorizedBy, DispatchedAt: timeToTSPtr(write.DispatchedAt), Attempts: int32(write.Attempts),
		})
	}
	for _, check := range op.Checks {
		out.Checks = append(out.Checks, &pb.CloudSigmaChangeCheck{
			Kind: string(check.Kind), State: string(check.State), Attempts: int32(check.Attempts), CheckedAt: timeToTSPtr(check.CheckedAt),
		})
	}
	return out
}

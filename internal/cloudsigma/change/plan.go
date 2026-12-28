package change

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/iprotation"
)

// The maintenance window a submission may authorize.
const (
	DefaultWindow = 30 * time.Minute
	MinWindow     = 5 * time.Minute
	MaxWindow     = 4 * time.Hour
)

// Plan is the live answer to "could this change run now, and what would it mean".
// Building one only reads.
type Plan struct {
	ServerID     string
	Region       cloudsigma.Region
	InstanceUUID string
	Mode         Mode
	TargetIP     string
	// Blocks is empty exactly when the change may be submitted.
	Blocks         []Code
	Report         cloudsigma.Report
	InstanceStatus string
	CurrentIP      string
	Target         *cloudsigma.AddressControl
	// Rollback is what would be true of the current address after the change, going
	// by the account's present hold on it.
	Rollback Rollback
	Settings cloudsigma.ChangeSettings

	layout string
}

func (p *Plan) block(code Code) {
	if !slices.Contains(p.Blocks, code) {
		p.Blocks = append(p.Blocks, code)
	}
}

// Settings returns the change settings of a server, or an error matching
// cloudsigma.ErrUnboundInstance or ErrBindingsDisabled when it has none.
func (s *Service) Settings(serverID string) (cloudsigma.ChangeSettings, error) {
	target, err := s.targets.ChangeTarget(serverID)
	if err != nil {
		return cloudsigma.ChangeSettings{}, err
	}
	return target.Settings(), nil
}

// Preflight builds the plan for a change without recording anything.
func (s *Service) Preflight(ctx context.Context, serverID string, mode Mode, targetIP string) (Plan, error) {
	targetIP, err := normalizeTarget(mode, targetIP)
	if err != nil {
		return Plan{}, err
	}
	target, err := s.targets.ChangeTarget(serverID)
	if err != nil {
		return Plan{}, err
	}
	return s.plan(ctx, target, serverID, mode, targetIP, "")
}

func normalizeTarget(mode Mode, targetIP string) (string, error) {
	if !mode.Valid() {
		return "", fmt.Errorf("%w: unknown mode", ErrInvalidRequest)
	}
	targetIP = strings.TrimSpace(targetIP)
	if targetIP == "" {
		return "", nil
	}
	address, err := iprotation.ParsePublicIPv4(targetIP)
	if err != nil {
		return "", fmt.Errorf("%w: the target is not a public IPv4 address", ErrInvalidRequest)
	}
	return address.String(), nil
}

// plan reads everything a change depends on. self is the operation being
// re-checked, which does not conflict with itself.
func (s *Service) plan(ctx context.Context, target *cloudsigma.ChangeTarget, serverID string, mode Mode, targetIP, self string) (Plan, error) {
	p := Plan{
		ServerID: serverID, Region: target.Region(), InstanceUUID: target.InstanceUUID(),
		Mode: mode, TargetIP: targetIP, Settings: target.Settings(),
	}
	if !p.Settings.Enabled {
		p.block(CodeChangeDisabled)
	}
	current, err := s.store.FindCloudSigmaChangeInFlight(ctx, p.Region, p.InstanceUUID)
	if err == nil && current.ID != self {
		p.block(CodeInFlight)
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return Plan{}, err
	}
	conflict, err := s.conflict(ctx, serverID)
	if err != nil {
		return Plan{}, err
	}
	if conflict {
		p.block(CodeRotationConflict)
	}

	state, err := target.Instance(ctx)
	if err != nil {
		p.block(CodeUpstreamUnreadable)
	} else {
		p.InstanceStatus, p.layout = state.Status, state.Layout
		if state.Status != cloudsigma.InstanceRunning {
			p.block(CodeNotRunning)
		}
		if mode == ModeSwitchStatic && !state.Editable {
			p.block(CodeNICUnsupported)
		}
	}
	p.Report = target.Preflight(ctx)
	p.CurrentIP = p.Report.RuntimeIPv4
	if state.PublicIPv4 != p.CurrentIP {
		// The two reads disagree, so the address is moving under us.
		p.block(CodeUpstreamUnreadable)
	}
	if !reportAllows(mode, p.Report) {
		if mode == ModeRenewDynamic && (p.Report.Mode == cloudsigma.ModeStatic || p.Report.Mode == cloudsigma.ModeManual) {
			p.block(CodeNotDynamic)
		}
		p.block(CodePreflightBlocked)
	}
	if err := s.planTarget(ctx, target, &p); err != nil {
		p.block(CodeUpstreamUnreadable)
	}
	p.Rollback = s.expectedRollback(ctx, target, p)
	return p, nil
}

// reportAllows reads the preflight for a mode. Restarting for a new dynamic
// address needs exactly its candidate verdict. Switching to a held address also
// works from a static one, so there, and only there, the static assignment itself
// is not an obstacle.
func reportAllows(mode Mode, report cloudsigma.Report) bool {
	if report.ChangeAllowed {
		return true
	}
	return mode == ModeSwitchStatic &&
		report.Mode == cloudsigma.ModeStatic &&
		slices.Equal(report.BlockingReasons, []cloudsigma.ReasonCode{cloudsigma.ReasonStaticAssignment}) &&
		report.IdentityVerified && report.Bound && report.EphemeralDependencyExcluded &&
		report.SubscriptionStatus == "active"
}

func (s *Service) planTarget(ctx context.Context, target *cloudsigma.ChangeTarget, p *Plan) error {
	if p.Mode == ModeRenewDynamic {
		if p.TargetIP != "" {
			p.block(CodeTargetNotApplicable)
		}
		return nil
	}
	if p.TargetIP == "" {
		p.block(CodeTargetMissing)
		return nil
	}
	if p.TargetIP == p.CurrentIP {
		p.block(CodeTargetIsCurrent)
	}
	control, err := target.AddressControl(ctx, p.TargetIP)
	if err != nil {
		return err
	}
	p.Target = &control
	if !control.Owned() {
		p.block(CodeTargetNotOwned)
	}
	if control.Holder != cloudsigma.HolderNone {
		p.block(CodeTargetInUse)
	}
	return nil
}

func (s *Service) expectedRollback(ctx context.Context, target *cloudsigma.ChangeTarget, p Plan) Rollback {
	if p.CurrentIP == "" {
		return Rollback{State: RollbackUnknown, Reason: CodePreviousAddressUnread, CheckedAt: s.now()}
	}
	// The address is attached to this instance now and would be free afterwards.
	return s.rollback(ctx, target, p.Report.Mode, p.CurrentIP, cloudsigma.HolderBound)
}

// rollback says whether an address could be assigned to the instance again. Only
// an address the account holds through an active subscription qualifies: a dynamic
// address returns to CloudSigma's pool as soon as the instance stops. freeHolder
// is the holder that counts as free.
func (s *Service) rollback(ctx context.Context, target *cloudsigma.ChangeTarget, mode cloudsigma.AssignmentMode, ipv4 string, freeHolder cloudsigma.AddressHolder) Rollback {
	out := Rollback{State: RollbackUnavailable, CheckedAt: s.now()}
	if mode != cloudsigma.ModeStatic {
		out.Reason = CodeDynamicAddress
		return out
	}
	control, err := target.AddressControl(ctx, ipv4)
	switch {
	case err != nil:
		out.State, out.Reason = RollbackUnknown, CodePreviousAddressUnread
	case !control.Owned():
		out.Reason = CodePreviousAddressLost
	case control.Holder != cloudsigma.HolderNone && control.Holder != freeHolder:
		out.Reason = CodePreviousAddressInUse
	default:
		out.State, out.Reason = RollbackAvailable, CodePreviousAddressHeld
	}
	return out
}

// NotEligibleError reports why a submission was refused.
type NotEligibleError struct{ Blocks []Code }

func (e *NotEligibleError) Error() string {
	codes := make([]string, len(e.Blocks))
	for i, code := range e.Blocks {
		codes[i] = string(code)
	}
	return "the change cannot run: " + strings.Join(codes, ", ")
}

// SubmitRequest is a person's authorization of one change.
type SubmitRequest struct {
	ServerID          string
	Mode              Mode
	TargetIP          string
	ExpectedCurrentIP string
	IdempotencyKey    string
	Acknowledgements  []Acknowledgement
	Window            time.Duration
	Reason            string
	Actor             string
}

// Submit re-checks everything live and records the change. The background loop
// carries it out. replayed is true when the key had already been used for the
// same request.
func (s *Service) Submit(ctx context.Context, req SubmitRequest) (op Operation, replayed bool, err error) {
	targetIP, err := normalizeTarget(req.Mode, req.TargetIP)
	if err != nil {
		return Operation{}, false, err
	}
	if err := iprotation.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return Operation{}, false, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if req.Actor == "" || req.ExpectedCurrentIP == "" {
		return Operation{}, false, fmt.Errorf("%w: the actor and the expected current address are required", ErrInvalidRequest)
	}
	for _, ack := range RequiredAcknowledgements {
		if !slices.Contains(req.Acknowledgements, ack) {
			return Operation{}, false, fmt.Errorf("%w: acknowledgement %q is missing", ErrInvalidRequest, ack)
		}
	}
	window := req.Window
	if window == 0 {
		window = DefaultWindow
	}
	if window < MinWindow || window > MaxWindow {
		return Operation{}, false, fmt.Errorf("%w: the window must be between %s and %s", ErrInvalidRequest, MinWindow, MaxWindow)
	}
	replay := func() (Operation, bool, error) {
		prior, err := s.store.FindCloudSigmaChangeByKey(ctx, req.ServerID, req.IdempotencyKey)
		if err != nil {
			return Operation{}, false, err
		}
		if prior.Mode != req.Mode || prior.TargetIP != targetIP || prior.PreviousIP != req.ExpectedCurrentIP {
			return Operation{}, false, ErrIdempotencyConflict
		}
		return prior, true, nil
	}
	if prior, found, err := replay(); found || !errors.Is(err, ErrNotFound) {
		return prior, found, err
	}

	target, err := s.targets.ChangeTarget(req.ServerID)
	if err != nil {
		return Operation{}, false, err
	}
	plan, err := s.plan(ctx, target, req.ServerID, req.Mode, targetIP, "")
	if err != nil {
		return Operation{}, false, err
	}
	if plan.CurrentIP != req.ExpectedCurrentIP {
		plan.block(CodePreconditionsChanged)
	}
	if len(plan.Blocks) > 0 {
		return Operation{}, false, &NotEligibleError{Blocks: plan.Blocks}
	}

	now := s.now()
	op = Operation{
		ID:               "cschg_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		ServerID:         req.ServerID,
		Region:           plan.Region,
		InstanceUUID:     plan.InstanceUUID,
		IdempotencyKey:   req.IdempotencyKey,
		Mode:             req.Mode,
		PreviousIP:       plan.CurrentIP,
		PrevMode:         plan.Report.Mode,
		TargetIP:         targetIP,
		Layout:           plan.layout,
		Actor:            req.Actor,
		Reason:           iprotation.SanitizeReason(req.Reason),
		Acknowledgements: RequiredAcknowledgements,
		AuthorizedUntil:  now.Add(window),
		Status:           StatusRunning,
		Phase:            PhaseShutdown,
		Address:          AddressUnknown,
		InstanceStatus:   plan.InstanceStatus,
		ObservedAt:       &now,
		Checks:           newChecks(plan.Settings),
		PhaseDeadline:    now.Add(window),
		NextRunAt:        now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	op.Writes = append(op.Writes, Write{Kind: WriteShutdown, State: WritePending, AuthorizedBy: req.Actor})
	if req.Mode == ModeSwitchStatic {
		op.Writes = append(op.Writes, Write{Kind: WriteAssign, State: WritePending, AuthorizedBy: req.Actor})
	}
	op.Writes = append(op.Writes, Write{Kind: WriteStart, State: WritePending, AuthorizedBy: req.Actor})
	if err := s.store.CreateCloudSigmaChange(ctx, op); err != nil {
		if errors.Is(err, ErrIdempotencyConflict) {
			// The same key was inserted between the lookup and here.
			return replay()
		}
		return Operation{}, false, err
	}
	s.log.Info("cloudsigma change submitted", "operation_id", op.ID, "server_id", op.ServerID, "mode", string(op.Mode))
	return op, false, nil
}

func newChecks(settings cloudsigma.ChangeSettings) []Check {
	state := func(configured string) CheckState {
		if configured == "" {
			return CheckNotConfigured
		}
		return CheckPending
	}
	return []Check{
		{Kind: CheckAddress, State: CheckPending},
		{Kind: CheckDDNS, State: state(settings.DDNSHostname)},
		{Kind: CheckTLS, State: state(settings.TLSEndpoint)},
		{Kind: CheckService, State: state(settings.VerifyHTTPSURL)},
	}
}

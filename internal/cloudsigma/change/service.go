package change

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/orvice/FishOps/internal/cloudsigma"
)

// Store persists changes. Updates are compare-and-set on Operation.Version, which
// is what keeps two replicas from sending the same request.
type Store interface {
	// CreateCloudSigmaChange returns ErrInFlight when the instance already has an
	// in-flight change and ErrIdempotencyConflict when the key exists.
	CreateCloudSigmaChange(ctx context.Context, op Operation) error
	GetCloudSigmaChange(ctx context.Context, serverID, id string) (Operation, error)
	FindCloudSigmaChangeByKey(ctx context.Context, serverID, key string) (Operation, error)
	FindCloudSigmaChangeInFlight(ctx context.Context, region cloudsigma.Region, instanceUUID string) (Operation, error)
	ListCloudSigmaChanges(ctx context.Context, serverID string, limit int64, pageToken string) ([]Operation, string, error)
	// ListDueCloudSigmaChanges returns in-flight changes whose NextRunAt has come.
	ListDueCloudSigmaChanges(ctx context.Context, now time.Time, limit int64) ([]Operation, error)
	// UpdateCloudSigmaChange replaces the stored change if it still has op.Version,
	// storing it with the next version, and returns ErrStale otherwise.
	UpdateCloudSigmaChange(ctx context.Context, op Operation) error
}

// Targets resolves a server to its change-capable instance.
// *cloudsigma.Registry satisfies it.
type Targets interface {
	ChangeTarget(serverID string) (*cloudsigma.ChangeTarget, error)
}

// Observer looks at the instance from outside CloudSigma.
type Observer interface {
	ResolveIPv4(ctx context.Context, hostname string) ([]netip.Addr, error)
	// CheckTLS connects to address and verifies the certificate for serverName.
	CheckTLS(ctx context.Context, address netip.AddrPort, serverName string) error
	CheckHTTPS(ctx context.Context, url string) error
}

// Config holds the timings. Zero values take the defaults.
type Config struct {
	PollInterval    time.Duration
	ObserveInterval time.Duration
	// AttentionInterval is how often a change that needs a person is observed.
	AttentionInterval time.Duration
	// ShutdownTimeout is well past CloudSigma's one minute of ACPI signalling,
	// because a guest that is slow to stop powers off after the signalling ends.
	ShutdownTimeout time.Duration
	AssignTimeout   time.Duration
	// StartTimeout is how long a start may stay undelivered before a person is
	// told. Attempts continue after it.
	StartTimeout   time.Duration
	BootTimeout    time.Duration
	VerifyTimeout  time.Duration
	VerifyInterval time.Duration
	Clock          func() time.Time
}

const (
	// writeTimeout bounds one write request, and dispatchLease how long a stored
	// dispatching mark is trusted. The lease must outlast the request plus storing
	// its result: once it ends, the request is taken as possibly delivered.
	writeTimeout  = 45 * time.Second
	markTimeout   = 15 * time.Second
	settleTimeout = 30 * time.Second
	dispatchLease = 2 * time.Minute
	stepTimeout   = 5 * time.Minute
	batchSize     = 20
)

// Service plans, records and carries out changes.
type Service struct {
	store    Store
	targets  Targets
	observer Observer
	conflict func(ctx context.Context, serverID string) (bool, error)
	log      *slog.Logger
	cfg      Config
}

// New builds a Service. conflict reports whether another address-change path is
// configured or in progress for a server.
func New(store Store, targets Targets, observer Observer, conflict func(ctx context.Context, serverID string) (bool, error), log *slog.Logger, cfg Config) *Service {
	for _, d := range []struct {
		value    *time.Duration
		fallback time.Duration
	}{
		{&cfg.PollInterval, 5 * time.Second},
		{&cfg.ObserveInterval, 5 * time.Second},
		{&cfg.AttentionInterval, 30 * time.Second},
		{&cfg.ShutdownTimeout, 5 * time.Minute},
		{&cfg.AssignTimeout, time.Minute},
		{&cfg.StartTimeout, 5 * time.Minute},
		{&cfg.BootTimeout, 5 * time.Minute},
		{&cfg.VerifyTimeout, 10 * time.Minute},
		{&cfg.VerifyInterval, 10 * time.Second},
	} {
		if *d.value <= 0 {
			*d.value = d.fallback
		}
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Service{store: store, targets: targets, observer: observer, conflict: conflict, log: log, cfg: cfg}
}

func (s *Service) now() time.Time { return s.cfg.Clock().UTC().Truncate(time.Millisecond) }

// Get returns one change.
func (s *Service) Get(ctx context.Context, serverID, id string) (Operation, error) {
	return s.store.GetCloudSigmaChange(ctx, serverID, id)
}

// List returns a server's changes, newest first.
func (s *Service) List(ctx context.Context, serverID string, limit int64, pageToken string) ([]Operation, string, error) {
	return s.store.ListCloudSigmaChanges(ctx, serverID, limit, pageToken)
}

// Run carries out due changes until ctx ends. A request already being sent is
// finished and recorded before Run returns.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RunOnce(ctx)
		}
	}
}

// RunOnce advances every due change by one step.
func (s *Service) RunOnce(ctx context.Context) {
	due, err := s.store.ListDueCloudSigmaChanges(ctx, s.now(), batchSize)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("list due cloudsigma changes", "error", err.Error())
		}
		return
	}
	var wg sync.WaitGroup
	for _, op := range due {
		wg.Go(func() {
			stepCtx, cancel := context.WithTimeout(ctx, stepTimeout)
			defer cancel()
			if err := s.advance(stepCtx, &op); err != nil && !errors.Is(err, ErrStale) && ctx.Err() == nil {
				s.log.Error("advance cloudsigma change", "operation_id", op.ID, "phase", string(op.Phase), "error", err.Error())
			}
		})
	}
	wg.Wait()
}

func (s *Service) save(ctx context.Context, op *Operation) error {
	op.UpdatedAt = s.now()
	if err := s.store.UpdateCloudSigmaChange(ctx, *op); err != nil {
		return err
	}
	op.Version++
	return nil
}

// advance runs one step and logs what it settled. Only the process whose update
// was stored gets to log it.
func (s *Service) advance(ctx context.Context, op *Operation) error {
	status, code := op.Status, op.Code
	if err := s.step(ctx, op); err != nil {
		return err
	}
	if op.Status != status || op.Code != code {
		level := slog.LevelInfo
		if op.Status == StatusNeedsAttention {
			level = slog.LevelWarn
		}
		s.log.Log(ctx, level, "cloudsigma change status", "operation_id", op.ID, "server_id", op.ServerID,
			"phase", string(op.Phase), "status", string(op.Status), "code", string(op.Code))
	}
	return nil
}

func (s *Service) step(ctx context.Context, op *Operation) error {
	if write := op.dispatching(); write != nil {
		// The process that sent this stopped before recording the answer. The
		// request may have been delivered, so it is not sent again.
		now := s.now()
		write.State, write.SettledAt = WriteUnknown, &now
		s.log.Warn("cloudsigma write has no recorded answer", "operation_id", op.ID, "write", string(write.Kind))
		s.afterWrite(op, write)
		return s.save(ctx, op)
	}
	target, err := s.targets.ChangeTarget(op.ServerID)
	if err != nil || target.InstanceUUID() != op.InstanceUUID || target.Region() != op.Region {
		if op.Phase == PhaseShutdown {
			s.finish(op, StatusAborted, CodeBindingChanged)
		} else {
			s.needAttention(op, CodeBindingChanged)
		}
		return s.save(ctx, op)
	}
	switch op.Phase {
	case PhaseShutdown:
		return s.shutdown(ctx, op, target)
	case PhaseAwaitStopped:
		return s.awaitStopped(ctx, op, target)
	case PhaseAssign:
		return s.assign(ctx, op, target)
	case PhaseAwaitAssigned:
		return s.awaitAssigned(ctx, op, target)
	case PhaseStart:
		return s.start(ctx, op, target)
	case PhaseAwaitRunning:
		return s.awaitRunning(ctx, op, target)
	default:
		return s.verify(ctx, op, target)
	}
}

// dispatch is the only place a write is sent. The dispatching mark is stored with
// a compare-and-set first, so at most one process gets to send it, and a write
// that may have been delivered is refused.
func (s *Service) dispatch(ctx context.Context, op *Operation, kind WriteKind, send func(context.Context) cloudsigma.WriteResult) error {
	write := op.write(kind)
	if write == nil || !write.sendable() {
		return errors.New("refusing to repeat a write")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// From here on the process finishes what it started, even while stopping.
	ctx = context.WithoutCancel(ctx)
	now := s.now()
	write.State, write.Reason, write.HTTPStatus = WriteDispatching, "", 0
	write.DispatchedAt, write.SettledAt = &now, nil
	write.Attempt = uuid.NewString()
	write.Attempts++
	op.NextRunAt = now.Add(dispatchLease)
	// Counted from before the mark is stored, so a stall in between cannot push the
	// request past the lease.
	deadline := time.Now().Add(writeTimeout)
	markCtx, cancel := context.WithTimeout(ctx, markTimeout)
	err := s.save(markCtx, op)
	cancel()
	if err != nil {
		if !errors.Is(err, ErrStale) {
			s.unmark(ctx, op.ServerID, op.ID, kind, write.Attempt)
		}
		return err
	}

	if kind != WriteStart && !s.now().Before(op.AuthorizedUntil) {
		// Preparing took the rest of the window.
		write.State, write.Reason = WriteSkipped, CodeWindowExpired
	} else {
		sendCtx, cancel := context.WithDeadline(ctx, deadline)
		result := send(sendCtx)
		cancel()
		write.State, write.HTTPStatus = WriteState(result.Outcome), result.StatusCode
	}
	settled := s.now()
	write.SettledAt = &settled
	s.log.Info("cloudsigma write settled", "operation_id", op.ID, "server_id", op.ServerID, "write", string(kind),
		"outcome", string(write.State), "http_status", write.HTTPStatus, "attempt", write.Attempts)
	s.afterWrite(op, write)
	return persist(ctx, func(ctx context.Context) error { return s.save(ctx, op) })
}

// unmark takes back a mark whose update reported an error but may have been
// applied. Nothing was sent under it, and left alone it would later be read as a
// request that may have been delivered.
func (s *Service) unmark(ctx context.Context, serverID, id string, kind WriteKind, attempt string) {
	err := persist(ctx, func(ctx context.Context) error {
		op, err := s.store.GetCloudSigmaChange(ctx, serverID, id)
		if err != nil {
			return err
		}
		write := op.write(kind)
		if write == nil || write.State != WriteDispatching || write.Attempt != attempt {
			return nil
		}
		write.State, op.NextRunAt = WriteNotSent, s.now()
		return s.save(ctx, &op)
	})
	if err != nil {
		s.log.Error("take back an unsent cloudsigma write", "operation_id", id, "write", string(kind), "error", err.Error())
	}
}

// persist retries a store update through a short outage. It gives up well inside
// the lease.
func persist(ctx context.Context, update func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	for {
		err := update(ctx)
		if err == nil || errors.Is(err, ErrStale) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
		}
	}
}

// afterWrite moves on from a settled write.
func (s *Service) afterWrite(op *Operation, write *Write) {
	delivered := write.State == WriteAccepted || write.State == WriteUnknown
	switch write.Kind {
	case WriteShutdown:
		switch {
		case delivered:
			s.enter(op, PhaseAwaitStopped, s.cfg.ShutdownTimeout)
		case write.State == WriteRejected:
			s.finish(op, StatusAborted, CodeShutdownRejected)
		case write.State == WriteSkipped:
			s.finish(op, StatusAborted, write.Reason)
		default:
			s.finish(op, StatusAborted, CodeShutdownNotSent)
		}
	case WriteAssign:
		switch {
		case delivered:
			s.enter(op, PhaseAwaitAssigned, s.cfg.AssignTimeout)
			return
		case write.State == WriteRejected:
			write.Reason = CodeAssignRejected
		case write.State == WriteNotSent && s.now().Before(op.PhaseDeadline):
			op.NextRunAt = s.now().Add(s.cfg.ObserveInterval)
			return
		case write.State == WriteNotSent:
			write.Reason = CodeAssignNotSent
		}
		s.enter(op, PhaseStart, s.cfg.StartTimeout)
	case WriteStart:
		switch {
		case delivered:
			s.enter(op, PhaseAwaitRunning, s.cfg.BootTimeout)
		// Neither of these had any effect, so trying again repeats nothing.
		case write.State == WriteRejected:
			s.wait(op, CodeStartRejected, s.cfg.AttentionInterval)
		default:
			s.wait(op, CodeStartNotSent, s.cfg.VerifyInterval)
		}
	}
}

func (s *Service) enter(op *Operation, phase Phase, timeout time.Duration) {
	now := s.now()
	op.Phase, op.Status, op.Code = phase, StatusRunning, ""
	op.PhaseDeadline, op.NextRunAt = now.Add(timeout), now
}

// wait schedules another look, and asks for a person once the phase has taken too
// long.
func (s *Service) wait(op *Operation, late Code, interval time.Duration) {
	if now := s.now(); now.Before(op.PhaseDeadline) && op.Status != StatusNeedsAttention {
		op.NextRunAt = now.Add(interval)
		return
	}
	s.needAttention(op, late)
}

func (s *Service) needAttention(op *Operation, code Code) {
	op.Status, op.Code = StatusNeedsAttention, code
	op.NextRunAt = s.now().Add(s.cfg.AttentionInterval)
}

func (s *Service) finish(op *Operation, status Status, code Code) {
	now := s.now()
	op.Phase, op.Status, op.Code, op.FinishedAt = PhaseDone, status, code, &now
}

func (s *Service) observe(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) (cloudsigma.InstanceState, error) {
	state, err := target.Instance(ctx)
	if err != nil {
		return state, err
	}
	now := s.now()
	op.InstanceStatus, op.ObservedAt, op.ObservedLayout = state.Status, &now, state.Layout
	return state, nil
}

// shutdown re-checks the whole plan and asks the guest to power off. Until the
// request is sent, any doubt ends the change with the instance untouched.
func (s *Service) shutdown(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	if !s.now().Before(op.AuthorizedUntil) {
		s.finish(op, StatusAborted, CodeWindowExpired)
		return s.save(ctx, op)
	}
	plan, err := s.plan(ctx, target, op.ServerID, op.Mode, op.TargetIP, op.ID)
	if err != nil {
		return err
	}
	if len(plan.Blocks) > 0 || plan.CurrentIP != op.PreviousIP || plan.layout != op.Layout {
		code := CodePreconditionsChanged
		if slices.Contains(plan.Blocks, CodeUpstreamUnreadable) {
			code = CodeUpstreamUnreadable
		}
		s.finish(op, StatusAborted, code)
		return s.save(ctx, op)
	}
	return s.dispatch(ctx, op, WriteShutdown, target.Shutdown)
}

// awaitStopped waits for the guest. It keeps watching after asking for a person,
// because a slow guest may still power off, and must then be started again.
func (s *Service) awaitStopped(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	state, err := s.observe(ctx, op, target)
	switch {
	case err != nil:
		s.wait(op, CodeUpstreamUnreadable, s.cfg.ObserveInterval)
	case state.Status == cloudsigma.InstanceStopped && op.Mode == ModeSwitchStatic:
		s.enter(op, PhaseAssign, s.cfg.AssignTimeout)
	case state.Status == cloudsigma.InstanceStopped:
		s.enter(op, PhaseStart, s.cfg.StartTimeout)
	default:
		s.wait(op, CodeShutdownTimeout, s.cfg.ObserveInterval)
	}
	return s.save(ctx, op)
}

// assign points the stopped instance at the target address. Whenever that is no
// longer justified the instance is started on its previous setting instead.
func (s *Service) assign(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	skip := func(code Code) error {
		write := op.write(WriteAssign)
		write.State, write.Reason = WriteSkipped, code
		s.enter(op, PhaseStart, s.cfg.StartTimeout)
		return s.save(ctx, op)
	}
	retry := func() error {
		if !s.now().Before(op.PhaseDeadline) {
			return skip(CodeUpstreamUnreadable)
		}
		op.NextRunAt = s.now().Add(s.cfg.ObserveInterval)
		return s.save(ctx, op)
	}
	if !s.now().Before(op.AuthorizedUntil) {
		return skip(CodeWindowExpired)
	}
	if !target.Settings().Enabled {
		return skip(CodeChangeDisabled)
	}
	state, err := s.observe(ctx, op, target)
	if err != nil {
		return retry()
	}
	if state.Status != cloudsigma.InstanceStopped {
		return skip(CodeAlreadyRunning)
	}
	if state.Layout != op.Layout {
		return skip(CodeDefinitionChanged)
	}
	control, err := target.AddressControl(ctx, op.TargetIP)
	if err != nil {
		return retry()
	}
	if !control.Owned() || control.Holder != cloudsigma.HolderNone {
		return skip(CodeTargetLost)
	}
	return s.dispatch(ctx, op, WriteAssign, func(ctx context.Context) cloudsigma.WriteResult {
		// The edit replaces the definition, so it is built from one read just now:
		// anything changed in between would be undone.
		assignment, err := target.PrepareStaticIPv4(ctx, op.TargetIP, op.Layout)
		if err != nil {
			return cloudsigma.WriteResult{Outcome: cloudsigma.WriteNotSent}
		}
		return target.AssignStaticIPv4(ctx, assignment)
	})
}

// awaitAssigned reads the setting back: CloudSigma also acknowledges edits it
// ignores.
func (s *Service) awaitAssigned(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	state, err := s.observe(ctx, op, target)
	switch {
	case err == nil && state.Mode == cloudsigma.ModeStatic && state.ConfiguredIPv4 == op.TargetIP:
		s.enter(op, PhaseStart, s.cfg.StartTimeout)
	case !s.now().Before(op.PhaseDeadline):
		op.write(WriteAssign).Reason = CodeAssignUnconfirmed
		s.enter(op, PhaseStart, s.cfg.StartTimeout)
	default:
		op.NextRunAt = s.now().Add(s.cfg.ObserveInterval)
	}
	return s.save(ctx, op)
}

// start brings the instance back. It ignores the authorization window, and keeps
// trying until a request may have been delivered.
func (s *Service) start(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	state, err := s.observe(ctx, op, target)
	switch {
	case err != nil:
		s.wait(op, CodeUpstreamUnreadable, s.cfg.ObserveInterval)
	case state.Status == cloudsigma.InstanceRunning:
		write := op.write(WriteStart)
		write.State, write.Reason = WriteSkipped, CodeAlreadyRunning
		s.enter(op, PhaseAwaitRunning, s.cfg.BootTimeout)
	case state.Status != cloudsigma.InstanceStopped:
		s.wait(op, CodeStartUnconfirmed, s.cfg.ObserveInterval)
	case state.Layout != op.Layout:
		// Booting a definition nobody here has seen could damage data.
		s.needAttention(op, CodeDefinitionChanged)
	default:
		return s.dispatch(ctx, op, WriteStart, target.Start)
	}
	return s.save(ctx, op)
}

// awaitRunning waits for the instance to run with an address. It keeps watching
// after asking for a person, so a start from the CloudSigma console is picked up.
func (s *Service) awaitRunning(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	state, err := s.observe(ctx, op, target)
	stopped := err == nil && state.Status == cloudsigma.InstanceStopped
	switch start := op.write(WriteStart); {
	case err != nil:
		s.wait(op, CodeUpstreamUnreadable, s.cfg.ObserveInterval)
	case state.Status == cloudsigma.InstanceRunning && state.PublicIPv4 != "":
		op.ResultIP = state.PublicIPv4
		s.enter(op, PhaseVerify, s.cfg.VerifyTimeout)
	case state.Status == cloudsigma.InstanceRunning:
		s.wait(op, CodeAddressUnreadable, s.cfg.ObserveInterval)
	case stopped && start.State == WriteSkipped:
		// It had been found running, so no start was ever sent.
		start.State, start.Reason, op.ResultIP = WritePending, "", ""
		s.enter(op, PhaseStart, s.cfg.StartTimeout)
	case stopped && state.Layout != op.Layout:
		s.needAttention(op, CodeDefinitionChanged)
	case stopped && op.ResultIP != "":
		// It did start and then went down. Someone may have wanted that.
		s.needAttention(op, CodeStoppedAgain)
	default:
		s.wait(op, CodeStartUnconfirmed, s.cfg.ObserveInterval)
	}
	return s.save(ctx, op)
}

// verify records what came back, each question on its own: which address the
// instance runs, whether DDNS follows it, whether the instance presents its
// certificate, and whether the business answers.
func (s *Service) verify(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) error {
	state, err := s.observe(ctx, op, target)
	switch {
	case err != nil:
		s.wait(op, CodeUpstreamUnreadable, s.cfg.VerifyInterval)
		return s.save(ctx, op)
	case state.Status != cloudsigma.InstanceRunning:
		// Down again, so there is nothing to verify and it may need starting.
		s.enter(op, PhaseAwaitRunning, s.cfg.BootTimeout)
		return s.save(ctx, op)
	case state.PublicIPv4 == "":
		s.wait(op, CodeAddressUnreadable, s.cfg.VerifyInterval)
		return s.save(ctx, op)
	case op.Status == StatusNeedsAttention:
		// Readable again: the checks get a full window.
		s.enter(op, PhaseVerify, s.cfg.VerifyTimeout)
	}
	op.ResultIP = state.PublicIPv4
	op.Address = compareAddress(op)
	s.record(op, CheckAddress, op.Address == AddressChanged)

	settings := target.Settings()
	address, _ := netip.ParseAddr(op.ResultIP)
	if op.check(CheckDDNS).State != CheckNotConfigured {
		answers, err := s.observer.ResolveIPv4(ctx, settings.DDNSHostname)
		previous, _ := netip.ParseAddr(op.PreviousIP)
		s.record(op, CheckDDNS, err == nil && slices.Contains(answers, address) &&
			(address == previous || !slices.Contains(answers, previous)))
	}
	if op.check(CheckTLS).State != CheckNotConfigured {
		host, port := settings.TLSTarget()
		s.record(op, CheckTLS, s.observer.CheckTLS(ctx, netip.AddrPortFrom(address, port), host) == nil)
	}
	if op.check(CheckService).State != CheckNotConfigured {
		// Until DDNS follows, the name may still lead to whoever holds the old address.
		reachable := op.check(CheckDDNS).State != CheckFailed
		s.record(op, CheckService, reachable && s.observer.CheckHTTPS(ctx, settings.VerifyHTTPSURL) == nil)
	}

	healthy := true
	for _, check := range op.Checks {
		if check.Kind != CheckAddress && check.State != CheckPassed && check.State != CheckNotConfigured {
			healthy = false
		}
	}
	if !healthy && s.now().Before(op.PhaseDeadline) {
		op.NextRunAt = s.now().Add(s.cfg.VerifyInterval)
		return s.save(ctx, op)
	}
	op.Rollback = s.settledRollback(ctx, op, target)
	switch {
	case op.Address == AddressUnexpected:
		s.finish(op, StatusServiceUnrecovered, CodeAddressUnexpected)
	case !healthy:
		s.finish(op, StatusServiceUnrecovered, CodeChecksFailed)
	case op.Address == AddressChanged:
		s.finish(op, StatusSucceeded, "")
	default:
		var code Code
		if assign := op.write(WriteAssign); assign != nil {
			code = assign.Reason
		}
		s.finish(op, StatusUnchanged, code)
	}
	return s.save(ctx, op)
}

func compareAddress(op *Operation) AddressOutcome {
	switch {
	case op.ResultIP == op.PreviousIP:
		return AddressUnchanged
	case op.Mode == ModeSwitchStatic && op.ResultIP != op.TargetIP:
		return AddressUnexpected
	default:
		return AddressChanged
	}
}

func (s *Service) record(op *Operation, kind CheckKind, passed bool) {
	check, now := op.check(kind), s.now()
	check.Attempts++
	check.CheckedAt = &now
	check.State = CheckFailed
	if passed {
		check.State = CheckPassed
	}
}

func (s *Service) settledRollback(ctx context.Context, op *Operation, target *cloudsigma.ChangeTarget) *Rollback {
	if op.Address == AddressUnchanged {
		return &Rollback{State: RollbackNotNeeded, CheckedAt: s.now()}
	}
	out := s.rollback(ctx, target, op.PrevMode, op.PreviousIP, cloudsigma.HolderNone)
	return &out
}

// RecoverStart authorizes one more start of an instance that is down although a
// start may have been delivered. It accepts an altered definition only if that is
// what the person was shown.
func (s *Service) RecoverStart(ctx context.Context, serverID, id, actor string) (Operation, error) {
	op, err := s.attended(ctx, serverID, id)
	if err != nil {
		return Operation{}, err
	}
	target, err := s.targets.ChangeTarget(serverID)
	if err != nil {
		return Operation{}, err
	}
	shown := op.Layout
	if op.Code == CodeDefinitionChanged {
		shown = op.ObservedLayout
	}
	state, err := s.observe(ctx, &op, target)
	if err != nil {
		return Operation{}, err
	}
	if !op.CanStart() || target.InstanceUUID() != op.InstanceUUID {
		return Operation{}, ErrNotRecoverable
	}
	if state.Layout != shown {
		s.needAttention(&op, CodeDefinitionChanged)
		if err := s.save(ctx, &op); err != nil {
			return Operation{}, err
		}
		return Operation{}, ErrDefinitionChanged
	}
	if op.Phase == PhaseAwaitRunning {
		op.Writes = append(op.Writes, Write{Kind: WriteStart, State: WritePending, AuthorizedBy: actor})
	}
	op.Layout, op.ResultIP = state.Layout, ""
	s.enter(&op, PhaseStart, s.cfg.StartTimeout)
	if err := s.save(ctx, &op); err != nil {
		return Operation{}, err
	}
	s.log.Info("cloudsigma change start authorized", "operation_id", op.ID, "server_id", op.ServerID)
	return op, nil
}

// Close ends a change that needs attention without touching the instance, and
// releases it for another change.
func (s *Service) Close(ctx context.Context, serverID, id, actor string) (Operation, error) {
	op, err := s.attended(ctx, serverID, id)
	if err != nil {
		return Operation{}, err
	}
	op.ClosedBy = actor
	s.finish(&op, StatusClosed, op.Code)
	if err := s.save(ctx, &op); err != nil {
		return Operation{}, err
	}
	s.log.Info("cloudsigma change closed", "operation_id", op.ID, "server_id", op.ServerID, "code", string(op.Code))
	return op, nil
}

func (s *Service) attended(ctx context.Context, serverID, id string) (Operation, error) {
	op, err := s.store.GetCloudSigmaChange(ctx, serverID, id)
	if err != nil {
		return Operation{}, err
	}
	if op.Status != StatusNeedsAttention || op.dispatching() != nil {
		return Operation{}, ErrNotRecoverable
	}
	return op, nil
}

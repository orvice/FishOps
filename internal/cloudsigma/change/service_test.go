package change

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/cloudsigmatest"
)

const (
	serverID  = "srv-1"
	freshIP   = "198.51.100.77"
	heldIP    = "192.0.2.44"
	currentIP = "198.51.100.24"
	bindings  = `bindings:
  - server_id: srv-1
    region: crk
    instance_uuid: 4e31777b-92b5-4633-9f31-c28443a63cfd
    credential_ref: clark-test
    enabled: true
    change:
      enabled: %t
      ddns_hostname: tw1.example.com
      tls_endpoint: tw1.example.com:8443
      verify_https_url: https://tw1.example.com/healthz
`
)

// memoryStore implements Store with the same compare-and-set and uniqueness rules
// as MongoDB.
type memoryStore struct {
	mu  sync.Mutex
	ops map[string]Operation
	// failUpdates makes the next updates fail, as an unreachable database would.
	failUpdates int
	// afterUpdate runs once an update is applied. Its error is what the caller
	// sees, as when a connection drops before the answer arrives.
	afterUpdate func(Operation) error
}

func clone(op Operation) Operation {
	op.Writes = slices.Clone(op.Writes)
	op.Checks = slices.Clone(op.Checks)
	return op
}

func (m *memoryStore) CreateCloudSigmaChange(_ context.Context, op Operation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, other := range m.ops {
		if other.ServerID == op.ServerID && other.IdempotencyKey == op.IdempotencyKey {
			return ErrIdempotencyConflict
		}
		if other.InstanceUUID == op.InstanceUUID && other.Status.InFlight() {
			return ErrInFlight
		}
	}
	m.ops[op.ID] = clone(op)
	return nil
}

func (m *memoryStore) find(match func(Operation) bool) (Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, op := range m.ops {
		if match(op) {
			return clone(op), nil
		}
	}
	return Operation{}, ErrNotFound
}

func (m *memoryStore) GetCloudSigmaChange(_ context.Context, serverID, id string) (Operation, error) {
	return m.find(func(op Operation) bool { return op.ServerID == serverID && op.ID == id })
}

func (m *memoryStore) FindCloudSigmaChangeByKey(_ context.Context, serverID, key string) (Operation, error) {
	return m.find(func(op Operation) bool { return op.ServerID == serverID && op.IdempotencyKey == key })
}

func (m *memoryStore) FindCloudSigmaChangeInFlight(_ context.Context, _ cloudsigma.Region, instance string) (Operation, error) {
	return m.find(func(op Operation) bool { return op.InstanceUUID == instance && op.Status.InFlight() })
}

func (m *memoryStore) ListCloudSigmaChanges(context.Context, string, int64, string) ([]Operation, string, error) {
	return nil, "", nil
}

func (m *memoryStore) ListDueCloudSigmaChanges(_ context.Context, now time.Time, _ int64) ([]Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var due []Operation
	for _, op := range m.ops {
		if op.Status.InFlight() && !op.NextRunAt.After(now) {
			due = append(due, clone(op))
		}
	}
	return due, nil
}

func (m *memoryStore) UpdateCloudSigmaChange(_ context.Context, op Operation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUpdates > 0 {
		m.failUpdates--
		return errors.New("database unavailable")
	}
	if m.ops[op.ID].Version != op.Version {
		return ErrStale
	}
	op.Version++
	m.ops[op.ID] = clone(op)
	if m.afterUpdate != nil {
		return m.afterUpdate(clone(op))
	}
	return nil
}

// world is the outside view: DNS, the certificate and the business endpoint.
type world struct {
	mu      sync.Mutex
	dns     []netip.Addr
	tls     bool
	https   bool
	tlsSeen []netip.AddrPort
}

func (w *world) ResolveIPv4(context.Context, string) ([]netip.Addr, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dns, nil
}

func (w *world) CheckTLS(_ context.Context, address netip.AddrPort, name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tlsSeen = append(w.tlsSeen, address)
	if !w.tls || name != "tw1.example.com" {
		return errors.New("tls")
	}
	return nil
}

func (w *world) CheckHTTPS(context.Context, string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.https {
		return errors.New("https")
	}
	return nil
}

func (w *world) set(dns string, tls, https bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dns, w.tls, w.https = []netip.Addr{netip.MustParseAddr(dns)}, tls, https
}

type env struct {
	t        *testing.T
	sim      *cloudsigmatest.Simulator
	store    *memoryStore
	world    *world
	svc      *Service
	now      time.Time
	conflict bool
	logs     *strings.Builder
	log      *slog.Logger
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{
		t: t, sim: cloudsigmatest.NewSimulator(), store: &memoryStore{ops: map[string]Operation{}},
		world: &world{}, now: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC), logs: &strings.Builder{},
	}
	e.log = slog.New(slog.NewTextHandler(e.logs, nil))
	t.Cleanup(e.sim.Close)
	e.world.set(freshIP, true, true)
	e.svc = e.service(true)
	return e
}

// service builds a fresh process over the same store and instance.
func (e *env) service(enabled bool) *Service {
	e.t.Helper()
	resolver, err := cloudsigma.NewEnvCredentialResolver("clark-test")
	if err != nil {
		e.t.Fatal(err)
	}
	fixture := e.sim.Fixture()
	resolver.LookupEnv = func(name string) (string, bool) {
		if strings.HasSuffix(name, "_EMAIL") {
			return fixture.CredentialEmail, true
		}
		return fixture.CredentialPassword, true
	}
	registry, err := cloudsigma.ParseRegistry(fmt.Appendf(nil, bindings, enabled), cloudsigma.RegistryOptions{
		Resolver: resolver, BaseURL: e.sim.APIBase, AllowLoopbackHTTP: true, Timeout: 2 * time.Second,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return New(e.store, registry, e.world, func(context.Context, string) (bool, error) { return e.conflict, nil },
		e.log, Config{Clock: func() time.Time { return e.now }})
}

func request(mode Mode, target, current string) SubmitRequest {
	return SubmitRequest{
		ServerID: serverID, Mode: mode, TargetIP: target, ExpectedCurrentIP: current,
		IdempotencyKey: "key-00000001", Acknowledgements: RequiredAcknowledgements, Actor: "admin@example.com",
	}
}

func (e *env) submit(req SubmitRequest) Operation {
	e.t.Helper()
	op, replayed, err := e.svc.Submit(context.Background(), req)
	if err != nil || replayed {
		e.t.Fatalf("submit: %v (replayed %v)", err, replayed)
	}
	return op
}

func (e *env) get(id string) Operation {
	e.t.Helper()
	op, err := e.store.GetCloudSigmaChange(context.Background(), serverID, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return op
}

// tick runs one pass and moves the clock to the next one.
func (e *env) tick() {
	e.svc.RunOnce(context.Background())
	e.now = e.now.Add(5 * time.Second)
}

// until runs passes until done holds, for at most an hour of simulated time.
func (e *env) until(id string, done func(Operation) bool) Operation {
	e.t.Helper()
	for range 720 {
		if op := e.get(id); done(op) {
			return op
		}
		e.tick()
	}
	op := e.get(id)
	e.t.Fatalf("not reached; operation is %s/%s code=%s instance=%s writes=%+v", op.Status, op.Phase, op.Code, op.InstanceStatus, op.Writes)
	return op
}

func finished(op Operation) bool  { return !op.Status.InFlight() }
func attention(op Operation) bool { return op.Status == StatusNeedsAttention }

func (e *env) wantWrites(want ...cloudsigmatest.WriteKind) {
	e.t.Helper()
	if got := e.sim.Writes(); !slices.Equal(got, want) {
		e.t.Errorf("requests sent = %v, want %v", got, want)
	}
}

func checkStates(op Operation) string {
	parts := make([]string, len(op.Checks))
	for i, check := range op.Checks {
		parts[i] = fmt.Sprintf("%s=%s", check.Kind, check.State)
	}
	return strings.Join(parts, " ")
}

const (
	shutdown = cloudsigmatest.WriteShutdown
	start    = cloudsigmatest.WriteStart
	edit     = cloudsigmatest.WriteEdit
)

func TestRenewDynamicSucceeds(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, finished)
	if op.Status != StatusSucceeded || op.ResultIP != freshIP || op.Address != AddressChanged {
		t.Fatalf("op = %s result=%s address=%s code=%s", op.Status, op.ResultIP, op.Address, op.Code)
	}
	if got := checkStates(op); got != "address=passed ddns=passed tls=passed service=passed" {
		t.Errorf("checks: %s", got)
	}
	// CloudSigma took the dynamic address back when the instance stopped.
	if op.Rollback == nil || op.Rollback.State != RollbackUnavailable || op.Rollback.Reason != CodeDynamicAddress {
		t.Errorf("rollback = %+v", op.Rollback)
	}
	if want := netip.MustParseAddrPort(freshIP + ":8443"); !slices.Contains(e.world.tlsSeen, want) {
		t.Errorf("the certificate was checked at %v, want the instance itself at %v", e.world.tlsSeen, want)
	}
	e.wantWrites(shutdown, start)
}

func TestRenewDynamicMayReturnTheSameAddress(t *testing.T) {
	e := newEnv(t)
	e.world.set(currentIP, true, true)
	op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, finished)
	if op.Status != StatusUnchanged || op.Address != AddressUnchanged || op.Rollback.State != RollbackNotNeeded {
		t.Fatalf("op = %s address=%s rollback=%+v", op.Status, op.Address, op.Rollback)
	}
	// Not getting a new address must not lead to another attempt.
	for range 50 {
		e.tick()
	}
	e.wantWrites(shutdown, start)
}

// An unchanged address does not mean the business came back from the restart.
func TestUnchangedAddressStillRequiresTheServiceToRecover(t *testing.T) {
	e := newEnv(t)
	e.world.set(currentIP, true, false)
	op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, finished)
	if op.Status != StatusServiceUnrecovered || op.Address != AddressUnchanged || op.Code != CodeChecksFailed {
		t.Fatalf("op = %s address=%s code=%s", op.Status, op.Address, op.Code)
	}
}

func TestChecksAreJudgedSeparately(t *testing.T) {
	cases := []struct {
		name       string
		dns        string
		tls, https bool
		want       string
	}{
		{"ddns lags", currentIP, true, true, "address=passed ddns=failed tls=passed service=failed"},
		{"certificate not served", freshIP, false, true, "address=passed ddns=passed tls=failed service=passed"},
		{"business down", freshIP, true, false, "address=passed ddns=passed tls=passed service=failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.sim.NextDynamic(freshIP)
			e.world.set(tc.dns, tc.tls, tc.https)
			op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, finished)
			if op.Status != StatusServiceUnrecovered || op.Address != AddressChanged || checkStates(op) != tc.want {
				t.Fatalf("op = %s address=%s checks: %s", op.Status, op.Address, checkStates(op))
			}
			e.wantWrites(shutdown, start)
		})
	}
	t.Run("recovers late", func(t *testing.T) {
		e := newEnv(t)
		e.sim.NextDynamic(freshIP)
		e.world.set(currentIP, false, false)
		id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
		e.until(id, func(op Operation) bool { return op.Phase == PhaseVerify && op.check(CheckDDNS).Attempts > 3 })
		e.world.set(freshIP, true, true)
		if op := e.until(id, finished); op.Status != StatusSucceeded {
			t.Fatalf("op = %s, checks: %s", op.Status, checkStates(op))
		}
	})
}

func TestSwitchStatic(t *testing.T) {
	t.Run("from a held static address", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(currentIP, "8110", "active", "")
		e.sim.UseStatic(currentIP)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(heldIP, true, true)
		plan, err := e.svc.Preflight(context.Background(), serverID, ModeSwitchStatic, heldIP)
		if err != nil || len(plan.Blocks) != 0 || plan.Rollback.State != RollbackAvailable {
			t.Fatalf("plan: blocks=%v rollback=%+v err=%v", plan.Blocks, plan.Rollback, err)
		}
		op := e.until(e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID, finished)
		if op.Status != StatusSucceeded || op.ResultIP != heldIP {
			t.Fatalf("op = %s result=%s code=%s", op.Status, op.ResultIP, op.Code)
		}
		if op.Rollback.State != RollbackAvailable || op.Rollback.Reason != CodePreviousAddressHeld {
			t.Errorf("rollback = %+v, the previous address is still subscribed and free", op.Rollback)
		}
		e.wantWrites(shutdown, edit, start)
	})
	t.Run("rollback is not claimed once control is lost", func(t *testing.T) {
		for name, lose := range map[string]func(*env){
			"subscription ended": func(e *env) { e.sim.SetSubscriptionStatus(currentIP, "expired") },
			"attached elsewhere": func(e *env) { e.sim.Attach(currentIP, e.sim.Fixture().OtherServerUUID) },
			"unreadable":         func(e *env) { e.sim.HandleStatus("subscriptions/8110/", 500) },
		} {
			t.Run(name, func(t *testing.T) {
				e := newEnv(t)
				e.sim.Own(currentIP, "8110", "active", "")
				e.sim.UseStatic(currentIP)
				e.sim.Own(heldIP, "7274", "active", "")
				e.world.set(heldIP, true, false)
				id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
				e.until(id, func(op Operation) bool { return op.Phase == PhaseVerify })
				lose(e)
				e.world.set(heldIP, true, true)
				if op := e.until(id, finished); op.Status != StatusSucceeded || op.Rollback.State == RollbackAvailable {
					t.Fatalf("op = %s rollback = %+v", op.Status, op.Rollback)
				}
			})
		}
	})
	t.Run("from a dynamic address", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(heldIP, true, true)
		op := e.until(e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID, finished)
		if op.Status != StatusSucceeded || op.Rollback.State != RollbackUnavailable {
			t.Fatalf("op = %s rollback=%+v", op.Status, op.Rollback)
		}
	})
	t.Run("target lost during the shutdown", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(currentIP, true, true)
		id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
		e.until(id, func(op Operation) bool { return op.Phase == PhaseAwaitStopped })
		e.sim.Attach(heldIP, e.sim.Fixture().OtherServerUUID)
		op := e.until(id, finished)
		if op.Status != StatusUnchanged || op.Code != CodeTargetLost {
			t.Fatalf("op = %s code=%s", op.Status, op.Code)
		}
		e.wantWrites(shutdown, start)
	})
	t.Run("edit acknowledged but ignored", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(currentIP, true, true)
		e.sim.FailNext(edit, cloudsigmatest.Fault{Status: 200})
		op := e.until(e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID, finished)
		if op.Status != StatusUnchanged || op.Code != CodeAssignUnconfirmed {
			t.Fatalf("op = %s code=%s", op.Status, op.Code)
		}
		e.wantWrites(shutdown, edit, start)
	})
	t.Run("edit rejected", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(currentIP, true, true)
		e.sim.FailNext(edit, cloudsigmatest.Fault{Status: 400})
		op := e.until(e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID, finished)
		if op.Status != StatusUnchanged || op.Code != CodeAssignRejected {
			t.Fatalf("op = %s code=%s", op.Status, op.Code)
		}
		e.wantWrites(shutdown, edit, start)
	})
	t.Run("edit answer lost but applied", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(heldIP, true, true)
		e.sim.FailNext(edit, cloudsigmatest.Fault{Drop: true, Applied: true})
		op := e.until(e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID, finished)
		if op.Status != StatusSucceeded || op.write(WriteAssign).State != WriteUnknown {
			t.Fatalf("op = %s assign=%+v", op.Status, op.write(WriteAssign))
		}
		e.wantWrites(shutdown, edit, start)
	})
}

func TestShutdownTimeoutNeverForcesAStop(t *testing.T) {
	e := newEnv(t)
	e.sim.SetGuest(cloudsigmatest.GuestIgnores)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	op := e.until(id, attention)
	if op.Code != CodeShutdownTimeout || op.InstanceStatus != "running" {
		t.Fatalf("code=%s instance=%s", op.Code, op.InstanceStatus)
	}
	for range 200 {
		e.tick()
	}
	e.wantWrites(shutdown)
	// There is nothing to start, so only closing is possible.
	if _, err := e.svc.RecoverStart(context.Background(), serverID, id, "admin"); !errors.Is(err, ErrNotRecoverable) {
		t.Errorf("start of a running instance: %v", err)
	}
	closed, err := e.svc.Close(context.Background(), serverID, id, "closer@example.com")
	if err != nil || closed.Status != StatusClosed || closed.ClosedBy != "closer@example.com" || closed.Code != CodeShutdownTimeout {
		t.Fatalf("close = %+v, %v", closed, err)
	}
	next := request(ModeRenewDynamic, "", currentIP)
	next.IdempotencyKey = "key-00000002"
	e.submit(next)
}

// A guest that powers off after the timeout must not be left down.
func TestLatePowerOffIsStillStarted(t *testing.T) {
	e := newEnv(t)
	e.svc.cfg.ShutdownTimeout = 20 * time.Second
	e.sim.SetGuest(cloudsigmatest.GuestPowersOffLate)
	e.sim.NextDynamic(freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	if op := e.until(id, attention); op.Code != CodeShutdownTimeout {
		t.Fatalf("code = %s", op.Code)
	}
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s code=%s", op.Status, op.Code)
	}
	e.wantWrites(shutdown, start)
}

func TestAuthorizationWindow(t *testing.T) {
	t.Run("expired before anything was sent", func(t *testing.T) {
		e := newEnv(t)
		id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
		e.now = e.now.Add(DefaultWindow)
		if op := e.until(id, finished); op.Status != StatusAborted || op.Code != CodeWindowExpired {
			t.Fatalf("op = %s code=%s", op.Status, op.Code)
		}
		e.wantWrites()
	})
	t.Run("expired while down still starts, but changes nothing", func(t *testing.T) {
		e := newEnv(t)
		e.sim.Own(heldIP, "7274", "active", "")
		e.world.set(currentIP, true, true)
		id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
		e.until(id, func(op Operation) bool { return op.Phase == PhaseAssign })
		e.now = e.now.Add(MaxWindow)
		op := e.until(id, finished)
		if op.Status != StatusUnchanged || op.Code != CodeWindowExpired || op.write(WriteAssign).State != WriteSkipped {
			t.Fatalf("op = %s code=%s assign=%+v", op.Status, op.Code, op.write(WriteAssign))
		}
		e.wantWrites(shutdown, start)
	})
}

func TestUnknownAnswersAreObservedNotRepeated(t *testing.T) {
	lost := cloudsigmatest.Fault{Drop: true, Applied: true}
	failed := cloudsigmatest.Fault{Status: 502, Applied: true}
	for name, fault := range map[string]cloudsigmatest.Fault{"connection lost": lost, "server error": failed} {
		t.Run(name+" but applied", func(t *testing.T) {
			e := newEnv(t)
			e.sim.NextDynamic(freshIP)
			e.sim.FailNext(shutdown, fault)
			e.sim.FailNext(start, fault)
			op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, finished)
			if op.Status != StatusSucceeded || op.write(WriteShutdown).State != WriteUnknown || op.write(WriteStart).State != WriteUnknown {
				t.Fatalf("op = %s writes=%+v", op.Status, op.Writes)
			}
			e.wantWrites(shutdown, start)
		})
	}
	t.Run("shutdown never arrived", func(t *testing.T) {
		e := newEnv(t)
		e.sim.FailNext(shutdown, cloudsigmatest.Fault{Drop: true})
		if op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, attention); op.Code != CodeShutdownTimeout {
			t.Fatalf("code = %s", op.Code)
		}
		e.wantWrites(shutdown)
	})
	t.Run("start never arrived, then a person starts it", func(t *testing.T) {
		e := newEnv(t)
		e.sim.NextDynamic(freshIP)
		e.sim.FailNext(start, cloudsigmatest.Fault{Drop: true})
		id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
		op := e.until(id, attention)
		if op.Code != CodeStartUnconfirmed || op.InstanceStatus != "stopped" {
			t.Fatalf("code=%s instance=%s", op.Code, op.InstanceStatus)
		}
		for range 100 {
			e.tick()
		}
		e.wantWrites(shutdown, start)
		if _, err := e.svc.RecoverStart(context.Background(), serverID, id, "rescuer@example.com"); err != nil {
			t.Fatal(err)
		}
		op = e.until(id, finished)
		if last := op.write(WriteStart); op.Status != StatusSucceeded || last.AuthorizedBy != "rescuer@example.com" || len(op.Writes) != 3 {
			t.Fatalf("op = %s writes=%+v", op.Status, op.Writes)
		}
		e.wantWrites(shutdown, start, start)
	})
	t.Run("start confirmed from the console", func(t *testing.T) {
		e := newEnv(t)
		e.sim.NextDynamic(freshIP)
		e.sim.FailNext(start, cloudsigmatest.Fault{Drop: true})
		id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
		e.until(id, attention)
		e.sim.ForceStatus("running")
		if op := e.until(id, finished); op.Status != StatusSucceeded {
			t.Fatalf("op = %s", op.Status)
		}
		e.wantWrites(shutdown, start)
	})
}

func TestRejectedShutdownLeavesTheInstanceAlone(t *testing.T) {
	e := newEnv(t)
	e.sim.FailNext(shutdown, cloudsigmatest.Fault{Status: 403})
	op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, finished)
	if op.Status != StatusAborted || op.Code != CodeShutdownRejected || e.sim.Status() != "running" {
		t.Fatalf("op = %s code=%s instance=%s", op.Status, op.Code, e.sim.Status())
	}
	e.wantWrites(shutdown)
}

func TestGuestThatDoesNotBootNeedsAttention(t *testing.T) {
	e := newEnv(t)
	e.sim.SetGuest(cloudsigmatest.GuestFailsToBoot)
	op := e.until(e.submit(request(ModeRenewDynamic, "", currentIP)).ID, attention)
	if op.Code != CodeStartUnconfirmed || op.Address != AddressUnknown {
		t.Fatalf("code=%s address=%s", op.Code, op.Address)
	}
	e.wantWrites(shutdown, start)
}

func TestInstanceIsNotStartedWithAnAlteredDefinition(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	e.until(id, func(op Operation) bool { return op.Phase == PhaseStart })
	e.sim.DetachDrives()
	if op := e.until(id, attention); op.Code != CodeDefinitionChanged {
		t.Fatalf("code = %s", op.Code)
	}
	e.wantWrites(shutdown)
	if _, err := e.svc.RecoverStart(context.Background(), serverID, id, "admin"); err != nil {
		t.Fatal(err)
	}
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s", op.Status)
	}
}

// Losing the process at any stored state must neither repeat a request nor leave
// the instance down.
func TestRestartAtEveryStep(t *testing.T) {
	crash := errors.New("crash")
	for _, mode := range []Mode{ModeRenewDynamic, ModeSwitchStatic} {
		for step := range 14 {
			t.Run(fmt.Sprintf("%s/after pass %d", mode, step), func(t *testing.T) {
				e := newEnv(t)
				target, want := "", freshIP
				if mode == ModeSwitchStatic {
					target, want = heldIP, heldIP
					e.sim.Own(heldIP, "7274", "active", "")
				}
				e.sim.NextDynamic(freshIP)
				e.world.set(want, true, true)
				id := e.submit(request(mode, target, currentIP)).ID
				for range step {
					e.tick()
				}
				e.svc = e.service(true)
				if op := e.until(id, finished); op.Status != StatusSucceeded || op.ResultIP != want {
					t.Fatalf("op = %s result=%s code=%s", op.Status, op.ResultIP, op.Code)
				}
				if mode == ModeSwitchStatic {
					e.wantWrites(shutdown, edit, start)
				} else {
					e.wantWrites(shutdown, start)
				}
			})
		}
	}
	// The narrow windows around a request: before it is sent, and after it is sent
	// but before the answer is stored.
	for _, kind := range []WriteKind{WriteShutdown, WriteAssign, WriteStart} {
		for _, sent := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s dispatching, sent=%v", kind, sent), func(t *testing.T) {
				e := newEnv(t)
				e.sim.Own(heldIP, "7274", "active", "")
				e.world.set(heldIP, true, true)
				id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
				phase := map[WriteKind]Phase{WriteShutdown: PhaseShutdown, WriteAssign: PhaseAssign, WriteStart: PhaseStart}[kind]
				op := e.until(id, func(op Operation) bool { return op.Phase == phase })
				cloud, err := e.svc.targets.ChangeTarget(serverID)
				if err != nil {
					t.Fatal(err)
				}
				func() {
					defer func() {
						if recovered := recover(); recovered != crash {
							t.Fatalf("recovered %v", recovered)
						}
					}()
					_ = e.svc.dispatch(context.Background(), &op, kind, func(ctx context.Context) cloudsigma.WriteResult {
						if sent {
							switch kind {
							case WriteShutdown:
								cloud.Shutdown(ctx)
							case WriteAssign:
								assignment, err := cloud.PrepareStaticIPv4(ctx, heldIP, op.Layout)
								if err != nil {
									t.Fatal(err)
								}
								cloud.AssignStaticIPv4(ctx, assignment)
							case WriteStart:
								cloud.Start(ctx)
							}
						}
						panic(crash)
					})
				}()
				if stored := e.get(id); stored.write(kind).State != WriteDispatching {
					t.Fatalf("the mark was not stored before sending: %+v", stored.write(kind))
				}
				before := len(e.sim.Writes())
				e.svc = e.service(true)
				for range 20 {
					e.tick()
				}
				if got := len(e.sim.Writes()); got != before {
					t.Fatalf("a request was sent while the mark was still trusted")
				}
				op = e.until(id, func(op Operation) bool { return finished(op) || attention(op) })
				var repeats int
				for _, write := range e.sim.Writes() {
					if string(write) == string(kind) || (kind == WriteAssign && write == edit) {
						repeats++
					}
				}
				if max := map[bool]int{false: 0, true: 1}[sent]; repeats != max {
					t.Errorf("%s was sent %d times, want %d", kind, repeats, max)
				}
				if sent && op.Status != StatusSucceeded {
					t.Errorf("op = %s code=%s, want the delivered request to be recognised", op.Status, op.Code)
				}
				if !sent && kind == WriteAssign && (op.Status != StatusServiceUnrecovered && op.Status != StatusUnchanged) {
					t.Errorf("op = %s code=%s", op.Status, op.Code)
				}
			})
		}
	}
}

func TestReplicasSendEachRequestOnce(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	replicas := make([]*Service, 6)
	for i := range replicas {
		replicas[i] = e.service(true)
	}
	for range 60 {
		var wg sync.WaitGroup
		for _, replica := range replicas {
			wg.Go(func() { replica.RunOnce(context.Background()) })
		}
		wg.Wait()
		e.now = e.now.Add(5 * time.Second)
	}
	if op := e.get(id); op.Status != StatusSucceeded {
		t.Fatalf("op = %s/%s code=%s", op.Status, op.Phase, op.Code)
	}
	e.wantWrites(shutdown, start)
}

func TestUpstreamOutageWhileDownIsWaitedOut(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	e.until(id, func(op Operation) bool { return op.Phase == PhaseStart })
	e.sim.FailReads(70)
	if op := e.until(id, attention); op.Code != CodeUpstreamUnreadable {
		t.Fatalf("code = %s", op.Code)
	}
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s", op.Status)
	}
	e.wantWrites(shutdown, start)
}

// Switching changes off mid-way must not strand a stopped instance.
func TestDisablingChangesMidwayStillStarts(t *testing.T) {
	e := newEnv(t)
	e.sim.Own(heldIP, "7274", "active", "")
	e.world.set(currentIP, true, true)
	id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
	e.until(id, func(op Operation) bool { return op.Phase == PhaseAssign })
	e.svc = e.service(false)
	if op := e.until(id, finished); op.Status != StatusUnchanged || op.Code != CodeChangeDisabled {
		t.Fatalf("op = %s code=%s", op.Status, op.Code)
	}
	e.wantWrites(shutdown, start)
}

func TestLostAnswerWhenTheDatabaseIsDown(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	cloud, _ := e.svc.targets.ChangeTarget(serverID)
	op := e.get(id)
	if err := e.svc.dispatch(context.Background(), &op, WriteShutdown, func(ctx context.Context) cloudsigma.WriteResult {
		e.store.failUpdates = 1
		return cloud.Shutdown(ctx)
	}); err != nil {
		t.Fatalf("the answer was not stored after the database came back: %v", err)
	}
	if got := e.get(id); got.write(WriteShutdown).State != WriteAccepted {
		t.Fatalf("write = %+v", got.write(WriteShutdown))
	}
}

func TestPreflightBlocks(t *testing.T) {
	cases := []struct {
		name   string
		mode   Mode
		target string
		setup  func(*env)
		want   []Code
	}{
		{"eligible", ModeRenewDynamic, "", nil, nil},
		{"changes disabled", ModeRenewDynamic, "", func(e *env) { e.svc = e.service(false) }, []Code{CodeChangeDisabled}},
		{"http rotation configured", ModeRenewDynamic, "", func(e *env) { e.conflict = true }, []Code{CodeRotationConflict}},
		{"stopped", ModeRenewDynamic, "", func(e *env) { e.sim.ForceStatus("stopped") }, []Code{CodeNotRunning, CodePreflightBlocked}},
		{"unreadable", ModeRenewDynamic, "", func(e *env) { e.sim.FailReads(99) }, []Code{CodeUpstreamUnreadable, CodePreflightBlocked}},
		{"static cannot be renewed", ModeRenewDynamic, "", func(e *env) {
			e.sim.Own(currentIP, "8110", "active", "")
			e.sim.UseStatic(currentIP)
		}, []Code{CodeNotDynamic, CodePreflightBlocked}},
		{"ephemeral drive", ModeRenewDynamic, "", ephemeral, []Code{CodePreflightBlocked}},
		{"ephemeral drive, static", ModeSwitchStatic, heldIP, func(e *env) {
			ephemeral(e)
			e.sim.Own(heldIP, "7274", "active", "")
		}, []Code{CodePreflightBlocked}},
		{"renew with a target", ModeRenewDynamic, heldIP, nil, []Code{CodeTargetNotApplicable}},
		{"no target", ModeSwitchStatic, "", nil, []Code{CodeTargetMissing}},
		{"target is current", ModeSwitchStatic, currentIP, func(e *env) {
			e.sim.Own(currentIP, "8110", "active", "")
			e.sim.UseStatic(currentIP)
		}, []Code{CodeTargetIsCurrent, CodeTargetInUse}},
		{"target not in the account", ModeSwitchStatic, heldIP, nil, []Code{CodeTargetNotOwned}},
		{"target subscription ended", ModeSwitchStatic, heldIP, func(e *env) { e.sim.Own(heldIP, "7274", "expired", "") }, []Code{CodeTargetNotOwned}},
		// Found after the shutdown, this would have cost the downtime for nothing.
		{"second NIC outside a VLAN", ModeSwitchStatic, heldIP, func(e *env) {
			e.sim.Own(heldIP, "7274", "active", "")
			e.sim.AddUnconfiguredNIC()
		}, []Code{CodeNICUnsupported}},
		{"target in use", ModeSwitchStatic, heldIP, func(e *env) {
			e.sim.Own(heldIP, "7274", "active", e.sim.Fixture().OtherServerUUID)
		}, []Code{CodeTargetInUse}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}
			plan, err := e.svc.Preflight(context.Background(), serverID, tc.mode, tc.target)
			if err != nil || !slices.Equal(plan.Blocks, tc.want) {
				t.Fatalf("blocks = %v, %v; want %v (report %v)", plan.Blocks, err, tc.want, plan.Report.BlockingReasons)
			}
			_, _, err = e.svc.Submit(context.Background(), request(tc.mode, tc.target, currentIP))
			var refused *NotEligibleError
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("submit: %v", err)
				}
			} else if !errors.As(err, &refused) {
				t.Fatalf("submit: %v, want it refused", err)
			}
			e.wantWrites()
		})
	}
}

// Switching away from a static address tolerates the static assignment and nothing
// else the preflight objects to.
func TestReportAllows(t *testing.T) {
	held := func(edit func(*cloudsigma.Report)) cloudsigma.Report {
		report := cloudsigma.Report{
			Mode: cloudsigma.ModeStatic, Bound: true, IdentityVerified: true, EphemeralDependencyExcluded: true,
			SubscriptionStatus: "active", BlockingReasons: []cloudsigma.ReasonCode{cloudsigma.ReasonStaticAssignment},
		}
		if edit != nil {
			edit(&report)
		}
		return report
	}
	if !reportAllows(ModeSwitchStatic, held(nil)) {
		t.Error("a healthy held address must be switchable")
	}
	if reportAllows(ModeRenewDynamic, held(nil)) {
		t.Error("a static address cannot be renewed")
	}
	for name, edit := range map[string]func(*cloudsigma.Report){
		"another reason": func(r *cloudsigma.Report) {
			r.BlockingReasons = append(r.BlockingReasons, cloudsigma.ReasonMultiplePublicIPv4)
		},
		"other reason only":       func(r *cloudsigma.Report) { r.BlockingReasons[0] = cloudsigma.ReasonIncomplete },
		"no reason, no verdict":   func(r *cloudsigma.Report) { r.BlockingReasons = nil },
		"manual":                  func(r *cloudsigma.Report) { r.Mode = cloudsigma.ModeManual },
		"identity not verified":   func(r *cloudsigma.Report) { r.IdentityVerified = false },
		"not bound":               func(r *cloudsigma.Report) { r.Bound = false },
		"ephemeral not excluded":  func(r *cloudsigma.Report) { r.EphemeralDependencyExcluded = false },
		"subscription not active": func(r *cloudsigma.Report) { r.SubscriptionStatus = "inactive" },
	} {
		if reportAllows(ModeSwitchStatic, held(edit)) {
			t.Errorf("%s: allowed", name)
		}
	}
	if !reportAllows(ModeRenewDynamic, cloudsigma.Report{ChangeAllowed: true}) {
		t.Error("the preflight's own candidate must be allowed")
	}
}

func ephemeral(e *env) {
	drive := e.sim.Fixture().SystemDrive()
	drive["storage_type"] = "local_nvme"
	e.sim.HandleJSON("drives/"+e.sim.Fixture().SystemDriveUUID+"/", drive)
}

func TestSubmitGuards(t *testing.T) {
	ctx := context.Background()
	for _, missing := range RequiredAcknowledgements {
		e := newEnv(t)
		req := request(ModeRenewDynamic, "", currentIP)
		req.Acknowledgements = slices.DeleteFunc(slices.Clone(RequiredAcknowledgements), func(a Acknowledgement) bool { return a == missing })
		if _, _, err := e.svc.Submit(ctx, req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("without %s: %v", missing, err)
		}
	}
	for name, edit := range map[string]func(*SubmitRequest){
		"unknown mode":     func(r *SubmitRequest) { r.Mode = "stop" },
		"short window":     func(r *SubmitRequest) { r.Window = time.Minute },
		"long window":      func(r *SubmitRequest) { r.Window = 24 * time.Hour },
		"no actor":         func(r *SubmitRequest) { r.Actor = "" },
		"no expected ip":   func(r *SubmitRequest) { r.ExpectedCurrentIP = "" },
		"bad key":          func(r *SubmitRequest) { r.IdempotencyKey = "x" },
		"private target":   func(r *SubmitRequest) { r.Mode, r.TargetIP = ModeSwitchStatic, "10.0.0.1" },
		"malformed target": func(r *SubmitRequest) { r.Mode, r.TargetIP = ModeSwitchStatic, "../ips" },
	} {
		e := newEnv(t)
		req := request(ModeRenewDynamic, "", currentIP)
		edit(&req)
		if _, _, err := e.svc.Submit(ctx, req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}

	e := newEnv(t)
	stale := request(ModeRenewDynamic, "", "198.51.100.99")
	var refused *NotEligibleError
	if _, _, err := e.svc.Submit(ctx, stale); !errors.As(err, &refused) || !slices.Contains(refused.Blocks, CodePreconditionsChanged) {
		t.Errorf("stale address: %v", err)
	}
	first := e.submit(request(ModeRenewDynamic, "", currentIP))
	again, replayed, err := e.svc.Submit(ctx, request(ModeRenewDynamic, "", currentIP))
	if err != nil || !replayed || again.ID != first.ID {
		t.Errorf("replay: %v %v %v", again.ID, replayed, err)
	}
	if _, _, err := e.svc.Submit(ctx, request(ModeSwitchStatic, heldIP, currentIP)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Errorf("reused key: %v", err)
	}
	other := request(ModeRenewDynamic, "", currentIP)
	other.IdempotencyKey = "key-00000002"
	if _, _, err := e.svc.Submit(ctx, other); !errors.As(err, &refused) || !slices.Contains(refused.Blocks, CodeInFlight) {
		t.Errorf("second change: %v", err)
	}
	if _, _, err := e.svc.Submit(ctx, SubmitRequest{ServerID: "srv-9", Mode: ModeRenewDynamic, ExpectedCurrentIP: currentIP,
		IdempotencyKey: "key-00000003", Acknowledgements: RequiredAcknowledgements, Actor: "a"}); !errors.Is(err, cloudsigma.ErrUnboundInstance) {
		t.Errorf("unbound server: %v", err)
	}
}

// The instance is checked again right before the shutdown.
func TestChangedPreconditionsAbortBeforeTheShutdown(t *testing.T) {
	for name, tamper := range map[string]func(*env){
		"address moved":     func(e *env) { e.sim.NextDynamic(freshIP); e.sim.ForceStatus("stopped"); e.sim.ForceStatus("running") },
		"drives changed":    func(e *env) { e.sim.DetachDrives() },
		"ephemeral storage": ephemeral,
		"rotation enabled":  func(e *env) { e.conflict = true },
		"disabled":          func(e *env) { e.svc = e.service(false) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
			tamper(e)
			if op := e.until(id, finished); op.Status != StatusAborted || op.Code != CodePreconditionsChanged {
				t.Fatalf("op = %s code=%s", op.Status, op.Code)
			}
			e.wantWrites()
		})
	}
}

func TestNothingSensitiveIsStoredOrLogged(t *testing.T) {
	e := newEnv(t)
	e.sim.Own(heldIP, "7274", "active", "")
	e.world.set(heldIP, true, true)
	req := request(ModeSwitchStatic, heldIP, currentIP)
	req.Reason = "see https://example.com/?token=abc password=hunter2"
	op := e.until(e.submit(req).ID, finished)
	raw, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	fixture := e.sim.Fixture()
	for _, secret := range []string{fixture.VNCPassword, fixture.MetaSecret, fixture.CredentialEmail, fixture.CredentialPassword, "hunter2", "token=abc"} {
		if strings.Contains(string(raw), secret) || strings.Contains(e.logs.String(), secret) {
			t.Errorf("%q was stored or logged", secret)
		}
	}
	for _, r := range e.sim.Requests() {
		if strings.Contains(r.RawQuery, "do=stop") || strings.HasPrefix(r.Path, "subscriptions/") && r.Method != "GET" {
			t.Errorf("forbidden request %s %s?%s", r.Method, r.Path, r.RawQuery)
		}
	}
}

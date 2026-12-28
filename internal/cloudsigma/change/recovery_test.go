package change

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/cloudsigmatest"
)

func atPhase(phase Phase) func(Operation) bool {
	return func(op Operation) bool { return op.Phase == phase }
}

// An instance that goes down while it is being verified is down, not "back with
// failed checks".
func TestInstanceThatStopsDuringVerificationIsNotAbandoned(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	e.world.set(freshIP, true, false)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	e.until(id, atPhase(PhaseVerify))
	e.sim.ForceStatus("stopped")
	op := e.until(id, attention)
	if op.Code != CodeStoppedAgain || !op.CanStart() {
		t.Fatalf("code=%s phase=%s can start=%v", op.Code, op.Phase, op.CanStart())
	}
	for range 300 {
		e.tick()
	}
	e.wantWrites(shutdown, start)
	e.world.set(freshIP, true, true)
	e.sim.NextDynamic(freshIP)
	if _, err := e.svc.RecoverStart(context.Background(), serverID, id, "admin"); err != nil {
		t.Fatal(err)
	}
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s code=%s", op.Status, op.Code)
	}
	e.wantWrites(shutdown, start, start)
}

func TestOutageDuringVerificationIsWaitedOut(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	e.world.set(freshIP, true, false)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	e.until(id, atPhase(PhaseVerify))
	e.sim.FailReads(80)
	if op := e.until(id, attention); op.Code != CodeUpstreamUnreadable {
		t.Fatalf("code = %s", op.Code)
	}
	// The checks get a full window once the instance can be read again.
	e.until(id, func(op Operation) bool { return op.Status == StatusRunning })
	for range 10 {
		e.tick()
	}
	e.world.set(freshIP, true, true)
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s code=%s", op.Status, op.Code)
	}
}

// Storing the mark can succeed without the process learning about it. Nothing was
// sent then, so the request must still go out.
func TestMarkWithoutAnAnswerIsTakenBack(t *testing.T) {
	for _, kind := range []WriteKind{WriteShutdown, WriteAssign, WriteStart} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.sim.Own(heldIP, "7274", "active", "")
			e.world.set(heldIP, true, true)
			failed := false
			e.store.afterUpdate = func(op Operation) error {
				if write := op.dispatching(); write != nil && write.Kind == kind && !failed {
					failed = true
					return errors.New("connection reset")
				}
				return nil
			}
			id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
			if op := e.until(id, func(op Operation) bool { return finished(op) || attention(op) }); op.Status != StatusSucceeded || !failed {
				t.Fatalf("op = %s code=%s failed=%v writes=%+v", op.Status, op.Code, failed, op.Writes)
			}
			e.wantWrites(shutdown, edit, start)
		})
	}
}

// Stopping the process must not turn an unsent start into a doubtful one.
func TestShutdownOfTheProcessDoesNotStrandAStart(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	op := e.until(id, atPhase(PhaseStart))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.svc.dispatch(ctx, &op, WriteStart, func(context.Context) cloudsigma.WriteResult {
		t.Error("a request was started while the process was stopping")
		return cloudsigma.WriteResult{Outcome: cloudsigma.WriteAccepted}
	}); err == nil {
		t.Error("dispatch reported success")
	}
	if stored := e.get(id); stored.write(WriteStart).State != WritePending {
		t.Fatalf("start = %+v", stored.write(WriteStart))
	}
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s", op.Status)
	}
}

// The window counts when the request leaves, not when its preparation began.
func TestWindowIsCheckedRightBeforeSending(t *testing.T) {
	for _, kind := range []WriteKind{WriteShutdown, WriteAssign} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.sim.Own(heldIP, "7274", "active", "")
			e.world.set(currentIP, true, true)
			e.store.afterUpdate = func(op Operation) error {
				if write := op.dispatching(); write != nil && write.Kind == kind {
					e.now = op.AuthorizedUntil.Add(time.Second)
				}
				return nil
			}
			id := e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID
			op := e.until(id, finished)
			if op.Code != CodeWindowExpired {
				t.Fatalf("op = %s code=%s", op.Status, op.Code)
			}
			if kind == WriteShutdown {
				e.wantWrites()
			} else {
				e.wantWrites(shutdown, start)
			}
		})
	}
}

// A NIC added in the CloudSigma console right before the edit must survive it.
func TestEditDoesNotUndoAConcurrentChange(t *testing.T) {
	e := newEnv(t)
	e.sim.Own(heldIP, "7274", "active", "")
	e.store.afterUpdate = func(op Operation) error {
		if write := op.dispatching(); write != nil && write.Kind == WriteAssign && write.Attempts == 1 {
			e.sim.AddUnconfiguredNIC()
		}
		return nil
	}
	op := e.until(e.submit(request(ModeSwitchStatic, heldIP, currentIP)).ID, func(op Operation) bool { return finished(op) || attention(op) })
	if nics := e.sim.Definition()["nics"].([]any); len(nics) != 2 {
		t.Fatalf("the edit removed the NIC that was added meanwhile")
	}
	if op.Code != CodeDefinitionChanged {
		t.Fatalf("op = %s code=%s", op.Status, op.Code)
	}
	e.wantWrites(shutdown)
}

// Authorizing a start accepts only the definition the person was told about.
func TestStartIsNotAuthorizedForAnUnseenDefinition(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	e.sim.FailNext(start, cloudsigmatest.Fault{Drop: true})
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	if op := e.until(id, attention); op.Code != CodeStartUnconfirmed {
		t.Fatalf("code = %s", op.Code)
	}
	e.sim.DetachDrives()
	if _, err := e.svc.RecoverStart(ctx, serverID, id, "admin"); !errors.Is(err, ErrDefinitionChanged) {
		t.Fatalf("start with an unseen change: %v", err)
	}
	if op := e.get(id); op.Code != CodeDefinitionChanged || !attention(op) {
		t.Fatalf("the change was not reported: %s/%s", op.Status, op.Code)
	}
	e.wantWrites(shutdown, start)
	// Altered once more after it was reported.
	e.sim.AddUnconfiguredNIC()
	if _, err := e.svc.RecoverStart(ctx, serverID, id, "admin"); !errors.Is(err, ErrDefinitionChanged) {
		t.Fatalf("start with a second unseen change: %v", err)
	}
	if _, err := e.svc.RecoverStart(ctx, serverID, id, "admin"); err != nil {
		t.Fatal(err)
	}
	e.until(id, func(op Operation) bool { return len(e.sim.Writes()) == 3 })
}

// Without anyone asking, a definition altered after a doubtful start is reported.
func TestDefinitionChangeAfterADoubtfulStartIsReported(t *testing.T) {
	e := newEnv(t)
	e.sim.FailNext(start, cloudsigmatest.Fault{Drop: true})
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	e.until(id, attention)
	e.sim.DetachDrives()
	e.until(id, func(op Operation) bool { return op.Code == CodeDefinitionChanged })
}

// A refused start had no effect, so it is tried again until it works.
func TestRejectedStartIsRetried(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP)
	for range 15 {
		e.sim.FailNext(start, cloudsigmatest.Fault{Status: 409})
	}
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	if op := e.until(id, attention); op.Code != CodeStartRejected || op.write(WriteStart).HTTPStatus != 409 {
		t.Fatalf("code=%s start=%+v", op.Code, op.write(WriteStart))
	}
	op := e.until(id, finished)
	if op.Status != StatusSucceeded || op.write(WriteStart).Attempts != 16 || len(op.Writes) != 2 {
		t.Fatalf("op = %s writes=%+v", op.Status, op.Writes)
	}
}

// Someone started the instance first, and it stopped again: no start was sent yet.
func TestSkippedStartIsSentWhenTheInstanceStopsAgain(t *testing.T) {
	e := newEnv(t)
	e.sim.NextDynamic(freshIP, freshIP)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	e.until(id, atPhase(PhaseStart))
	e.sim.ForceStatus("running")
	e.until(id, atPhase(PhaseAwaitRunning))
	e.sim.ForceStatus("stopped")
	if op := e.until(id, finished); op.Status != StatusSucceeded {
		t.Fatalf("op = %s code=%s", op.Status, op.Code)
	}
	e.wantWrites(shutdown, start)
}

func TestServerIDIsMatchedExactly(t *testing.T) {
	e := newEnv(t)
	req := request(ModeRenewDynamic, "", currentIP)
	req.ServerID = " " + serverID
	if _, _, err := e.svc.Submit(context.Background(), req); !errors.Is(err, cloudsigma.ErrUnboundInstance) {
		t.Fatalf("submit with a padded server id: %v", err)
	}
}

// Only the attempt that failed to be stored may be taken back. Another replica's
// mark stands for a request that is being sent.
func TestMarkOfAnotherReplicaIsKept(t *testing.T) {
	e := newEnv(t)
	id := e.submit(request(ModeRenewDynamic, "", currentIP)).ID
	op := e.get(id)
	write := op.write(WriteShutdown)
	write.State, write.Attempt = WriteDispatching, "theirs"
	if err := e.store.UpdateCloudSigmaChange(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	e.svc.unmark(context.Background(), serverID, id, WriteShutdown, "ours")
	if got := e.get(id); got.write(WriteShutdown).State != WriteDispatching {
		t.Fatalf("the mark was taken back: %+v", got.write(WriteShutdown))
	}
	e.svc.unmark(context.Background(), serverID, id, WriteShutdown, "theirs")
	if got := e.get(id); got.write(WriteShutdown).State != WriteNotSent {
		t.Fatalf("the own mark was kept: %+v", got.write(WriteShutdown))
	}
}

func TestSendable(t *testing.T) {
	always := map[WriteState]bool{WritePending: true, WriteNotSent: true}
	for _, kind := range []WriteKind{WriteShutdown, WriteAssign, WriteStart} {
		for _, state := range []WriteState{WritePending, WriteDispatching, WriteAccepted, WriteRejected, WriteNotSent, WriteUnknown, WriteSkipped} {
			want := always[state] || (kind == WriteStart && state == WriteRejected)
			if got := (&Write{Kind: kind, State: state}).sendable(); got != want {
				t.Errorf("%s %s: sendable = %v, want %v", kind, state, got, want)
			}
		}
	}
}

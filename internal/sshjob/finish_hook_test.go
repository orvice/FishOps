package sshjob

import (
	"context"
	"sync"
	"testing"
	"time"
)

type completions struct {
	mu  sync.Mutex
	all []Completion
}

func (c *completions) record(done Completion) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all = append(c.all, done)
}

func (c *completions) get() []Completion {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Completion(nil), c.all...)
}

func (c *completions) expectOnce(t *testing.T, jobID string, status Status, exitCode int) {
	t.Helper()
	waitFor(t, func() bool { return len(c.get()) > 0 }, "completion hook")
	// Leave time for a wrong second call.
	time.Sleep(100 * time.Millisecond)
	got := c.get()
	if len(got) != 1 {
		t.Fatalf("hook ran %d times, want once: %+v", len(got), got)
	}
	if d := got[0]; d.JobID != jobID || d.ServerID != "srv-1" || d.Status != status || d.ExitCode != exitCode || d.FinishedAt.IsZero() {
		t.Fatalf("completion = %+v, want job %s %s exit %d", d, jobID, status, exitCode)
	}
}

func TestOnFinishRunsOncePerJob(t *testing.T) {
	for name, tc := range map[string]struct {
		command string
		status  Status
		exit    int
	}{
		"success": {"out ok", StatusSucceeded, 0},
		"failure": {"exit 3", StatusFailed, 3},
	} {
		t.Run(name, func(t *testing.T) {
			var done completions
			e := newEnv(t, func(c *Config) { c.OnFinish = done.record })
			snap := e.start(t, e.mgr, tc.command, nil)
			waitStatus(t, e.mgr, snap.Meta.JobID, tc.status)
			done.expectOnce(t, snap.Meta.JobID, tc.status, tc.exit)
		})
	}
}

func TestOnFinishRunsOnceWhenAnotherReplicaCancels(t *testing.T) {
	var done completions
	hook := func(c *Config) { c.OnFinish = done.record }
	e := newEnv(t, hook)
	other := e.newManager(t, "inst-b", hook)
	snap := e.start(t, e.mgr, "sleep 30s", nil)
	if _, err := other.Cancel(t.Context(), snap.Meta.JobID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, other, snap.Meta.JobID, StatusCanceled)
	done.expectOnce(t, snap.Meta.JobID, StatusCanceled, -1)
}

func TestOnFinishReportsAnOrphanedJobOnceAsLost(t *testing.T) {
	var done completions
	hook := func(c *Config) { c.OnFinish = done.record; c.LostAfter = time.Second }
	e := newEnv(t, hook)
	other := e.newManager(t, "inst-b", hook)
	orphan := newMeta("srv-1")
	orphan.HeartbeatAt = time.Now().Add(-time.Minute)
	if err := e.store.Create(t.Context(), orphan, 1); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, m := range []*Manager{e.mgr, other} {
		wg.Go(func() {
			if meta, err := m.Status(context.Background(), orphan.JobID); err != nil || meta.Status != StatusLost {
				t.Errorf("status = %v, %v; want lost", meta.Status, err)
			}
		})
	}
	wg.Wait()
	done.expectOnce(t, orphan.JobID, StatusLost, -1)
}

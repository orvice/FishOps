package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/iprotation"
	"github.com/orvice/FishOps/internal/iprotation/policy"
	"github.com/orvice/FishOps/internal/iprotation/policy/automation"
	"github.com/orvice/FishOps/internal/store"
)

// This file rehearses moving ExampleServer from its existing automation to FishOps.
//
// It drives the acceptance harness (real webhook, MongoDB, policy engine and
// executor; fake provider), plus a stand-in for the existing automation that posts to
// the same fake provider. The stand-in responds to firing alerts only.

const (
	exampleServerDoc       = "../../docs/ip-rotation-rehearsal.md"
	exampleServerAlertName = "ExampleLowTraffic"
	exampleServerAdmin     = "admin@example.test"
	exampleServerHost      = "server-a.example.test"
	exampleServerHealth    = "https://server-a.example.test/healthz"
)

// exampleServerAlert is one low-traffic alert lifecycle.
type exampleServerAlert struct{ startsAt time.Time }

// sendAlert delivers a Grafana payload for ExampleServer through the real webhook.
func (h *accHarness) sendAlert(a exampleServerAlert, status, alertName, fingerprint string, annotations map[string]string) {
	h.t.Helper()
	notes := map[string]string{"summary": "server-a traffic is low"}
	for k, v := range annotations {
		notes[k] = v
	}
	alert := map[string]any{
		"status":      status,
		"labels":      map[string]string{"alertname": alertName, "severity": "warning", "server_id": accServerID},
		"annotations": notes,
		"startsAt":    a.startsAt.Format(time.RFC3339Nano),
		"fingerprint": fingerprint,
	}
	if status == "resolved" {
		alert["endsAt"] = h.now().Format(time.RFC3339Nano)
	}
	body, err := json.Marshal(map[string]any{"status": status, "alerts": []any{alert}})
	if err != nil {
		h.t.Fatal(err)
	}
	if code := h.deliver(body, true); code != http.StatusAccepted {
		h.t.Fatalf("webhook status = %d, want 202", code)
	}
}

func (h *accHarness) lowTraffic() exampleServerAlert {
	h.t.Helper()
	a := exampleServerAlert{startsAt: h.now()}
	h.sendAlert(a, "firing", exampleServerAlertName, "fp-example-low", nil)
	return a
}

func (h *accHarness) recovered(a exampleServerAlert) {
	h.t.Helper()
	h.sendAlert(a, "resolved", exampleServerAlertName, "fp-example-low", nil)
}

// finish lets the executor send, then verify, whatever was queued.
func (h *accHarness) finish() {
	h.settle()
	h.advance(10 * time.Second)
	h.dispatchOnce()
}

// exampleServerAddress makes the provider hand out a new address and points DNS at it.
func (h *accHarness) exampleServerAddress(ip string) {
	h.mu.Lock()
	h.responseIP = ip
	h.mu.Unlock()
	h.observer.setDNS(exampleServerHost, ip)
}

func exampleServerPolicy(mode policy.Mode) policy.Policy {
	return policy.Policy{
		ServerID: accServerID, Mode: mode,
		Match:              policy.MatchRules{AlertNames: []string{exampleServerAlertName}},
		MaxEventAgeSeconds: 300, ApprovalTTLSeconds: 900,
	}
}

func (h *accHarness) seedExampleServer(enabled bool) {
	h.t.Helper()
	h.seedServerNamed(accServerID, "server-a", func(cfg *store.IPRotationConfig) {
		cfg.Enabled = enabled
		cfg.DDNSHostname = exampleServerHost
		cfg.VerifyHTTPSURL = exampleServerHealth
		cfg.VerifyHTTPSHost = exampleServerHost
	})
	h.exampleServerAddress(accNewIP)
}

func (h *accHarness) seedExampleServerAutomatic() {
	h.t.Helper()
	h.seedExampleServer(true)
	h.seedPolicy(exampleServerPolicy(policy.ModeAutomatic))
	h.seedGrant(accServerID, exampleServerAdmin)
}

// lastDecision renders the newest recorded decision as "outcome / reason".
func (h *accHarness) lastDecision() string {
	h.t.Helper()
	var newest *policy.Decision
	all := h.decisions()
	for i := range all {
		if newest == nil || all[i].DecidedAt.After(newest.DecidedAt) {
			newest = &all[i]
		}
	}
	if newest == nil {
		return "无决策"
	}
	return fmt.Sprintf("%s / %s", newest.Outcome, newest.ReasonCode)
}

// exampleServerReplay is one replayed sample. The same rows are the comparison table in the
// document, so the published differences are what the rehearsal actually observed.
type exampleServerReplay struct {
	sample    string
	reference string // expected behavior for this example
	fishops   string // FishOps' last decision
	posts     int    // rotation requests FishOps sent
	run       func(h *accHarness)
}

var exampleServerReplays = []exampleServerReplay{
	{"流量正常", "不换", "无决策", 0, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.finish()
	}},
	{"双向低流量满 5 分钟", "换", "executed / allowed", 1, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.lowTraffic()
		h.finish()
	}},
	{"断采，规则进入 No Data", "不换", "无决策", 0, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.sendAlert(exampleServerAlert{h.now()}, "firing", "DatasourceNoData", "fp-gap", nil)
		h.finish()
	}},
	{"断采，规则把 No Data 当作 Alerting", "不换", "无决策", 0, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.sendAlert(exampleServerAlert{h.now()}, "firing", exampleServerAlertName, "fp-example-low",
			map[string]string{"grafana_state_reason": "NoData"})
		h.finish()
	}},
	{"低流量，同时另一条规则断采", "不换", "blocked / alert_not_actionable", 0, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.sendAlert(exampleServerAlert{h.now()}, "firing", "DatasourceNoData", "fp-gap", nil)
		h.lowTraffic()
		h.finish()
	}},
	{"IP 已在外部变化，FishOps 仍记着旧地址", "不换", "executed / allowed", 1, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.observer.setDNS(exampleServerHost, accOtherIP) // the real address is no longer accOldIP
		h.lowTraffic()
		h.finish()
	}},
	{"IP 已变化，当前 IP 尚未在 FishOps 确认", "不换", "blocked / current_ip_unverified", 0, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.forgetCurrentIP()
		h.lowTraffic()
		h.finish()
	}},
	{"FishOps 上次结果未知", "不换", "blocked / current_ip_unverified", 1, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.setProviderMode(accProviderServerError)
		first := h.lowTraffic()
		h.finish() // the one request whose outcome is unknown
		h.setProviderMode(accProviderOK)
		h.advance(10 * time.Minute)
		h.recovered(first)
		h.advance(10 * time.Minute)
		h.lowTraffic()
		h.finish()
	}},
	{"旧任务上次结果未知，未告知 FishOps", "不换", "executed / allowed", 1, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		h.lowTraffic()
		h.finish()
	}},
	{"启用自动模式时告警早已触发", "换", "blocked / policy_missing", 0, func(h *accHarness) {
		h.seedExampleServer(true)
		a := h.lowTraffic()
		h.finish()
		h.advance(time.Minute)
		h.seedPolicy(exampleServerPolicy(policy.ModeAutomatic))
		h.seedGrant(accServerID, exampleServerAdmin)
		h.sendAlert(a, "firing", exampleServerAlertName, "fp-example-low", nil) // Grafana repeats it
		h.finish()
	}},
	{"换过一次后流量仍低，告警未恢复", "待核对", "executed / allowed", 1, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		a := h.lowTraffic()
		h.finish()
		h.advance(time.Hour)
		h.sendAlert(a, "firing", exampleServerAlertName, "fp-example-low", nil)
		h.finish()
	}},
	{"换过后恢复，10 分钟后又低", "待核对", "executed / allowed", 2, func(h *accHarness) {
		h.seedExampleServerAutomatic()
		a := h.lowTraffic()
		h.finish()
		h.recovered(a)
		h.finish()
		h.advance(10 * time.Minute)
		h.exampleServerAddress(accOtherIP)
		h.lowTraffic()
		h.finish()
	}},
}

// forgetCurrentIP removes the recorded address, the state a Server is in before an
// admin first confirms one.
func (h *accHarness) forgetCurrentIP() {
	h.t.Helper()
	if _, err := h.db.Collection("ip_rotation_states").DeleteMany(context.Background(),
		map[string]string{"server_id": accServerID}); err != nil {
		h.t.Fatal(err)
	}
	cur, err := h.store.GetIPRotationCurrentIP(context.Background(), accServerID)
	if err != nil || cur.State != string(iprotation.IPStateUnset) {
		h.t.Fatalf("current ip = %+v, %v, want unset", cur, err)
	}
}

func TestExampleServerRehearsalReplay(t *testing.T) {
	for _, r := range exampleServerReplays {
		t.Run(r.sample, func(t *testing.T) {
			h := newAccHarness(t)
			r.run(h)
			got := h.lastDecision()
			t.Logf("参考规则=%s FishOps=%s 请求数=%d", r.reference, got, h.postCount())
			if got != r.fishops || h.postCount() != r.posts {
				t.Fatalf("decision = %q posts = %d, want %q and %d", got, h.postCount(), r.fishops, r.posts)
			}
		})
	}
}

// TestExampleServerDocMatchesRehearsal keeps the published comparison equal to the rows the
// rehearsal asserts. It needs no database.
func TestExampleServerDocMatchesRehearsal(t *testing.T) {
	raw, err := os.ReadFile(exampleServerDoc)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range exampleServerReplays {
		decision := r.fishops
		if decision != "无决策" {
			decision = "`" + decision + "`"
		}
		row := fmt.Sprintf("| %s | %s | %s | %d |", r.sample, r.reference, decision, r.posts)
		if !strings.Contains(string(raw), row) {
			t.Errorf("%s has no row %q", exampleServerDoc, row)
		}
	}
}

// legacyExecutor stands in for the existing ExampleServer automation: while enabled it answers
// every low-traffic condition with one request to the same provider.
type legacyExecutor struct {
	h       *accHarness
	enabled bool
	posts   int
}

func (l *legacyExecutor) onLowTraffic() {
	l.h.t.Helper()
	if !l.enabled {
		return
	}
	resp, err := l.h.provider.Client().Post(l.h.provider.URL+"/rotate", "application/json", nil)
	if err != nil {
		l.h.t.Fatal(err)
	}
	_ = resp.Body.Close()
	l.posts++
}

// configure changes ExampleServer's rotation config the way the console does.
func (h *accHarness) configure(mutate func(*store.IPRotationConfig)) {
	h.t.Helper()
	cfg, err := h.store.GetIPRotationConfig(context.Background(), accServerID)
	if err != nil {
		h.t.Fatal(err)
	}
	mutate(&cfg)
	if _, err := h.store.UpsertIPRotationConfig(context.Background(), cfg); err != nil {
		h.t.Fatal(err)
	}
}

func (h *accHarness) setExampleServerMode(mode policy.Mode) {
	h.t.Helper()
	var revision uint64
	if cur, err := h.store.GetIPRotationPolicy(context.Background(), accServerID); err == nil {
		revision = cur.Revision
	} else if !errors.Is(err, store.ErrIPRotationPolicyNotFound) {
		h.t.Fatal(err)
	}
	if _, err := h.store.UpsertIPRotationPolicy(context.Background(), exampleServerPolicy(mode), revision); err != nil {
		h.t.Fatal(err)
	}
}

// stopFishOps is the first half of the documented rollback.
func (h *accHarness) stopFishOps() {
	h.t.Helper()
	ctx := context.Background()
	if _, err := h.store.SetIPRotationPolicyPaused(ctx, accServerID, true, exampleServerAdmin, "roll back"); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.store.RevokeIPRotationAutoAuthorization(ctx, accServerID, exampleServerAdmin, "roll back"); err != nil {
		h.t.Fatal(err)
	}
	h.configure(func(cfg *store.IPRotationConfig) { cfg.Enabled = false })
}

// fishOpsQuiet is the documented gate before the existing automation may run again.
// Every fact comes from a read the console or MCP also offers.
func (h *accHarness) fishOpsQuiet() error {
	h.t.Helper()
	ctx := context.Background()
	p, err := h.store.GetIPRotationPolicy(ctx, accServerID)
	if err != nil && !errors.Is(err, store.ErrIPRotationPolicyNotFound) {
		return err
	}
	if err == nil && p.Mode != policy.ModeDisabled && !p.Paused {
		return errors.New("the policy can still act")
	}
	cfg, err := h.store.GetIPRotationConfig(ctx, accServerID)
	if err != nil {
		return err
	}
	if cfg.Enabled {
		return errors.New("a manual rotation is still possible")
	}
	for _, a := range h.approvalsList() {
		if a.Status == policy.ApprovalPending {
			return errors.New("an approval is still pending")
		}
	}
	op, err := h.store.FindIPRotationInFlightForSlot(ctx, cfg.SlotKey())
	if err == nil {
		return fmt.Errorf("operation %s is still %s", op.ID, op.Status)
	}
	if !store.IsNotFound(err) {
		return err
	}
	return nil
}

// At every step of the documented order, one low-traffic alert reaches at most one
// executor, and it is the expected one.
func TestExampleServerCutoverKeepsOneExecutor(t *testing.T) {
	h := newAccHarness(t)
	ctx := context.Background()
	h.seedExampleServer(false)
	h.forgetCurrentIP()
	legacy := &legacyExecutor{h: h, enabled: true}
	approve := func() {
		for _, a := range h.approvalsList() {
			if a.Status != policy.ApprovalPending {
				continue
			}
			if _, err := h.approvals.Approve(ctx, automation.ApproveRequest{
				ApprovalID: a.ID, Actor: exampleServerAdmin, ExpectedIP: a.ExpectedCurrentIP,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	steps := []struct {
		name       string
		change     func()
		decision   string
		unapproved int // FishOps requests before a human approves
		wantLegacy int
		wantOurs   int
	}{
		{name: "现状", change: func() {}, decision: "blocked / policy_missing", wantLegacy: 1},
		{name: "影子对比", change: func() { h.setExampleServerMode(policy.ModeNotifyOnly) },
			decision: "blocked / config_not_ready", wantLegacy: 1},
		{name: "停用旧任务", change: func() { legacy.enabled = false }, decision: "blocked / config_not_ready"},
		{name: "审批模式", change: func() {
			h.configure(func(cfg *store.IPRotationConfig) { cfg.Enabled = true })
			if _, err := h.store.SetIPRotationCurrentIP(ctx, accServerID, "203.0.113.20"); err != nil {
				t.Fatal(err)
			}
			h.setExampleServerMode(policy.ModeRequireApproval)
		}, decision: "approval_pending / allowed", wantOurs: 1},
		{name: "自动模式", change: func() {
			h.setExampleServerMode(policy.ModeAutomatic)
			h.seedGrant(accServerID, exampleServerAdmin)
		}, decision: "executed / allowed", unapproved: 1, wantOurs: 1},
		{name: "回滚：停用 FishOps", change: h.stopFishOps, decision: "blocked / policy_paused"},
		{name: "回滚：恢复旧任务", change: func() {
			if err := h.fishOpsQuiet(); err != nil {
				t.Fatalf("FishOps is not quiet: %v", err)
			}
			legacy.enabled = true
		}, decision: "blocked / policy_paused", wantLegacy: 1},
	}
	for i, step := range steps {
		step.change()
		h.exampleServerAddress(fmt.Sprintf("203.0.113.%d", 100+i))
		legacyBefore, totalBefore := legacy.posts, h.postCount()

		a := h.lowTraffic()
		legacy.onLowTraffic()
		h.finish()
		if got := h.lastDecision(); got != step.decision {
			t.Fatalf("%s: decision = %q, want %q", step.name, got, step.decision)
		}
		ours := h.postCount() - totalBefore - (legacy.posts - legacyBefore)
		if ours != step.unapproved {
			t.Fatalf("%s: FishOps sent %d before any approval, want %d", step.name, ours, step.unapproved)
		}
		approve()
		h.finish()

		gotLegacy := legacy.posts - legacyBefore
		gotOurs := h.postCount() - totalBefore - gotLegacy
		t.Logf("%s：旧任务 %d，FishOps %d", step.name, gotLegacy, gotOurs)
		if gotLegacy != step.wantLegacy || gotOurs != step.wantOurs {
			t.Fatalf("%s: legacy %d and FishOps %d, want %d and %d", step.name, gotLegacy, gotOurs, step.wantLegacy, step.wantOurs)
		}
		if gotLegacy+gotOurs > 1 {
			t.Fatalf("%s: two executors acted on one alert", step.name)
		}
		h.recovered(a)
		h.finish()
		h.advance(10 * time.Minute)
	}

	// Both FishOps rotations finished with every check the acceptance table lists.
	for _, op := range h.operations() {
		if op.Status != string(iprotation.StatusChanged) {
			t.Fatalf("operation %s = %s, want changed", op.ID, op.Status)
		}
		for _, check := range op.Verifications {
			if check.State != string(iprotation.VerificationPassed) {
				t.Fatalf("operation %s check %s = %s", op.ID, check.Kind, check.State)
			}
		}
	}
}

// While the existing automation still runs, nobody can start a manual rotation from
// FishOps either, because the rotation config stays disabled.
func TestExampleServerShadowPeriodBlocksManualRotation(t *testing.T) {
	h := newAccHarness(t)
	h.seedExampleServer(false)
	pre, err := h.exec.Preflight(context.Background(), accServerID, exampleServerAdmin, "api")
	if err != nil {
		t.Fatal(err)
	}
	if pre.Eligible || pre.ConfirmationID != "" {
		t.Fatalf("preflight = %+v, want it refused", pre)
	}
}

// The reason the order matters: FishOps' slot cannot see an executor outside it, so
// enabling FishOps first rotates twice for one alert.
func TestExampleServerWrongOrderRotatesTwice(t *testing.T) {
	h := newAccHarness(t)
	h.seedExampleServerAutomatic()
	legacy := &legacyExecutor{h: h, enabled: true}
	h.lowTraffic()
	legacy.onLowTraffic()
	h.finish()
	if got := h.postCount(); got != 2 {
		t.Fatalf("requests = %d, want 2: this control must show the hazard", got)
	}
}

// Rolling back stops an operation that is queued but not sent.
func TestExampleServerRollbackStopsAQueuedRotation(t *testing.T) {
	h := newAccHarness(t)
	h.seedExampleServerAutomatic()
	h.lowTraffic()
	h.consumeOnce()
	if err := h.fishOpsQuiet(); err == nil {
		t.Fatal("a queued rotation must keep the gate closed")
	}
	h.stopFishOps()
	h.dispatchOnce()
	h.assertNoPost("rollback before dispatch")
	if err := h.fishOpsQuiet(); err != nil {
		t.Fatalf("FishOps is not quiet: %v", err)
	}
}

// An unknown result survives everything except a human's answer.
func TestExampleServerUnknownOutcomeNeverClearsItself(t *testing.T) {
	unknown := func(t *testing.T) (*accHarness, store.IPRotationOperation) {
		h := newAccHarness(t)
		h.seedExampleServerAutomatic()
		h.setProviderMode(accProviderServerError)
		h.lowTraffic()
		h.finish()
		h.setProviderMode(accProviderOK)
		// The name already resolves to a new address: even so, FishOps must not decide.
		h.observer.setDNS(exampleServerHost, accNewIP)
		h.stopFishOps()
		if err := h.store.DeleteIPRotationPolicy(context.Background(), accServerID); err != nil {
			t.Fatal(err)
		}
		for range 5 {
			h.advance(7 * 24 * time.Hour)
			h.settle()
		}
		ops := h.operations()
		if len(ops) != 1 || ops[0].Status != string(iprotation.StatusOutcomeUnknown) {
			t.Fatalf("operations = %+v, want one still unknown", ops)
		}
		if err := h.fishOpsQuiet(); err == nil {
			t.Fatal("an unknown result must keep the old automation stopped")
		}
		h.assertOnePost("unknown result")
		return h, ops[0]
	}

	t.Run("an admin supplies the observed address", func(t *testing.T) {
		h, op := unknown(t)
		if _, resolved, err := h.exec.ResolveOutcome(context.Background(), accServerID, op.ID, accNewIP, true); err != nil || !resolved {
			t.Fatalf("resolve = %v, %v", resolved, err)
		}
		if err := h.fishOpsQuiet(); err != nil {
			t.Fatal(err)
		}
		h.assertOnePost("after the manual check")
	})

	t.Run("an admin gives up and the address stays unverified", func(t *testing.T) {
		h, op := unknown(t)
		if _, err := h.exec.GiveUpUnknown(context.Background(), accServerID, op.ID); err != nil {
			t.Fatal(err)
		}
		cur, err := h.store.GetIPRotationCurrentIP(context.Background(), accServerID)
		if err != nil || cur.State != string(iprotation.IPStateUnverified) {
			t.Fatalf("current ip = %+v, %v, want unverified", cur, err)
		}
		h.assertOnePost("after giving up")
	})
}

package store_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/bootstrap"
	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/change"
	"github.com/orvice/FishOps/internal/cloudsigma/cloudsigmatest"
	"github.com/orvice/FishOps/internal/store"
)

func newChangeStore(t *testing.T) *store.MongoStore {
	t.Helper()
	st, _ := newAcceptanceStore(t)
	for range 2 {
		if err := st.EnsureCloudSigmaChangeIndexes(context.Background()); err != nil {
			t.Fatalf("ensure indexes: %v", err)
		}
	}
	return st
}

func sampleChange(id, server, key, instance string, at time.Time) change.Operation {
	return change.Operation{
		ID: id, ServerID: server, Region: cloudsigma.RegionClark, InstanceUUID: instance, IdempotencyKey: key,
		Mode: change.ModeSwitchStatic, PreviousIP: "198.51.100.24", TargetIP: "192.0.2.44", Layout: "l",
		PrevMode: cloudsigma.ModeDHCP, Actor: "admin@example.com", Acknowledgements: change.RequiredAcknowledgements,
		AuthorizedUntil: at.Add(time.Hour), Status: change.StatusRunning, Phase: change.PhaseShutdown, Address: change.AddressUnknown,
		Writes: []change.Write{{Kind: change.WriteShutdown, State: change.WritePending, AuthorizedBy: "admin@example.com"}},
		Checks: []change.Check{{Kind: change.CheckAddress, State: change.CheckPending}}, PhaseDeadline: at, NextRunAt: at, CreatedAt: at, UpdatedAt: at,
	}
}

func TestCloudSigmaChangeStoreRules(t *testing.T) {
	st, ctx := newChangeStore(t), context.Background()
	at := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	if open, err := st.HasOpenCloudSigmaChange(ctx); open || err != nil {
		t.Fatalf("empty collection: open=%v, %v", open, err)
	}
	first := sampleChange("c1", "srv-1", "key-1", "i-1", at)
	if err := st.CreateCloudSigmaChange(ctx, first); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetCloudSigmaChange(ctx, "srv-1", "c1"); err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("round trip:\ngot  %+v\nwant %+v (%v)", got, first, err)
	}
	if _, err := st.GetCloudSigmaChange(ctx, "srv-2", "c1"); !errors.Is(err, change.ErrNotFound) {
		t.Errorf("another server's change: %v", err)
	}
	// The same instance bound to another server id is still the same machine.
	if err := st.CreateCloudSigmaChange(ctx, sampleChange("c2", "srv-2", "key-2", "i-1", at)); !errors.Is(err, change.ErrInFlight) {
		t.Errorf("second change of one instance: %v", err)
	}
	if err := st.CreateCloudSigmaChange(ctx, sampleChange("c3", "srv-1", "key-1", "i-9", at)); !errors.Is(err, change.ErrIdempotencyConflict) {
		t.Errorf("reused key: %v", err)
	}
	if err := st.CreateCloudSigmaChange(ctx, sampleChange("c4", "srv-1", "key-4", "i-2", at.Add(time.Minute))); err != nil {
		t.Errorf("another instance: %v", err)
	}

	due, err := st.ListDueCloudSigmaChanges(ctx, at, 10)
	if err != nil || len(due) != 1 || due[0].ID != "c1" {
		t.Errorf("due = %+v, %v", due, err)
	}
	// Needing attention still holds the instance and is still watched.
	attention := first
	attention.Status = change.StatusNeedsAttention
	if err := st.UpdateCloudSigmaChange(ctx, attention); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateCloudSigmaChange(ctx, first); !errors.Is(err, change.ErrStale) {
		t.Errorf("update from an old version: %v", err)
	}
	if held, err := st.FindCloudSigmaChangeInFlight(ctx, cloudsigma.RegionClark, "i-1"); err != nil || held.ID != "c1" || held.Version != 1 {
		t.Errorf("in flight = %+v, %v", held, err)
	}
	attention.Version, attention.Status = 1, change.StatusClosed
	if err := st.UpdateCloudSigmaChange(ctx, attention); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FindCloudSigmaChangeInFlight(ctx, cloudsigma.RegionClark, "i-1"); !errors.Is(err, change.ErrNotFound) {
		t.Errorf("a finished change still holds the instance: %v", err)
	}
	if err := st.CreateCloudSigmaChange(ctx, sampleChange("c5", "srv-1", "key-5", "i-1", at.Add(2*time.Minute))); err != nil {
		t.Errorf("a new change after the first finished: %v", err)
	}
	page, next, err := st.ListCloudSigmaChanges(ctx, "srv-1", 2, "")
	if err != nil || len(page) != 2 || page[0].ID != "c5" || page[1].ID != "c4" || next == "" {
		t.Fatalf("page = %d entries next=%q %v", len(page), next, err)
	}
	if page, next, err = st.ListCloudSigmaChanges(ctx, "srv-1", 2, next); err != nil || len(page) != 1 || page[0].ID != "c1" || next != "" {
		t.Fatalf("last page = %d entries next=%q %v", len(page), next, err)
	}
}

// Removing the binding must not hide a change that is still open.
func TestOpenCloudSigmaChangeSurvivesARemovedBinding(t *testing.T) {
	st, ctx := newChangeStore(t), context.Background()
	registry, err := cloudsigma.LoadRegistry("", cloudsigma.RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if svc, err := bootstrap.InitCloudSigmaChanges(ctx, st, registry); svc != nil || err != nil {
		t.Fatalf("nothing bound and nothing open: %v, %v", svc, err)
	}
	op := sampleChange("c1", "srv-1", "key-1", "i-1", time.Now().Add(-time.Minute))
	op.Phase = change.PhaseStart
	if err := st.CreateCloudSigmaChange(ctx, op); err != nil {
		t.Fatal(err)
	}
	svc, err := bootstrap.InitCloudSigmaChanges(ctx, st, registry)
	if svc == nil || err != nil {
		t.Fatalf("open change: %v, %v", svc, err)
	}
	svc.RunOnce(ctx)
	got, err := svc.Get(ctx, "srv-1", "c1")
	if err != nil || got.Status != change.StatusNeedsAttention || got.Code != change.CodeBindingChanged {
		t.Fatalf("change = %s/%s, %v", got.Status, got.Code, err)
	}
	if _, err := svc.Close(ctx, "srv-1", "c1", "admin@example.com"); err != nil {
		t.Fatalf("close: %v", err)
	}
}

type healthyWorld struct{ address string }

func (w healthyWorld) ResolveIPv4(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr(w.address)}, nil
}
func (healthyWorld) CheckTLS(context.Context, netip.AddrPort, string) error { return nil }
func (healthyWorld) CheckHTTPS(context.Context, string) error               { return nil }

// Several replicas over one real database submit and carry out the same change.
func TestCloudSigmaChangeEndToEndWithReplicas(t *testing.T) {
	st, ctx := newChangeStore(t), context.Background()
	sim := cloudsigmatest.NewSimulator()
	t.Cleanup(sim.Close)
	sim.Own("192.0.2.44", "7274", "active", "")
	resolver, err := cloudsigma.NewEnvCredentialResolver("clark-test")
	if err != nil {
		t.Fatal(err)
	}
	resolver.LookupEnv = func(string) (string, bool) { return "fictional", true }
	registry, err := cloudsigma.ParseRegistry(fmt.Appendf(nil, `bindings:
  - {server_id: srv-1, region: crk, instance_uuid: %s, credential_ref: clark-test, enabled: true, change: {enabled: true, ddns_hostname: tw1.example.com}}
`, sim.Fixture().ServerUUID), cloudsigma.RegistryOptions{Resolver: resolver, BaseURL: sim.APIBase, AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	replicas := make([]*change.Service, 4)
	for i := range replicas {
		replicas[i] = change.New(st, registry, healthyWorld{"192.0.2.44"},
			func(context.Context, string) (bool, error) { return false, nil }, nil, change.Config{Clock: clock})
	}

	ids := make([]string, len(replicas))
	var wg sync.WaitGroup
	for i, replica := range replicas {
		wg.Go(func() {
			op, _, err := replica.Submit(ctx, change.SubmitRequest{
				ServerID: "srv-1", Mode: change.ModeSwitchStatic, TargetIP: "192.0.2.44", ExpectedCurrentIP: "198.51.100.24",
				IdempotencyKey: "double-click-1", Acknowledgements: change.RequiredAcknowledgements, Actor: "admin@example.com",
			})
			if err != nil {
				t.Errorf("submit %d: %v", i, err)
			}
			ids[i] = op.ID
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("one click created several changes: %v", ids)
		}
	}
	for range 40 {
		for _, replica := range replicas {
			wg.Go(func() { replica.RunOnce(ctx) })
		}
		wg.Wait()
		mu.Lock()
		now = now.Add(5 * time.Second)
		mu.Unlock()
	}
	op, err := st.GetCloudSigmaChange(ctx, "srv-1", ids[0])
	if err != nil || op.Status != change.StatusSucceeded || op.ResultIP != "192.0.2.44" {
		t.Fatalf("op = %s/%s code=%s result=%s, %v", op.Status, op.Phase, op.Code, op.ResultIP, err)
	}
	want := []cloudsigmatest.WriteKind{cloudsigmatest.WriteShutdown, cloudsigmatest.WriteEdit, cloudsigmatest.WriteStart}
	if got := sim.Writes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests sent = %v, want %v", got, want)
	}
}

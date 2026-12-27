package certmanager

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/store"
)

func onlyOperation(t *testing.T, st *managedCertFakeStore) store.CertificateOperation {
	t.Helper()
	if len(st.ops) != 1 {
		t.Fatalf("got %d operations, want 1", len(st.ops))
	}
	for _, op := range st.ops {
		return op
	}
	return store.CertificateOperation{}
}

func TestManualOperationsRecordOriginAndAssignedServers(t *testing.T) {
	ctx := WithOperationOrigin(context.Background(), OperationOrigin{
		Actor: "ops@example.com", Source: OperationSourceAPI, Trigger: OperationTriggerManual,
	})
	for name, submit := range map[string]func(m *Manager, certID, activeID string) error{
		"issue": func(m *Manager, certID, _ string) error { _, err := m.SubmitIssueOperation(ctx, certID); return err },
		"renew": func(m *Manager, certID, _ string) error { _, err := m.SubmitRenewOperation(ctx, certID); return err },
		"revoke": func(m *Manager, certID, activeID string) error {
			_, err := m.SubmitRevokeVersion(ctx, certID, activeID, 0)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := newManagedCertFakeStore()
			certID, activeID := seedActiveCert(st, []string{"example.com"}, store.CertKeyTypeECP256)
			setFakeCert(st, certID, func(c *store.ManagedCertificate) { c.ServerIDs = []string{"srv_a", "srv_b"} })
			if err := submit(NewManager(st, nil), certID, activeID); err != nil {
				t.Fatal(err)
			}
			op := onlyOperation(t, st)
			if op.ManagedCertificateID != certID || op.Actor != "ops@example.com" || op.Source != "api" || op.Trigger != "manual" ||
				!slices.Equal(op.ServerIDs, []string{"srv_a", "srv_b"}) {
				t.Fatalf("operation = %+v", op)
			}
		})
	}
}

func TestAutomaticRenewalIsAttributedToTheSystem(t *testing.T) {
	st := newManagedCertFakeStore()
	certID, _ := seedActiveCert(st, []string{"example.com"}, store.CertKeyTypeECP256)
	setFakeCert(st, certID, func(c *store.ManagedCertificate) {
		c.AutoRenewEnabled = true
		c.ActiveVersion.NotBefore = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		c.ActiveVersion.NotAfter = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	})
	m := NewManager(st, nil)
	m.clock = fixedClock{t: time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)}
	NewReconciler(m).Reconcile(context.Background())

	op := onlyOperation(t, st)
	if op.Actor != "" || op.Source != "system" || op.Trigger != "automatic" {
		t.Fatalf("operation = %+v", op)
	}
	if op.ServerIDs == nil {
		t.Fatal("an unassigned certificate must record an empty server list, not a missing one")
	}
}

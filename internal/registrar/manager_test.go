package registrar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// porkbunMock is a scripted Porkbun API. Every request is recorded, and each
// endpoint's answer can be replaced per test, which is what lets the manager be
// driven through success, permission, readback and transport failure without
// touching a real domain.
type porkbunMock struct {
	t *testing.T

	mu sync.Mutex

	// credentials the mock accepts. A mismatch answers the real error codes.
	apiKey    string
	secretKey string

	domains     []map[string]any
	ns          map[string][]string
	nsWarn      map[string][]string
	pingScope   []string
	pingAccount string

	// failures keyed by operation name ("ping", "list_domains",
	// "get_nameservers", "update_nameservers"). A failure answers the given
	// status/code instead of the scripted success.
	failures map[string]mockFailure
	// applyMutations, when false, makes update_nameservers answer SUCCESS without
	// changing the scripted set. It models a registrar that accepted a write it
	// did not apply, which is what the readback mismatch path exists for.
	applyMutations bool
	// updateCalls counts writes so a test can prove a rejected plan never reached
	// the registrar.
	updateCalls int
	// reads counts get_nameservers calls.
	readCalls int
	// recorded bodies for assertions on what was submitted.
	lastUpdateBody []string
}

type mockFailure struct {
	status int
	code   string
}

func newPorkbunMock(t *testing.T, apiKey, secretKey string) *porkbunMock {
	t.Helper()
	return &porkbunMock{
		t:              t,
		apiKey:         apiKey,
		secretKey:      secretKey,
		ns:             map[string][]string{},
		nsWarn:         map[string][]string{},
		pingAccount:    "fishops-test",
		pingScope:      []string{"read", "domains"},
		failures:       map[string]mockFailure{},
		applyMutations: true,
	}
}

func (m *porkbunMock) setNameservers(domain string, ns ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ns[domain] = append([]string(nil), ns...)
}

func (m *porkbunMock) nameservers(domain string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.ns[domain]...)
}

func (m *porkbunMock) fail(op string, status int, code string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures[op] = mockFailure{status: status, code: code}
}

func (m *porkbunMock) clearFailure(op string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.failures, op)
}

func (m *porkbunMock) writes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateCalls
}

func (m *porkbunMock) reads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readCalls
}

func (m *porkbunMock) submitted() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.lastUpdateBody...)
}

func (m *porkbunMock) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		op := operationForPath(key)

		m.mu.Lock()
		keyHeader := r.Header.Get("X-API-Key")
		secretHeader := r.Header.Get("X-Secret-API-Key")
		failure, hasFailure := m.failures[op]
		m.mu.Unlock()

		if !hasFailure && (keyHeader != m.apiKey || secretHeader != m.secretKey) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"status":  "ERROR",
				"code":    "INVALID_API_KEYS_002",
				"message": "Invalid API key pair.",
			})
			return
		}
		if hasFailure {
			writeJSON(w, failure.status, map[string]any{
				"status":  "ERROR",
				"code":    failure.code,
				"message": "scripted failure",
			})
			return
		}

		switch {
		case op == "ping":
			writeJSON(w, http.StatusOK, map[string]any{
				"status":           "SUCCESS",
				"account":          m.pingAccount,
				"scopes":           m.pingScope,
				"credentialsValid": true,
			})
		case op == "list_domains":
			m.mu.Lock()
			domains := append([]map[string]any(nil), m.domains...)
			m.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "SUCCESS",
				"count":   len(domains),
				"domains": domains,
			})
		case op == "get_nameservers":
			domain := strings.TrimPrefix(key, "domain/getNs/")
			m.mu.Lock()
			ns, ok := m.ns[domain]
			warnings := m.nsWarn[domain]
			m.readCalls++
			m.mu.Unlock()
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{
					"status":  "ERROR",
					"code":    "DOMAIN_NOT_FOUND",
					"message": "domain not found",
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":   "SUCCESS",
				"ns":       ns,
				"warnings": warnings,
			})
		case op == "update_nameservers":
			domain := strings.TrimPrefix(key, "domain/updateNs/")
			var body struct {
				NS []string `json:"ns"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.mu.Lock()
			m.updateCalls++
			m.lastUpdateBody = append([]string(nil), body.NS...)
			if m.applyMutations {
				m.ns[domain] = append([]string(nil), body.NS...)
			}
			m.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"status": "SUCCESS"})
		default:
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "ERROR", "code": "INVALID_PATH", "message": "unknown path"})
		}
	})
}

func operationForPath(key string) string {
	switch {
	case key == "ping":
		return "ping"
	case key == "domain/listAll":
		return "list_domains"
	case strings.HasPrefix(key, "domain/getNs/"):
		return "get_nameservers"
	case strings.HasPrefix(key, "domain/updateNs/"):
		return "update_nameservers"
	default:
		return "unknown"
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// newTestManager builds a manager over the fake store and a client pointed at the
// mock server, with a fixed clock so confirmation expiry is deterministic.
func newTestManager(t *testing.T, mock *porkbunMock) (*Manager, *fakeStore, *fixedClock) {
	t.Helper()
	server := httptest.NewServer(mock.handler())
	t.Cleanup(server.Close)
	st := newFakeStore()
	client := NewPorkbunClient(server.Client(), WithPorkbunBaseURL(server.URL))
	mgr := NewManager(st, client)
	clock := &fixedClock{now: time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)}
	mgr.SetClock(clock)
	return mgr, st, clock
}

type fixedClock struct {
	now time.Time
}

func (c *fixedClock) Now() time.Time { return c.now }

func (c *fixedClock) advance(d time.Duration) { c.now = c.now.Add(d) }

// seededAccount creates an account through the manager so the stored secret is
// the one the mock accepts.
func seededAccount(t *testing.T, mgr *Manager) PublicAccount {
	t.Helper()
	account, _, err := mgr.CreateAccount(context.Background(), AccountInput{
		Name:         "prod-porkbun",
		APIKey:       "pk1_test",
		SecretAPIKey: "sk1_test",
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	return account
}

func TestCreateAccountVerifiesCredentialsBeforePersisting(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, st, _ := newTestManager(t, mock)

	account := seededAccount(t, mgr)
	if !account.APIKeyConfigured || !account.SecretAPIKeyConfigured {
		t.Fatalf("account should report both credentials configured: %+v", account)
	}
	if !account.NameserverManagementReady {
		t.Fatalf("read+domains scopes should mark the account ready: %+v", account)
	}
	if account.AccountLabel != "fishops-test" {
		t.Fatalf("account label = %q, want the registrar-reported account", account.AccountLabel)
	}
	// The secret is stored and never exposed by the public view.
	stored, err := st.GetRegistrarAccount(context.Background(), account.ID)
	if err != nil {
		t.Fatalf("get stored account: %v", err)
	}
	if stored.SecretAPIKey != "sk1_test" {
		t.Fatalf("stored secret = %q", stored.SecretAPIKey)
	}
	payload, err := json.Marshal(account)
	if err != nil {
		t.Fatalf("marshal public account: %v", err)
	}
	if strings.Contains(string(payload), "sk1_test") || strings.Contains(string(payload), "pk1_test") {
		t.Fatalf("public account leaked a credential: %s", payload)
	}
}

func TestCreateAccountRejectsBadCredentialsAndStoresNothing(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, st, _ := newTestManager(t, mock)

	_, _, err := mgr.CreateAccount(context.Background(), AccountInput{
		Name:         "wrong",
		APIKey:       "pk1_test",
		SecretAPIKey: "sk1_wrong",
	})
	if err == nil {
		t.Fatal("expected a verification failure")
	}
	remote, ok := AsRemote(err)
	if !ok || remote.Kind != FailureAuthentication {
		t.Fatalf("error = %v, want an authentication failure", err)
	}
	accounts, _, listErr := st.ListRegistrarAccounts(context.Background(), 50, "")
	if listErr != nil {
		t.Fatalf("list accounts: %v", listErr)
	}
	if len(accounts) != 0 {
		t.Fatalf("a failed verification must store nothing, found %d", len(accounts))
	}
	// The rejected secret must not be echoed anywhere in the error.
	if strings.Contains(err.Error(), "sk1_wrong") {
		t.Fatalf("error leaked the secret: %v", err)
	}
}

func TestCreateAccountWarnsWhenScopesCannotChangeNameservers(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mock.pingScope = []string{"read"}
	mgr, _, _ := newTestManager(t, mock)

	account, warnings, err := mgr.CreateAccount(context.Background(), AccountInput{
		Name:         "readonly",
		APIKey:       "pk1_test",
		SecretAPIKey: "sk1_test",
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	if account.NameserverManagementReady {
		t.Fatal("a read-only key cannot change nameservers")
	}
	if len(warnings) == 0 {
		t.Fatal("expected a scope warning")
	}
}

func TestRotateCredentialsKeepsOldPairWhenVerificationFails(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, st, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)

	_, _, err := mgr.UpdateAccount(context.Background(), account.ID, AccountInput{
		Name:         account.Name,
		APIKey:       "pk1_test",
		SecretAPIKey: "sk1_bad",
	})
	if err == nil {
		t.Fatal("expected rotation to fail")
	}
	stored, getErr := st.GetRegistrarAccount(context.Background(), account.ID)
	if getErr != nil {
		t.Fatalf("get stored account: %v", getErr)
	}
	if stored.SecretAPIKey != "sk1_test" {
		t.Fatalf("a failed rotation must keep the old secret, got %q", stored.SecretAPIKey)
	}
}

func TestUpdateAccountNameOnlyKeepsCredentialsAndDoesNotVerify(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, st, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	// Once the registrar is unreachable, a name-only edit must still succeed: it
	// does not touch credentials, so it needs no call.
	mock.fail("ping", http.StatusBadGateway, "UPSTREAM")

	updated, warnings, err := mgr.UpdateAccount(context.Background(), account.ID, AccountInput{Name: "renamed"})
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if updated.Name != "renamed" {
		t.Fatalf("name = %q", updated.Name)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	stored, _ := st.GetRegistrarAccount(context.Background(), account.ID)
	if stored.SecretAPIKey != "sk1_test" || stored.APIKey != "pk1_test" {
		t.Fatalf("credentials changed by a rename: %+v", stored)
	}
}

func TestListDomainsFiltersBySubstring(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mock.domains = []map[string]any{
		{"domain": "alpha.com", "status": "ACTIVE", "tld": "com", "expireDate": "2027-01-15 10:00:00", "autoRenew": 1, "apiAccess": 1},
		{"domain": "beta.net", "status": "ACTIVE", "tld": "net", "expireDate": "2027-03-01 10:00:00", "autoRenew": 0, "apiAccess": 0},
	}
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)

	all, total, err := mgr.ListDomains(context.Background(), account.ID, "")
	if err != nil {
		t.Fatalf("list domains: %v", err)
	}
	if len(all) != 2 || total != 2 {
		t.Fatalf("domains = %d total = %d, want 2 and 2", len(all), total)
	}
	if all[1].APIAccess {
		t.Fatal("api_access should follow the registrar flag")
	}
	if all[0].ExpireAt == nil {
		t.Fatal("expiry should be parsed")
	}

	filtered, filteredTotal, err := mgr.ListDomains(context.Background(), account.ID, "ALPHA")
	if err != nil {
		t.Fatalf("filtered list: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Domain != "alpha.com" {
		t.Fatalf("filtered = %+v", filtered)
	}
	// The count stays the account's unfiltered size, which is what "1 / 2" needs.
	if filteredTotal != 2 {
		t.Fatalf("filtered total = %d, want the unfiltered count 2", filteredTotal)
	}
}

func TestGetNameserversRejectsTraversalAndInvalidDomains(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.example.com", "ns2.example.com")

	for _, domain := range []string{"../../ping", "example.com/../x", "http://example.com", "user@example.com", "example.com?x=1", "com", ""} {
		if _, err := mgr.GetNameservers(context.Background(), account.ID, domain); err == nil {
			t.Fatalf("domain %q should be rejected", domain)
		}
	}
	if mock.reads() != 0 {
		t.Fatalf("an invalid domain must not reach the registrar, saw %d reads", mock.reads())
	}

	state, err := mgr.GetNameservers(context.Background(), account.ID, "Example.COM.")
	if err != nil {
		t.Fatalf("get nameservers: %v", err)
	}
	if state.Domain != "example.com" {
		t.Fatalf("domain = %q, want the normalized form", state.Domain)
	}
	if len(state.Nameservers) != 2 {
		t.Fatalf("nameservers = %v", state.Nameservers)
	}
}

func TestPrepareStoresPlanWithoutWritingAndApplyVerifiesReadback(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com", "NS3.NEW.COM."}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if mock.writes() != 0 {
		t.Fatalf("prepare must not write, saw %d writes", mock.writes())
	}
	if plan.ConfirmationID == "" {
		t.Fatal("prepare must return a confirmation id")
	}
	if len(plan.Added) != 3 || len(plan.Removed) != 2 {
		t.Fatalf("diff added=%v removed=%v", plan.Added, plan.Removed)
	}
	if plan.NoChange {
		t.Fatal("a real change must not be reported as no-change")
	}
	if plan.DesiredNameservers[0] != "ns1.new.com" || plan.DesiredNameservers[2] != "ns3.new.com" {
		t.Fatalf("desired set should be normalized and sorted: %v", plan.DesiredNameservers)
	}

	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if result.Outcome != OutcomeApplied || !result.Verified {
		t.Fatalf("outcome = %q verified=%v", result.Outcome, result.Verified)
	}
	if got := mock.submitted(); len(got) != 3 {
		t.Fatalf("submitted = %v", got)
	}
	if got := mock.nameservers("example.com"); len(got) != 3 {
		t.Fatalf("registry set = %v", got)
	}
	if result.AppliedAt.IsZero() {
		t.Fatal("applied_at should be set")
	}
}

func TestApplyRefusesReplayExpiryAndForeignConfirmation(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, clock := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	// Another admin cannot apply someone else's plan.
	if _, err := mgr.Apply(context.Background(), plan.ConfirmationID, "other@example.test"); err == nil {
		t.Fatal("a foreign confirmation should be refused")
	}
	if mock.writes() != 0 {
		t.Fatalf("a refused confirmation must not write, saw %d", mock.writes())
	}

	// An expired plan cannot be applied.
	clock.advance(ConfirmationTTL + time.Minute)
	if _, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test"); err == nil {
		t.Fatal("an expired confirmation should be refused")
	}
	if mock.writes() != 0 {
		t.Fatalf("an expired confirmation must not write, saw %d", mock.writes())
	}

	// A fresh plan applies once and cannot be replayed.
	fresh, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare again: %v", err)
	}
	if _, err := mgr.Apply(context.Background(), fresh.ConfirmationID, "admin@example.test"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	writesAfterFirst := mock.writes()
	if _, err := mgr.Apply(context.Background(), fresh.ConfirmationID, "admin@example.test"); err == nil {
		t.Fatal("a used confirmation should be refused")
	}
	if mock.writes() != writesAfterFirst {
		t.Fatalf("a replayed confirmation wrote again: %d -> %d", writesAfterFirst, mock.writes())
	}
}

func TestCancelPreventsWriteAndNeverTouchesRegistrar(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	cancelled, err := mgr.Cancel(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if !cancelled {
		t.Fatal("cancel should report success for a live plan")
	}
	if _, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test"); err == nil {
		t.Fatal("a cancelled plan must not apply")
	}
	if mock.writes() != 0 {
		t.Fatalf("cancelling must not write, saw %d", mock.writes())
	}
	// A second cancel is a no-op, not an error: the operator's intent already holds.
	again, err := mgr.Cancel(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("second cancel: %v", err)
	}
	if again {
		t.Fatal("cancelling an already cancelled plan should report false")
	}
}

func TestPrepareNoChangeIsRefusedAtApply(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.keep.com", "ns2.keep.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns2.keep.com", "ns1.keep.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if !plan.NoChange {
		t.Fatal("an identical set (different order) is a no-change plan")
	}
	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if result.Outcome != OutcomeNoChange {
		t.Fatalf("outcome = %q, want no_change", result.Outcome)
	}
	if mock.writes() != 0 {
		t.Fatalf("a no-change plan must not write, saw %d", mock.writes())
	}
}

func TestApplyReportsReadbackMismatchInsteadOfSuccess(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")
	// The registrar accepts the call but keeps serving the old set.
	mock.applyMutations = false

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if result.Outcome != OutcomeAppliedReadbackMismatch {
		t.Fatalf("outcome = %q, want applied_readback_mismatch", result.Outcome)
	}
	if result.Verified {
		t.Fatal("a mismatch is not verified")
	}
	if result.FailureKind != FailureUpstream || result.FailureMessage == "" {
		t.Fatalf("mismatch should carry an explanation: %+v", result)
	}
	if len(result.Readback) != 2 || result.Readback[0] != "ns1.old.com" {
		t.Fatalf("readback = %v", result.Readback)
	}
}

func TestApplyReportsReadbackFailureWhenTheReadAfterWriteFails(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	// From here every nameserver read fails: the write is applied, then the
	// verification cannot run.
	mock.fail("get_nameservers", http.StatusBadGateway, "UPSTREAM")

	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply should report an outcome, not an error: %v", err)
	}
	if result.Outcome != OutcomeReadbackFailed {
		t.Fatalf("outcome = %q, want readback_failed", result.Outcome)
	}
	if result.Verified {
		t.Fatal("a failed readback is not verified")
	}
	if !strings.Contains(result.FailureMessage, "回读") {
		t.Fatalf("failure message should name the readback: %q", result.FailureMessage)
	}
	if mock.writes() != 1 {
		t.Fatalf("writes = %d, want exactly one", mock.writes())
	}
}

func TestApplyPermissionFailureKeepsRegistryAndExplainsWhy(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	mock.fail("update_nameservers", http.StatusForbidden, "INSUFFICIENT_SCOPE")

	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply should report an outcome: %v", err)
	}
	if result.Outcome != OutcomeApplyFailed {
		t.Fatalf("outcome = %q, want apply_failed", result.Outcome)
	}
	if result.FailureKind != FailurePermission {
		t.Fatalf("failure kind = %q, want permission", result.FailureKind)
	}
	if got := mock.nameservers("example.com"); got[0] != "ns1.old.com" {
		t.Fatalf("registry changed despite a rejected write: %v", got)
	}
	// A rejected write changed nothing, so the reviewed plan stays usable.
	mock.clearFailure("update_nameservers")
	retry, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if retry.Outcome != OutcomeApplied {
		t.Fatalf("retry outcome = %q", retry.Outcome)
	}
}

func TestPrepareFailsCleanlyWhenTheRegistrarCannotBeRead(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")
	mock.fail("get_nameservers", http.StatusUnauthorized, "INVALID_API_KEYS_001")

	_, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err == nil {
		t.Fatal("prepare should fail when the current set cannot be read")
	}
	remote, ok := AsRemote(err)
	if !ok || remote.Kind != FailureAuthentication {
		t.Fatalf("error = %v, want an authentication failure", err)
	}
	if mock.writes() != 0 {
		t.Fatalf("no write may happen when prepare fails, saw %d", mock.writes())
	}
}

func TestPrepareRejectsInvalidNameserverSets(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	cases := []struct {
		name string
		ns   []string
	}{
		{"too few", []string{"ns1.new.com"}},
		{"duplicate", []string{"ns1.new.com", "NS1.new.com"}},
		{"ip literal", []string{"192.0.2.1", "ns2.new.com"}},
		{"scheme", []string{"http://ns1.new.com", "ns2.new.com"}},
		{"path", []string{"ns1.new.com/evil", "ns2.new.com"}},
		{"single label", []string{"ns1", "ns2.new.com"}},
		{"too many", []string{
			"ns1.new.com", "ns2.new.com", "ns3.new.com", "ns4.new.com", "ns5.new.com",
			"ns6.new.com", "ns7.new.com", "ns8.new.com", "ns9.new.com", "ns10.new.com",
			"ns11.new.com", "ns12.new.com", "ns13.new.com",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := mgr.Prepare(context.Background(), account.ID, "example.com", tc.ns, "admin@example.test"); err == nil {
				t.Fatalf("set %v should be rejected", tc.ns)
			}
		})
	}
	if mock.reads() != 0 {
		t.Fatalf("an invalid set must be refused before reading the registry, saw %d reads", mock.reads())
	}
}

func TestApplyReportsAppliedWhenAnErrorResponseFollowedALandedWrite(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	// The registrar answers 502 but the registry already holds the new set, which
	// is what a timeout after a committed write looks like.
	mock.setNameservers("example.com", "ns1.new.com", "ns2.new.com")
	mock.fail("update_nameservers", http.StatusBadGateway, "UPSTREAM")

	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if result.Outcome != OutcomeApplied || !result.Verified {
		t.Fatalf("outcome = %q verified=%v, want applied+verified", result.Outcome, result.Verified)
	}
	if result.FailureMessage != "" {
		t.Fatalf("a verified write should clear the failure: %q", result.FailureMessage)
	}
}

func TestManagerNeverLogsOrReturnsCredentials(t *testing.T) {
	mock := newPorkbunMock(t, "pk1_test", "sk1_test")
	mgr, _, _ := newTestManager(t, mock)
	account := seededAccount(t, mgr)
	mock.setNameservers("example.com", "ns1.old.com", "ns2.old.com")
	mock.fail("update_nameservers", http.StatusForbidden, "INSUFFICIENT_SCOPE")

	plan, err := mgr.Prepare(context.Background(), account.ID, "example.com",
		[]string{"ns1.new.com", "ns2.new.com"}, "admin@example.test")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	result, err := mgr.Apply(context.Background(), plan.ConfirmationID, "admin@example.test")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	rendered := fmt.Sprintf("%+v %v %v", result, result, err)
	for _, secret := range []string{"pk1_test", "sk1_test"} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("result leaked %q: %s", secret, rendered)
		}
	}
}

package connectapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/orvice/FishOps/internal/registrar"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
	"github.com/orvice/FishOps/pkg/proto/neoline/v1/neolinev1connect"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// registrarTestStore is a store.Store stub carrying the registrar contract. The
// embedded interface leaves everything else unimplemented, which proves a
// registrar request never reached another collection.
type registrarTestStore struct {
	store.Store

	mu            sync.Mutex
	sessions      map[string]store.Session
	accounts      map[string]store.RegistrarAccount
	order         []string
	confirmations map[string]store.RegistrarNameserverConfirmation
	audits        []store.AuditLog
	seq           int
}

func newRegistrarTestStore() *registrarTestStore {
	return &registrarTestStore{
		sessions:      map[string]store.Session{},
		accounts:      map[string]store.RegistrarAccount{},
		confirmations: map[string]store.RegistrarNameserverConfirmation{},
	}
}

func (s *registrarTestStore) GetSession(_ context.Context, token string) (store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[token]
	if !ok {
		return store.Session{}, mongo.ErrNoDocuments
	}
	return session, nil
}

func (s *registrarTestStore) SaveAuditLog(_ context.Context, entry store.AuditLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audits = append(s.audits, entry)
	return nil
}

func (s *registrarTestStore) ListRegistrarAccounts(context.Context, int64, string) ([]store.RegistrarAccount, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.RegistrarAccount, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.accounts[id])
	}
	return out, "", nil
}

func (s *registrarTestStore) CreateRegistrarAccount(_ context.Context, account store.RegistrarAccount) (store.RegistrarAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	account.ID = "reg_test_" + itoaTest(s.seq)
	now := time.Now().UTC()
	account.CreatedAt = now
	account.UpdatedAt = now
	s.accounts[account.ID] = account
	s.order = append(s.order, account.ID)
	return account, nil
}

func (s *registrarTestStore) GetRegistrarAccount(_ context.Context, id string) (store.RegistrarAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	account, ok := s.accounts[id]
	if !ok {
		return store.RegistrarAccount{}, mongo.ErrNoDocuments
	}
	return account, nil
}

func (s *registrarTestStore) UpdateRegistrarAccount(_ context.Context, id string, account store.RegistrarAccount) (store.RegistrarAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.accounts[id]
	if !ok {
		return store.RegistrarAccount{}, mongo.ErrNoDocuments
	}
	account.ID = id
	account.CreatedAt = existing.CreatedAt
	s.accounts[id] = account
	return account, nil
}

func (s *registrarTestStore) DeleteRegistrarAccount(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.accounts[id]; !ok {
		return mongo.ErrNoDocuments
	}
	delete(s.accounts, id)
	return nil
}

func (s *registrarTestStore) CreateRegistrarNameserverConfirmation(_ context.Context, c store.RegistrarNameserverConfirmation) (store.RegistrarNameserverConfirmation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	c.ID = "rns_test_" + itoaTest(s.seq)
	s.confirmations[c.ID] = c
	return c, nil
}

func (s *registrarTestStore) GetRegistrarNameserverConfirmation(_ context.Context, id string) (store.RegistrarNameserverConfirmation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.confirmations[id]
	if !ok {
		return store.RegistrarNameserverConfirmation{}, mongo.ErrNoDocuments
	}
	return c, nil
}

func (s *registrarTestStore) ConsumeRegistrarNameserverConfirmation(_ context.Context, id, confirmedBy string, now time.Time) (store.RegistrarNameserverConfirmation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.confirmations[id]
	if !ok || c.ConfirmedBy != confirmedBy || c.ConsumedAt != nil || c.CancelledAt != nil || !now.Before(c.ExpiresAt) {
		return store.RegistrarNameserverConfirmation{}, store.ErrRegistrarConfirmationInvalid
	}
	at := now
	c.ConsumedAt = &at
	s.confirmations[id] = c
	return c, nil
}

func (s *registrarTestStore) ReleaseRegistrarNameserverConfirmation(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.confirmations[id]
	if !ok || c.CancelledAt != nil {
		return nil
	}
	c.ConsumedAt = nil
	s.confirmations[id] = c
	return nil
}

func (s *registrarTestStore) CancelRegistrarNameserverConfirmation(_ context.Context, id string, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.confirmations[id]
	if !ok || c.ConsumedAt != nil || c.CancelledAt != nil || !now.Before(c.ExpiresAt) {
		return false, nil
	}
	at := now
	c.CancelledAt = &at
	s.confirmations[id] = c
	return true, nil
}

func (s *registrarTestStore) addSession(token, email, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[token] = store.Session{
		Token:     token,
		UserID:    "user-" + email,
		Email:     email,
		Role:      role,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
}

func (s *registrarTestStore) auditEntries() []store.AuditLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.AuditLog(nil), s.audits...)
}

func itoaTest(v int) string {
	if v == 0 {
		return "0"
	}
	var digits []byte
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	return string(digits)
}

// registrarFakeAPI is the registrar API stub the Connect tests drive. It records
// writes so a test can prove a rejected plan never reached the registrar.
type registrarFakeAPI struct {
	mu       sync.Mutex
	ns       map[string][]string
	writes   int
	lastSet  []string
	failRead bool
}

func newRegistrarFakeAPI() *registrarFakeAPI {
	return &registrarFakeAPI{ns: map[string][]string{}}
}

func (f *registrarFakeAPI) Ping(context.Context, registrar.Credentials) (registrar.PingResult, error) {
	return registrar.PingResult{Account: "fishops-test", Scopes: []string{"read", "domains"}}, nil
}

func (f *registrarFakeAPI) ListDomains(context.Context, registrar.Credentials) ([]registrar.RemoteDomain, error) {
	expire := time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)
	return []registrar.RemoteDomain{
		{Domain: "alpha.com", Status: "ACTIVE", TLD: "com", ExpireAt: &expire, AutoRenew: true, APIAccess: true},
		{Domain: "beta.net", Status: "ACTIVE", TLD: "net", APIAccess: false},
	}, nil
}

func (f *registrarFakeAPI) GetNameservers(_ context.Context, _ registrar.Credentials, domain string) (registrar.NameserverRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRead {
		return registrar.NameserverRead{}, &registrar.RemoteError{Kind: registrar.FailureNetwork, Op: "get_nameservers"}
	}
	ns, ok := f.ns[domain]
	if !ok {
		return registrar.NameserverRead{}, &registrar.RemoteError{Kind: registrar.FailureNotFound, Op: "get_nameservers"}
	}
	return registrar.NameserverRead{Nameservers: append([]string(nil), ns...)}, nil
}

func (f *registrarFakeAPI) UpdateNameservers(_ context.Context, _ registrar.Credentials, domain string, nameservers []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	f.lastSet = append([]string(nil), nameservers...)
	f.ns[domain] = append([]string(nil), nameservers...)
	return nil, nil
}

func (f *registrarFakeAPI) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *registrarFakeAPI) setReadFailure(fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failRead = fail
}

func registrarRouter(t *testing.T, st *registrarTestStore) (*gin.Engine, *registrarFakeAPI) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	api := newRegistrarFakeAPI()
	api.ns["alpha.com"] = []string{"ns1.old.com", "ns2.old.com"}
	mgr := registrar.NewManager(st, api)
	mgr.SetLogger(slog.New(slog.DiscardHandler))

	r := gin.New()
	Register(r, st, nil, nil, nil, nil, WithRegistrar(mgr))
	return r, api
}

func TestRegistrarProceduresRequireAnAdminSession(t *testing.T) {
	st := newRegistrarTestStore()
	st.addSession("viewer-token", "viewer@example.test", store.RoleIPRotationViewer)
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r, _ := registrarRouter(t, st)

	procedures := []string{
		neolinev1connect.RegistrarServiceListRegistrarAccountsProcedure,
		neolinev1connect.RegistrarServiceListRegistrarDomainsProcedure,
		neolinev1connect.RegistrarServiceGetRegistrarDomainNameserversProcedure,
		neolinev1connect.RegistrarServicePrepareRegistrarNameserverChangeProcedure,
		neolinev1connect.RegistrarServiceApplyRegistrarNameserverChangeProcedure,
		neolinev1connect.RegistrarServiceCancelRegistrarNameserverChangeProcedure,
		neolinev1connect.RegistrarServiceCreateRegistrarAccountProcedure,
		neolinev1connect.RegistrarServiceUpdateRegistrarAccountProcedure,
		neolinev1connect.RegistrarServiceDeleteRegistrarAccountProcedure,
	}

	for _, procedure := range procedures {
		if w := connectPost(t, r, procedure, map[string]any{}, ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session: got %d, want 401", procedure, w.Code)
		}
		if w := connectPost(t, r, procedure, map[string]any{}, "Bearer viewer-token"); w.Code != http.StatusForbidden {
			t.Fatalf("%s as a viewer: got %d, want 403", procedure, w.Code)
		}
	}

	if w := connectPost(t, r, neolinev1connect.RegistrarServiceListRegistrarAccountsProcedure, map[string]any{}, "Bearer admin-token"); w.Code != http.StatusOK {
		t.Fatalf("admin list accounts: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
}

func TestRegistrarServiceIsMountedAndAdminGated(t *testing.T) {
	for _, procedure := range []string{
		"/neoline.v1.RegistrarService/ListRegistrarAccounts",
		"/neoline.v1.RegistrarService/ApplyRegistrarNameserverChange",
	} {
		if !requiresAdmin(procedure) {
			t.Fatalf("%s must be admin-only", procedure)
		}
	}
}

func TestRegistrarProceduresFailClosedWithoutAWiredManager(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := newRegistrarTestStore()
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r := gin.New()
	// No WithRegistrar: the surface must answer failed_precondition rather than an
	// empty account list that would read as "configured, no accounts".
	Register(r, st, nil, nil, nil, nil)

	w := connectPost(t, r, neolinev1connect.RegistrarServiceListRegistrarAccountsProcedure, map[string]any{}, "Bearer admin-token")
	// The Connect protocol answers failed_precondition with HTTP 400; the code in
	// the body is what a client branches on, so assert that rather than the status.
	if got := connectErrorCode(w.Body.Bytes()); got != "failed_precondition" {
		t.Fatalf("unwired registrar: code %q, want failed_precondition (%s)", got, w.Body.String())
	}
}

func TestRegistrarAccountLifecycleNeverEchoesCredentials(t *testing.T) {
	st := newRegistrarTestStore()
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r, _ := registrarRouter(t, st)

	createBody := map[string]any{
		"account":      map[string]any{"name": "prod", "provider": "porkbun"},
		"apiKey":       "pk1_secret_public",
		"secretApiKey": "sk1_secret_private",
	}
	w := connectPost(t, r, neolinev1connect.RegistrarServiceCreateRegistrarAccountProcedure, createBody, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("create account: got %d (%s)", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, secret := range []string{"pk1_secret_public", "sk1_secret_private"} {
		if strings.Contains(body, secret) {
			t.Fatalf("create response leaked %q: %s", secret, body)
		}
	}
	var created struct {
		Account struct {
			ID               string `json:"id"`
			Name             string `json:"name"`
			APIKeyConfigured bool   `json:"apiKeyConfigured"`
			SecretConfigured bool   `json:"secretApiKeyConfigured"`
			Ready            bool   `json:"nameserverManagementReady"`
		} `json:"account"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Account.ID == "" || !created.Account.APIKeyConfigured || !created.Account.SecretConfigured {
		t.Fatalf("create response missing state: %s", body)
	}

	// Reading the account back must not expose the secret either.
	w = connectPost(t, r, neolinev1connect.RegistrarServiceGetRegistrarAccountProcedure,
		map[string]any{"registrarAccountId": created.Account.ID}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("get account: got %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "sk1_secret_private") {
		t.Fatalf("get response leaked the secret: %s", w.Body.String())
	}

	// The audit row records the rotation but never a credential value.
	for _, entry := range st.auditEntries() {
		rendered, _ := json.Marshal(entry)
		if strings.Contains(string(rendered), "sk1_secret_private") || strings.Contains(string(rendered), "pk1_secret_public") {
			t.Fatalf("audit row leaked a credential: %s", rendered)
		}
	}
}

func TestRegistrarPrepareApplyFlowReportsOutcomeAndVerifies(t *testing.T) {
	st := newRegistrarTestStore()
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r, api := registrarRouter(t, st)

	w := connectPost(t, r, neolinev1connect.RegistrarServiceCreateRegistrarAccountProcedure, map[string]any{
		"account":      map[string]any{"name": "prod", "provider": "porkbun"},
		"apiKey":       "pk1",
		"secretApiKey": "sk1",
	}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d", w.Code)
	}
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	// Domains list.
	w = connectPost(t, r, neolinev1connect.RegistrarServiceListRegistrarDomainsProcedure,
		map[string]any{"registrarAccountId": created.Account.ID, "pageSize": 1}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("list domains: %d (%s)", w.Code, w.Body.String())
	}
	var domains struct {
		Domains       []map[string]any `json:"domains"`
		NextPageToken string           `json:"nextPageToken"`
		Total         int              `json:"total"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &domains)
	if domains.Total != 2 || len(domains.Domains) != 1 || domains.NextPageToken == "" {
		t.Fatalf("paged domain list = %s", w.Body.String())
	}

	// Read nameservers.
	w = connectPost(t, r, neolinev1connect.RegistrarServiceGetRegistrarDomainNameserversProcedure,
		map[string]any{"registrarAccountId": created.Account.ID, "domain": "alpha.com"}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("get nameservers: %d (%s)", w.Code, w.Body.String())
	}

	// Prepare: nothing written yet.
	w = connectPost(t, r, neolinev1connect.RegistrarServicePrepareRegistrarNameserverChangeProcedure, map[string]any{
		"registrarAccountId": created.Account.ID,
		"domain":             "alpha.com",
		"nameservers":        []string{"ns1.new.com", "ns2.new.com"},
	}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("prepare: %d (%s)", w.Code, w.Body.String())
	}
	var prepared struct {
		Plan struct {
			ConfirmationID string   `json:"confirmationId"`
			Added          []string `json:"added"`
			Removed        []string `json:"removed"`
			NoChange       bool     `json:"noChange"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &prepared)
	if prepared.Plan.ConfirmationID == "" || len(prepared.Plan.Added) != 2 || len(prepared.Plan.Removed) != 2 {
		t.Fatalf("plan = %s", w.Body.String())
	}
	if api.writeCount() != 0 {
		t.Fatalf("prepare wrote to the registrar %d times", api.writeCount())
	}

	// Apply: exactly one write, verified readback.
	w = connectPost(t, r, neolinev1connect.RegistrarServiceApplyRegistrarNameserverChangeProcedure,
		map[string]any{"confirmationId": prepared.Plan.ConfirmationID}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("apply: %d (%s)", w.Code, w.Body.String())
	}
	var applied struct {
		Outcome   string   `json:"outcome"`
		Verified  bool     `json:"verified"`
		Readback  []string `json:"readbackNameservers"`
		Submitted []string `json:"submittedNameservers"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &applied)
	if applied.Outcome != "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED" || !applied.Verified {
		t.Fatalf("apply result = %s", w.Body.String())
	}
	if len(applied.Readback) != 2 || len(applied.Submitted) != 2 {
		t.Fatalf("apply result missing sets: %s", w.Body.String())
	}
	if api.writeCount() != 1 {
		t.Fatalf("writes = %d, want 1", api.writeCount())
	}

	// The audit trail carries the domain and the outcome, not the nameserver lists.
	var sawApplyAudit bool
	for _, entry := range st.auditEntries() {
		if entry.Action == "execute" && entry.ResourceType == "registrar" {
			sawApplyAudit = true
			if entry.Metadata["domain"] != "alpha.com" || entry.Metadata["outcome"] == "" {
				t.Fatalf("apply audit metadata = %v", entry.Metadata)
			}
		}
	}
	if !sawApplyAudit {
		t.Fatal("applying a nameserver change must leave an audit row")
	}
}

func TestRegistrarCancelWritesNothing(t *testing.T) {
	st := newRegistrarTestStore()
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r, api := registrarRouter(t, st)

	w := connectPost(t, r, neolinev1connect.RegistrarServiceCreateRegistrarAccountProcedure, map[string]any{
		"account":      map[string]any{"name": "prod", "provider": "porkbun"},
		"apiKey":       "pk1",
		"secretApiKey": "sk1",
	}, "Bearer admin-token")
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	w = connectPost(t, r, neolinev1connect.RegistrarServicePrepareRegistrarNameserverChangeProcedure, map[string]any{
		"registrarAccountId": created.Account.ID,
		"domain":             "alpha.com",
		"nameservers":        []string{"ns1.new.com", "ns2.new.com"},
	}, "Bearer admin-token")
	var prepared struct {
		Plan struct {
			ConfirmationID string `json:"confirmationId"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &prepared)

	w = connectPost(t, r, neolinev1connect.RegistrarServiceCancelRegistrarNameserverChangeProcedure,
		map[string]any{"confirmationId": prepared.Plan.ConfirmationID}, "Bearer admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("cancel: %d (%s)", w.Code, w.Body.String())
	}
	var cancelled struct {
		Cancelled bool `json:"cancelled"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &cancelled)
	if !cancelled.Cancelled {
		t.Fatalf("cancel response = %s", w.Body.String())
	}

	w = connectPost(t, r, neolinev1connect.RegistrarServiceApplyRegistrarNameserverChangeProcedure,
		map[string]any{"confirmationId": prepared.Plan.ConfirmationID}, "Bearer admin-token")
	if got := connectErrorCode(w.Body.Bytes()); got != "failed_precondition" {
		t.Fatalf("apply after cancel: code %q, want failed_precondition (%s)", got, w.Body.String())
	}
	if api.writeCount() != 0 {
		t.Fatalf("cancelling wrote to the registrar %d times", api.writeCount())
	}
}

func TestRegistrarInvalidInputIsRejectedBeforeTheRegistrar(t *testing.T) {
	st := newRegistrarTestStore()
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r, api := registrarRouter(t, st)

	w := connectPost(t, r, neolinev1connect.RegistrarServiceCreateRegistrarAccountProcedure, map[string]any{
		"account":      map[string]any{"name": "prod", "provider": "porkbun"},
		"apiKey":       "pk1",
		"secretApiKey": "sk1",
	}, "Bearer admin-token")
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	cases := []struct {
		name string
		body map[string]any
	}{
		{"single nameserver", map[string]any{
			"registrarAccountId": created.Account.ID, "domain": "alpha.com",
			"nameservers": []string{"ns1.new.com"},
		}},
		{"invalid hostname", map[string]any{
			"registrarAccountId": created.Account.ID, "domain": "alpha.com",
			"nameservers": []string{"ns1.new.com", "http://ns2.new.com"},
		}},
		{"path traversal domain", map[string]any{
			"registrarAccountId": created.Account.ID, "domain": "../../ping",
			"nameservers": []string{"ns1.new.com", "ns2.new.com"},
		}},
	}
	for _, tc := range cases {
		w := connectPost(t, r, neolinev1connect.RegistrarServicePrepareRegistrarNameserverChangeProcedure, tc.body, "Bearer admin-token")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d, want 400 (%s)", tc.name, w.Code, w.Body.String())
		}
	}
	if api.writeCount() != 0 {
		t.Fatalf("invalid input wrote to the registrar %d times", api.writeCount())
	}

	// A missing account id is a client error, not a server fault.
	w = connectPost(t, r, neolinev1connect.RegistrarServiceListRegistrarDomainsProcedure, map[string]any{}, "Bearer admin-token")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing account id: got %d, want 400 (%s)", w.Code, w.Body.String())
	}
	// An unknown account is a 404.
	w = connectPost(t, r, neolinev1connect.RegistrarServiceListRegistrarDomainsProcedure,
		map[string]any{"registrarAccountId": "reg_missing"}, "Bearer admin-token")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown account: got %d, want 404 (%s)", w.Code, w.Body.String())
	}
}

func TestRegistrarNetworkFailureIsUnavailableNotInternal(t *testing.T) {
	st := newRegistrarTestStore()
	st.addSession("admin-token", "admin@example.test", store.RoleAdmin)
	r, api := registrarRouter(t, st)

	w := connectPost(t, r, neolinev1connect.RegistrarServiceCreateRegistrarAccountProcedure, map[string]any{
		"account":      map[string]any{"name": "prod", "provider": "porkbun"},
		"apiKey":       "pk1",
		"secretApiKey": "sk1",
	}, "Bearer admin-token")
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	api.setReadFailure(true)
	w = connectPost(t, r, neolinev1connect.RegistrarServiceGetRegistrarDomainNameserversProcedure,
		map[string]any{"registrarAccountId": created.Account.ID, "domain": "alpha.com"}, "Bearer admin-token")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("network failure: got %d, want 503 (%s)", w.Code, w.Body.String())
	}
	// The message is the fixed classification, never registrar text.
	if strings.Contains(w.Body.String(), "scripted") {
		t.Fatalf("response carried upstream text: %s", w.Body.String())
	}
}

// connectErrorCode reads the Connect error code out of a response body. The
// Connect protocol carries the code in the JSON body while the HTTP status is a
// coarser translation of it, so assertions on a precise code read the body.
func connectErrorCode(body []byte) string {
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	return payload.Code
}

func TestRegistrarNameserverChangeOutcomeEnumIsStable(t *testing.T) {
	// The wire names are a published contract the console switches on; pin them so
	// a rename cannot silently turn a mismatch into a success.
	want := map[pb.RegistrarNameserverChangeOutcome]string{
		pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED:                   "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED",
		pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED_READBACK_MISMATCH: "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLIED_READBACK_MISMATCH",
		pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLY_FAILED:              "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_APPLY_FAILED",
		pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_READBACK_FAILED:           "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_READBACK_FAILED",
		pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_UNCONFIRMED:               "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_UNCONFIRMED",
		pb.RegistrarNameserverChangeOutcome_REGISTRAR_NAMESERVER_CHANGE_OUTCOME_NO_CHANGE:                 "REGISTRAR_NAMESERVER_CHANGE_OUTCOME_NO_CHANGE",
	}
	for value, name := range want {
		if got := value.String(); got != name {
			t.Fatalf("outcome %d = %q, want %q", value, got, name)
		}
	}
}

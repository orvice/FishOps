package registrar

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/orvice/FishOps/internal/store"
)

// ConfirmationTTL is how long a prepared nameserver change stays applicable. It
// is deliberately short: the plan asserts what the registry said a moment ago,
// and a stale plan would apply a diff nobody is looking at any more.
const ConfirmationTTL = 15 * time.Minute

// Store is the persistence contract this manager needs. It is narrow on purpose:
// the manager reads and writes registrar accounts and confirmations and nothing
// else.
type Store interface {
	ListRegistrarAccounts(ctx context.Context, limit int64, pageToken string) ([]store.RegistrarAccount, string, error)
	CreateRegistrarAccount(ctx context.Context, account store.RegistrarAccount) (store.RegistrarAccount, error)
	GetRegistrarAccount(ctx context.Context, id string) (store.RegistrarAccount, error)
	UpdateRegistrarAccount(ctx context.Context, id string, account store.RegistrarAccount) (store.RegistrarAccount, error)
	DeleteRegistrarAccount(ctx context.Context, id string) error
	CreateRegistrarNameserverConfirmation(ctx context.Context, c store.RegistrarNameserverConfirmation) (store.RegistrarNameserverConfirmation, error)
	GetRegistrarNameserverConfirmation(ctx context.Context, id string) (store.RegistrarNameserverConfirmation, error)
	ConsumeRegistrarNameserverConfirmation(ctx context.Context, id, confirmedBy string, now time.Time) (store.RegistrarNameserverConfirmation, error)
	ReleaseRegistrarNameserverConfirmation(ctx context.Context, id string) error
	CancelRegistrarNameserverConfirmation(ctx context.Context, id string, now time.Time) (bool, error)
}

// Clock supplies the current time; tests inject a fixed clock.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

// AccountInput is the mutable registrar account fields supplied by API callers.
// Empty credential fields mean "keep the stored value".
type AccountInput struct {
	Name         string
	Provider     string
	APIKey       string
	SecretAPIKey string
}

// PublicAccount is a RegistrarAccount safe for API responses: booleans in place
// of the secrets.
type PublicAccount struct {
	ID                        string
	Name                      string
	Provider                  string
	AccountLabel              string
	Scopes                    []string
	APIKeyConfigured          bool
	SecretAPIKeyConfigured    bool
	NameserverManagementReady bool
	CredentialsVerifiedAt     *time.Time
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
}

// Domain is one domain in the account with its nameserver state.
type Domain struct {
	Domain    string
	Status    string
	TLD       string
	ExpireAt  *time.Time
	AutoRenew bool
	APIAccess bool
	NotLocal  bool
}

// NameserverState is one live read of a domain's delegation.
type NameserverState struct {
	Domain      string
	Nameservers []string
	Warnings    []string
	ReadAt      time.Time
}

// ChangePlan is the reviewed difference a human confirms.
type ChangePlan struct {
	ConfirmationID     string
	RegistrarAccountID string
	Domain             string
	CurrentNameservers []string
	DesiredNameservers []string
	Added              []string
	Removed            []string
	Warnings           []string
	NoChange           bool
	CreatedAt          time.Time
	ExpiresAt          time.Time
}

// ChangeOutcome is the conclusion of a confirmed write.
type ChangeOutcome string

const (
	OutcomeApplied                 ChangeOutcome = "applied"
	OutcomeAppliedReadbackMismatch ChangeOutcome = "applied_readback_mismatch"
	OutcomeApplyFailed             ChangeOutcome = "apply_failed"
	OutcomeReadbackFailed          ChangeOutcome = "readback_failed"
	OutcomeUnconfirmed             ChangeOutcome = "unconfirmed"
	OutcomeNoChange                ChangeOutcome = "no_change"
)

// ChangeResult reports what happened to a confirmed write.
//
// The four failure shapes are kept apart because the operator's next action
// differs: APPLY_FAILED means nothing changed and a retry is safe;
// READBACK_FAILED means the write was accepted but the final state is unknown, so
// the operator must look before retrying; APPLIED_READBACK_MISMATCH means the
// registrar accepted a set it does not now report.
type ChangeResult struct {
	Outcome        ChangeOutcome
	Domain         string
	Submitted      []string
	Previous       []string
	Readback       []string
	Warnings       []string
	FailureKind    FailureKind
	FailureMessage string
	AppliedAt      time.Time
	Verified       bool
}

// Manager owns registrar business rules. Connect handlers stay thin and delegate
// here.
type Manager struct {
	store  Store
	api    API
	clock  Clock
	logger *slog.Logger
	// now is the confirmation lifetime hook, overridable in tests.
	confirmationTTL time.Duration
}

// NewManager builds a manager over the given store and registrar API.
func NewManager(st Store, api API) *Manager {
	return &Manager{
		store:           st,
		api:             api,
		clock:           realClock{},
		confirmationTTL: ConfirmationTTL,
	}
}

// SetLogger configures structured diagnostics.
func (m *Manager) SetLogger(logger *slog.Logger) {
	if m == nil || logger == nil {
		return
	}
	m.logger = logger
	if setter, ok := m.api.(interface{ SetLogger(*slog.Logger) }); ok {
		setter.SetLogger(logger)
	}
}

// SetClock replaces the clock (tests).
func (m *Manager) SetClock(c Clock) {
	if m != nil && c != nil {
		m.clock = c
	}
}

func publicAccount(a store.RegistrarAccount) PublicAccount {
	return PublicAccount{
		ID:                        a.ID,
		Name:                      a.Name,
		Provider:                  a.Provider,
		AccountLabel:              a.AccountLabel,
		Scopes:                    append([]string(nil), a.Scopes...),
		APIKeyConfigured:          a.APIKey != "",
		SecretAPIKeyConfigured:    a.SecretAPIKey != "",
		NameserverManagementReady: a.NameserverManagementReady,
		CredentialsVerifiedAt:     a.CredentialsVerifiedAt,
		CreatedAt:                 a.CreatedAt,
		UpdatedAt:                 a.UpdatedAt,
	}
}

// requiredScopes are the Porkbun key permissions this feature needs: `read` to
// list domains and read nameservers, `domains` to change them.
var requiredScopes = []string{"read", "domains"}

// missingScopes reports which required scopes the registrar did not grant. A key
// that reports no scopes at all is a full-access key, which is why an empty list
// is treated as sufficient.
func missingScopes(granted []string) []string {
	if len(granted) == 0 {
		return nil
	}
	have := make(map[string]struct{}, len(granted))
	for _, s := range granted {
		have[s] = struct{}{}
	}
	var missing []string
	for _, want := range requiredScopes {
		if _, ok := have[want]; !ok {
			missing = append(missing, want)
		}
	}
	return missing
}

// scopeWarnings renders the missing-scope case as operator-facing advice.
func scopeWarnings(granted []string) []string {
	missing := missingScopes(granted)
	if len(missing) == 0 {
		return nil
	}
	return []string{
		"该 API Key 缺少权限：" + strings.Join(missing, "、") + "。读取域名或修改 Nameserver 会被注册商拒绝，请在 Porkbun 的 API Access 中补充权限。",
	}
}

// ListAccounts returns one page of accounts.
func (m *Manager) ListAccounts(ctx context.Context, limit int64, pageToken string) ([]PublicAccount, string, error) {
	accounts, next, err := m.store.ListRegistrarAccounts(ctx, limit, pageToken)
	if err != nil {
		return nil, "", err
	}
	out := make([]PublicAccount, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, publicAccount(a))
	}
	return out, next, nil
}

// GetAccount returns one account without its secrets.
func (m *Manager) GetAccount(ctx context.Context, id string) (PublicAccount, error) {
	if strings.TrimSpace(id) == "" {
		return PublicAccount{}, ErrAccountIDRequired
	}
	account, err := m.store.GetRegistrarAccount(ctx, id)
	if err != nil {
		return PublicAccount{}, err
	}
	return publicAccount(account), nil
}

// CreateAccount verifies the credential pair and persists the account. A
// verification failure stores nothing.
func (m *Manager) CreateAccount(ctx context.Context, input AccountInput) (PublicAccount, []string, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return PublicAccount{}, nil, ErrAccountNameRequired
	}
	provider := strings.ToLower(strings.TrimSpace(input.Provider))
	if provider == "" {
		provider = store.RegistrarProviderPorkbun
	}
	if provider != store.RegistrarProviderPorkbun {
		return PublicAccount{}, nil, store.ErrInvalidRegistrarProvider
	}
	apiKey := strings.TrimSpace(input.APIKey)
	secret := strings.TrimSpace(input.SecretAPIKey)
	if apiKey == "" || secret == "" {
		return PublicAccount{}, nil, ErrCredentialsRequired
	}

	ping, err := m.verify(ctx, "create", "", Credentials{APIKey: apiKey, SecretAPIKey: secret})
	if err != nil {
		return PublicAccount{}, nil, err
	}

	now := m.clock.Now()
	created, err := m.store.CreateRegistrarAccount(ctx, store.RegistrarAccount{
		Name:                      name,
		Provider:                  provider,
		AccountLabel:              ping.Account,
		Scopes:                    ping.Scopes,
		APIKey:                    apiKey,
		SecretAPIKey:              secret,
		NameserverManagementReady: len(missingScopes(ping.Scopes)) == 0,
		CredentialsVerifiedAt:     &now,
	})
	if err != nil {
		m.logError(ctx, "persist registrar account failed", "create", err)
		return PublicAccount{}, nil, err
	}
	m.logInfo(ctx, "registrar account created", "registrar_account_id", created.ID, "provider", created.Provider)
	return publicAccount(created), scopeWarnings(ping.Scopes), nil
}

// UpdateAccount changes the name, or rotates one or both credentials after
// verifying them. A failed verification leaves the stored account untouched.
func (m *Manager) UpdateAccount(ctx context.Context, id string, input AccountInput) (PublicAccount, []string, error) {
	if strings.TrimSpace(id) == "" {
		return PublicAccount{}, nil, ErrAccountIDRequired
	}
	existing, err := m.store.GetRegistrarAccount(ctx, id)
	if err != nil {
		return PublicAccount{}, nil, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return PublicAccount{}, nil, ErrAccountNameRequired
	}
	provider := strings.ToLower(strings.TrimSpace(input.Provider))
	if provider == "" {
		provider = existing.Provider
	}
	if provider != store.RegistrarProviderPorkbun {
		return PublicAccount{}, nil, store.ErrInvalidRegistrarProvider
	}

	account := existing
	account.Name = name
	account.Provider = provider

	var warnings []string
	newKey := strings.TrimSpace(input.APIKey)
	newSecret := strings.TrimSpace(input.SecretAPIKey)
	rotating := newKey != "" || newSecret != ""
	if rotating {
		// A rotation may supply only one half; the other keeps its stored value so
		// the pair that is verified is the pair that will be used.
		apiKey := existing.APIKey
		if newKey != "" {
			apiKey = newKey
		}
		secret := existing.SecretAPIKey
		if newSecret != "" {
			secret = newSecret
		}
		ping, err := m.verify(ctx, "rotate", id, Credentials{APIKey: apiKey, SecretAPIKey: secret})
		if err != nil {
			return PublicAccount{}, nil, err
		}
		now := m.clock.Now()
		account.APIKey = apiKey
		account.SecretAPIKey = secret
		account.AccountLabel = ping.Account
		account.Scopes = ping.Scopes
		account.NameserverManagementReady = len(missingScopes(ping.Scopes)) == 0
		account.CredentialsVerifiedAt = &now
		warnings = scopeWarnings(ping.Scopes)
	}

	updated, err := m.store.UpdateRegistrarAccount(ctx, id, account)
	if err != nil {
		m.logError(ctx, "persist registrar account update failed", "update", err)
		return PublicAccount{}, nil, err
	}
	m.logInfo(ctx, "registrar account updated",
		"registrar_account_id", updated.ID,
		"credentials_rotated", rotating,
		"nameserver_management_ready", updated.NameserverManagementReady,
	)
	return publicAccount(updated), warnings, nil
}

// DeleteAccount removes an account record. It does not touch the registrar.
func (m *Manager) DeleteAccount(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return ErrAccountIDRequired
	}
	return m.store.DeleteRegistrarAccount(ctx, id)
}

func (m *Manager) verify(ctx context.Context, action, accountID string, creds Credentials) (PingResult, error) {
	attrs := []any{"registrar_account_action", action}
	if accountID != "" {
		attrs = append(attrs, "registrar_account_id", accountID)
	}
	ping, err := m.api.Ping(ctx, creds)
	if err != nil {
		if m.logger != nil {
			m.logger.ErrorContext(ctx, "registrar credential verification failed", append(attrs, failureAttrs(err)...)...)
		}
		return PingResult{}, err
	}
	if m.logger != nil {
		m.logger.InfoContext(ctx, "registrar credential verification succeeded", append(attrs, "scope_count", len(ping.Scopes))...)
	}
	return ping, nil
}

// ListDomains returns the account's domains, optionally filtered by a
// case-insensitive substring. The second result is the account's unfiltered
// count, so the console can say "3 of 27" without a second call.
func (m *Manager) ListDomains(ctx context.Context, accountID, search string) ([]Domain, int, error) {
	account, err := m.accountForCall(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	remote, err := m.api.ListDomains(ctx, credentialsFor(account))
	if err != nil {
		return nil, 0, err
	}
	needle := strings.ToLower(strings.TrimSpace(search))
	out := make([]Domain, 0, len(remote))
	for _, d := range remote {
		if needle != "" && !strings.Contains(strings.ToLower(d.Domain), needle) {
			continue
		}
		out = append(out, Domain{
			Domain:    d.Domain,
			Status:    d.Status,
			TLD:       d.TLD,
			ExpireAt:  d.ExpireAt,
			AutoRenew: d.AutoRenew,
			APIAccess: d.APIAccess,
			NotLocal:  d.NotLocal,
		})
	}
	return out, len(remote), nil
}

// GetNameservers reads one domain's live delegation.
func (m *Manager) GetNameservers(ctx context.Context, accountID, domain string) (NameserverState, error) {
	account, err := m.accountForCall(ctx, accountID)
	if err != nil {
		return NameserverState{}, err
	}
	normalized, err := NormalizeDomain(domain)
	if err != nil {
		return NameserverState{}, err
	}
	read, err := m.api.GetNameservers(ctx, credentialsFor(account), normalized)
	if err != nil {
		return NameserverState{}, err
	}
	return NameserverState{
		Domain:      normalized,
		Nameservers: NormalizeReadNameservers(read.Nameservers),
		Warnings:    read.Warnings,
		ReadAt:      m.clock.Now(),
	}, nil
}

// Prepare validates a desired set, reads the current one, and stores a plan. It
// performs no write.
func (m *Manager) Prepare(ctx context.Context, accountID, domain string, desired []string, actor string) (ChangePlan, error) {
	account, err := m.accountForCall(ctx, accountID)
	if err != nil {
		return ChangePlan{}, err
	}
	normalizedDomain, err := NormalizeDomain(domain)
	if err != nil {
		return ChangePlan{}, err
	}
	// A plan is bound to the person who reviewed it. Without a name there is
	// nobody to bind it to, and the plan could never be applied, so refuse here
	// rather than storing an unusable approval.
	if strings.TrimSpace(actor) == "" {
		return ChangePlan{}, ErrConfirmationRequired
	}
	normalizedDesired, err := NormalizeNameservers(desired)
	if err != nil {
		return ChangePlan{}, err
	}
	read, err := m.api.GetNameservers(ctx, credentialsFor(account), normalizedDomain)
	if err != nil {
		return ChangePlan{}, err
	}
	current := NormalizeReadNameservers(read.Nameservers)
	added, removed := DiffNameservers(current, normalizedDesired)
	noChange := SetsEqual(current, normalizedDesired)

	now := m.clock.Now()
	confirmation, err := m.store.CreateRegistrarNameserverConfirmation(ctx, store.RegistrarNameserverConfirmation{
		RegistrarAccountID:  account.ID,
		Domain:              normalizedDomain,
		PreviousNameservers: current,
		DesiredNameservers:  normalizedDesired,
		NoChange:            noChange,
		ConfirmedBy:         strings.TrimSpace(actor),
		CreatedAt:           now,
		ExpiresAt:           now.Add(m.confirmationTTL),
	})
	if err != nil {
		m.logError(ctx, "persist nameserver change plan failed", "prepare", err)
		return ChangePlan{}, err
	}

	warnings := append([]string(nil), read.Warnings...)
	if noChange {
		warnings = append(warnings, "目标 Nameserver 与当前一致，无需提交。")
	}
	if len(normalizedDesired) < 2 {
		// NormalizeNameservers already refuses fewer than two, so this is
		// unreachable; kept as a guard because a single-nameserver delegation is
		// the failure mode that silently takes a domain offline.
		warnings = append(warnings, "只提交一个 Nameserver 会导致域名无法解析。")
	}
	if len(normalizedDesired) == 2 {
		warnings = append(warnings, "两个 Nameserver 没有任何冗余，其中一个不可用即会解析失败。")
	}

	m.logInfo(ctx, "nameserver change prepared",
		"registrar_account_id", account.ID,
		"domain", normalizedDomain,
		"added", len(added),
		"removed", len(removed),
		"no_change", noChange,
	)

	return ChangePlan{
		ConfirmationID:     confirmation.ID,
		RegistrarAccountID: account.ID,
		Domain:             normalizedDomain,
		CurrentNameservers: current,
		DesiredNameservers: normalizedDesired,
		Added:              added,
		Removed:            removed,
		Warnings:           warnings,
		NoChange:           noChange,
		CreatedAt:          confirmation.CreatedAt,
		ExpiresAt:          confirmation.ExpiresAt,
	}, nil
}

// Cancel voids a plan without contacting the registrar.
func (m *Manager) Cancel(ctx context.Context, confirmationID, actor string) (bool, error) {
	id := strings.TrimSpace(confirmationID)
	if id == "" {
		return false, ErrConfirmationRequired
	}
	cancelled, err := m.store.CancelRegistrarNameserverConfirmation(ctx, id, m.clock.Now())
	if err != nil {
		return false, err
	}
	if cancelled {
		m.logInfo(ctx, "nameserver change cancelled", "confirmation_id", id, "actor", strings.TrimSpace(actor))
	}
	return cancelled, nil
}

// Apply consumes a plan, writes the set it recorded, then re-reads it.
//
// The readback is what makes the answer honest: a registrar that accepted the
// call is not the same fact as a registry that now lists the new set, and the
// four outcomes are reported separately so the operator knows whether to retry,
// look, or stop.
func (m *Manager) Apply(ctx context.Context, confirmationID, actor string) (ChangeResult, error) {
	id := strings.TrimSpace(confirmationID)
	if id == "" {
		return ChangeResult{}, ErrConfirmationRequired
	}
	actor = strings.TrimSpace(actor)

	confirmation, err := m.store.ConsumeRegistrarNameserverConfirmation(ctx, id, actor, m.clock.Now())
	if err != nil {
		if errors.Is(err, store.ErrRegistrarConfirmationInvalid) {
			return ChangeResult{}, ErrConfirmationInvalid
		}
		return ChangeResult{}, err
	}

	// A no-change plan never reaches the registrar: submitting it would be a write
	// that cannot change anything, and reporting it as APPLIED would be a lie.
	if confirmation.NoChange {
		return ChangeResult{
			Outcome:   OutcomeNoChange,
			Domain:    confirmation.Domain,
			Submitted: confirmation.DesiredNameservers,
			Previous:  confirmation.PreviousNameservers,
			AppliedAt: m.clock.Now(),
			Warnings:  []string{"目标 Nameserver 与当前一致，未提交任何修改。"},
		}, nil
	}

	account, err := m.store.GetRegistrarAccount(ctx, confirmation.RegistrarAccountID)
	if err != nil {
		// The account vanished between prepare and apply. Nothing was written, so
		// the plan stays usable once the account is back.
		_ = m.store.ReleaseRegistrarNameserverConfirmation(ctx, confirmation.ID)
		return ChangeResult{}, err
	}

	result := ChangeResult{
		Domain:    confirmation.Domain,
		Submitted: confirmation.DesiredNameservers,
		Previous:  confirmation.PreviousNameservers,
		AppliedAt: m.clock.Now(),
	}

	warnings, applyErr := m.api.UpdateNameservers(ctx, credentialsFor(account), confirmation.Domain, confirmation.DesiredNameservers)
	if applyErr != nil {
		remote, ok := AsRemote(applyErr)
		if !ok {
			// A local failure (bad request shape) never reached the registrar, so the
			// plan is still good and the confirmation is released.
			_ = m.store.ReleaseRegistrarNameserverConfirmation(ctx, confirmation.ID)
			return ChangeResult{}, applyErr
		}
		result.FailureKind = remote.Kind
		result.FailureMessage = remote.Error()
		// A rejected write changed nothing, so the plan stays usable. A network
		// failure may or may not have been applied, so the confirmation stays
		// consumed and the re-read decides.
		if remote.Kind == FailureAuthentication || remote.Kind == FailurePermission ||
			remote.Kind == FailureNotFound || remote.Kind == FailureUpstream ||
			remote.Kind == FailureInvalidResponse || remote.Kind == FailureRateLimited {
			_ = m.store.ReleaseRegistrarNameserverConfirmation(ctx, confirmation.ID)
		}
		// Read back regardless: an "error" can follow a write that landed (a timeout
		// on the response, for example), and the registry is the only authority.
		readback, readErr := m.api.GetNameservers(ctx, credentialsFor(account), confirmation.Domain)
		if readErr != nil {
			result.Outcome = OutcomeUnconfirmed
			m.logResult(ctx, result)
			return result, nil
		}
		result.Readback = NormalizeReadNameservers(readback.Nameservers)
		if SetsEqual(result.Readback, confirmation.DesiredNameservers) {
			// The write landed even though the call reported an error.
			result.Outcome = OutcomeApplied
			result.Verified = true
			result.FailureKind = ""
			result.FailureMessage = ""
			result.Warnings = append(result.Warnings, "注册商返回了错误，但回读确认 Nameserver 已是目标值。")
			m.logResult(ctx, result)
			return result, nil
		}
		// The registry still shows exactly the set the plan was prepared against, so
		// nothing moved. A network failure leaves that open, so only a readback that
		// matches the previous set releases the plan for a retry; any other state is
		// a change nobody reviewed and the operator must prepare again.
		if remote.Kind == FailureNetwork && SetsEqual(result.Readback, confirmation.PreviousNameservers) {
			_ = m.store.ReleaseRegistrarNameserverConfirmation(ctx, confirmation.ID)
		}
		result.Outcome = OutcomeApplyFailed
		m.logResult(ctx, result)
		return result, nil
	}

	result.Warnings = append(result.Warnings, warnings...)

	readback, readErr := m.api.GetNameservers(ctx, credentialsFor(account), confirmation.Domain)
	if readErr != nil {
		remote, _ := AsRemote(readErr)
		result.Outcome = OutcomeReadbackFailed
		if remote != nil {
			result.FailureKind = remote.Kind
			result.FailureMessage = "修改已提交，但回读失败：" + remote.Error()
		} else {
			result.FailureKind = FailureUpstream
			result.FailureMessage = "修改已提交，但回读失败。"
		}
		m.logResult(ctx, result)
		return result, nil
	}
	result.Readback = NormalizeReadNameservers(readback.Nameservers)
	result.Warnings = append(result.Warnings, readback.Warnings...)
	if SetsEqual(result.Readback, confirmation.DesiredNameservers) {
		result.Outcome = OutcomeApplied
		result.Verified = true
		m.logResult(ctx, result)
		return result, nil
	}
	result.Outcome = OutcomeAppliedReadbackMismatch
	result.FailureKind = FailureUpstream
	result.FailureMessage = "注册商已接受修改，但回读的 Nameserver 与目标不一致。注册商的 NS 列表是无序集合，也可能是注册局尚未生效；请核对后再决定是否重试。"
	m.logResult(ctx, result)
	return result, nil
}

func (m *Manager) accountForCall(ctx context.Context, accountID string) (store.RegistrarAccount, error) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return store.RegistrarAccount{}, ErrAccountIDRequired
	}
	account, err := m.store.GetRegistrarAccount(ctx, id)
	if err != nil {
		return store.RegistrarAccount{}, err
	}
	if account.Provider != store.RegistrarProviderPorkbun {
		return store.RegistrarAccount{}, store.ErrInvalidRegistrarProvider
	}
	return account, nil
}

func credentialsFor(account store.RegistrarAccount) Credentials {
	return Credentials{APIKey: account.APIKey, SecretAPIKey: account.SecretAPIKey}
}

// failureAttrs renders a classified failure for a log line without its message.
func failureAttrs(err error) []any {
	remote, ok := AsRemote(err)
	if !ok {
		return []any{"error_class", "local"}
	}
	attrs := []any{"failure_kind", string(remote.Kind), "http_status", remote.HTTPStatus}
	if remote.Code != "" {
		attrs = append(attrs, "registrar_error_code", remote.Code)
	}
	return attrs
}

func (m *Manager) logInfo(ctx context.Context, msg string, attrs ...any) {
	if m != nil && m.logger != nil {
		m.logger.InfoContext(ctx, msg, attrs...)
	}
}

func (m *Manager) logError(ctx context.Context, msg, action string, err error) {
	if m == nil || m.logger == nil {
		return
	}
	attrs := []any{"registrar_account_action", action}
	attrs = append(attrs, failureAttrs(err)...)
	m.logger.ErrorContext(ctx, msg, attrs...)
}

func (m *Manager) logResult(ctx context.Context, result ChangeResult) {
	if m == nil || m.logger == nil {
		return
	}
	attrs := []any{
		"domain", result.Domain,
		"outcome", string(result.Outcome),
		"submitted", len(result.Submitted),
		"readback", len(result.Readback),
		"verified", result.Verified,
	}
	if result.FailureKind != FailureNone {
		attrs = append(attrs, "failure_kind", string(result.FailureKind))
	}
	m.logger.InfoContext(ctx, "nameserver change applied", attrs...)
}

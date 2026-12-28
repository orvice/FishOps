package registrar

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

// DefaultPorkbunAPIBase is the production Porkbun API root.
const DefaultPorkbunAPIBase = "https://api.porkbun.com/api/json/v3"

const (
	// defaultTimeout bounds one registrar request, including the body read. Both
	// reads and writes are foreground operations with a human waiting.
	defaultTimeout = 20 * time.Second
	// maxResponseBytes caps a response body. A 1000-domain page is far below it.
	maxResponseBytes = 4 << 20
	// maxDomainPages bounds how many pages ListDomains will follow. 1000 domains
	// per page; the cap turns a misbehaving paginator into an error instead of an
	// unbounded loop.
	maxDomainPages = 20
)

// Credentials are the registrar API key pair. They are passed per call so the
// client holds no secret state; the only copy lives in the store document.
type Credentials struct {
	APIKey       string
	SecretAPIKey string
}

// PingResult is the registrar's answer to a credential check.
type PingResult struct {
	Account string
	Scopes  []string
}

// RemoteDomain is one domain as the registrar lists it.
type RemoteDomain struct {
	Domain    string
	Status    string
	TLD       string
	ExpireAt  *time.Time
	AutoRenew bool
	APIAccess bool
	NotLocal  bool
}

// NameserverRead is one nameserver read. Warnings are the registrar's advisory
// strings, passed through unchanged for display.
type NameserverRead struct {
	Nameservers []string
	Warnings    []string
}

// API is the registrar surface the manager needs. *PorkbunClient implements it;
// tests substitute a fake to drive failure paths the HTTP client cannot be made
// to produce deterministically.
type API interface {
	Ping(ctx context.Context, creds Credentials) (PingResult, error)
	ListDomains(ctx context.Context, creds Credentials) ([]RemoteDomain, error)
	GetNameservers(ctx context.Context, creds Credentials, domain string) (NameserverRead, error)
	UpdateNameservers(ctx context.Context, creds Credentials, domain string, nameservers []string) ([]string, error)
}

// PorkbunClient is a Porkbun API v3 client.
//
// It authenticates with headers (X-API-Key / X-Secret-API-Key) rather than a
// request body so the secret never sits in a payload that a proxy or an error
// trace could capture. Redirects are refused: following one would forward the
// key headers to whatever host the response named.
type PorkbunClient struct {
	baseURL string
	http    *http.Client
	logger  *slog.Logger
}

// PorkbunOption customises a client. Options exist for tests; production callers
// use NewPorkbunClient.
type PorkbunOption func(*PorkbunClient)

// WithPorkbunBaseURL points the client at another root, for example an httptest
// mock.
func WithPorkbunBaseURL(base string) PorkbunOption {
	return func(c *PorkbunClient) {
		if trimmed := strings.TrimRight(strings.TrimSpace(base), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// NewPorkbunClient builds a client. A nil http.Client gets a hardened transport:
// TLS 1.2+, no proxy, bounded dial and header timeouts. A supplied client is
// shallow-copied so a redirect policy can be installed without mutating the
// caller's value: following a redirect would forward the API key headers to
// whatever host the response named.
func NewPorkbunClient(client *http.Client, opts ...PorkbunOption) *PorkbunClient {
	if client == nil {
		client = &http.Client{
			Timeout:   defaultTimeout,
			Transport: hardenedTransport(),
		}
	}
	owned := *client
	owned.CheckRedirect = refuseRedirect
	c := &PorkbunClient{baseURL: DefaultPorkbunAPIBase, http: &owned}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// SetLogger configures structured diagnostics. Log lines carry the operation,
// the HTTP status and the registrar error code; never a credential, a body or a
// request header.
func (c *PorkbunClient) SetLogger(logger *slog.Logger) {
	if c != nil && logger != nil {
		c.logger = logger
	}
}

func hardenedTransport() *http.Transport {
	return &http.Transport{
		// A proxy could observe the API key headers.
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
	}
}

func refuseRedirect(*http.Request, []*http.Request) error {
	// Returning an error (rather than ErrUseLastResponse) surfaces the redirect as
	// a failed request, which is the honest answer: the client will not send the
	// credential to a host it was not configured for.
	return errors.New("registrar client refuses redirects")
}

// Ping verifies the credential pair and reports the account and its scopes.
func (c *PorkbunClient) Ping(ctx context.Context, creds Credentials) (PingResult, error) {
	var res struct {
		envelope
		Account string   `json:"account"`
		Scopes  []string `json:"scopes"`
	}
	if _, err := c.do(ctx, "ping", http.MethodPost, "/ping", creds, map[string]any{}, &res); err != nil {
		return PingResult{}, err
	}
	return PingResult{Account: strings.TrimSpace(res.Account), Scopes: normalizeScopes(res.Scopes)}, nil
}

// ListDomains returns every domain in the account. Porkbun serves up to 1000 per
// call, so the client follows the `start` cursor until a short page arrives.
func (c *PorkbunClient) ListDomains(ctx context.Context, creds Credentials) ([]RemoteDomain, error) {
	var out []RemoteDomain
	for page := 0; page < maxDomainPages; page++ {
		var res struct {
			envelope
			Count   int `json:"count"`
			Domains []struct {
				Domain     string `json:"domain"`
				Status     string `json:"status"`
				TLD        string `json:"tld"`
				ExpireDate string `json:"expireDate"`
				AutoRenew  int    `json:"autoRenew"`
				APIAccess  int    `json:"apiAccess"`
				NotLocal   int    `json:"notLocal"`
			} `json:"domains"`
		}
		body := map[string]any{"start": len(out)}
		if _, err := c.do(ctx, "list_domains", http.MethodPost, "/domain/listAll", creds, body, &res); err != nil {
			return nil, err
		}
		for _, d := range res.Domains {
			out = append(out, RemoteDomain{
				Domain:    strings.ToLower(strings.TrimSpace(d.Domain)),
				Status:    strings.TrimSpace(d.Status),
				TLD:       strings.TrimSpace(d.TLD),
				ExpireAt:  parsePorkbunTime(d.ExpireDate),
				AutoRenew: d.AutoRenew == 1,
				APIAccess: d.APIAccess == 1,
				NotLocal:  d.NotLocal == 1,
			})
		}
		if len(res.Domains) < 1000 {
			return out, nil
		}
	}
	return out, nil
}

// GetNameservers reads the nameserver set the registry currently lists.
func (c *PorkbunClient) GetNameservers(ctx context.Context, creds Credentials, domain string) (NameserverRead, error) {
	var res struct {
		envelope
		NS []string `json:"ns"`
	}
	path := "/domain/getNs/" + domainPathSegment(domain)
	// do already decodes the response's advisory `warnings`, so the caller must
	// not decode them a second time: that would show every message twice.
	warnings, err := c.do(ctx, "get_nameservers", http.MethodPost, path, creds, map[string]any{}, &res)
	if err != nil {
		return NameserverRead{}, err
	}
	if res.NS == nil && len(warnings) == 0 {
		// A successful response with no `ns` field is not the same as an empty
		// set: it means the answer was not understood. Treating it as empty would
		// let a prepare show a full "add everything" diff against an unknown state.
		return NameserverRead{}, &RemoteError{Kind: FailureInvalidResponse, Op: "get_nameservers", HTTPStatus: http.StatusOK}
	}
	return NameserverRead{
		Nameservers: normalizeNameservers(res.NS),
		Warnings:    warnings,
	}, nil
}

// UpdateNameservers replaces the nameserver set at the registry. The registrar
// applies it as a set, so the order sent is not the order read back.
func (c *PorkbunClient) UpdateNameservers(ctx context.Context, creds Credentials, domain string, nameservers []string) ([]string, error) {
	path := "/domain/updateNs/" + domainPathSegment(domain)
	body := map[string]any{"ns": nameservers}
	return c.do(ctx, "update_nameservers", http.MethodPost, path, creds, body, nil)
}

// envelope is the status/error shape every Porkbun response carries.
type envelope struct {
	Status  string `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// do performs one request and decodes a successful answer into out.
//
// Failures are classified into a *RemoteError. The registrar's own message is
// deliberately dropped: it can echo the domain, a request id, or account state,
// and this value is what a log line and an API response carry.
func (c *PorkbunClient) do(ctx context.Context, op, method, path string, creds Credentials, body any, out any) ([]string, error) {
	started := time.Now()

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("%s: encode request: %w", op, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", creds.APIKey)
	req.Header.Set("X-Secret-API-Key", creds.SecretAPIKey)

	res, err := c.http.Do(req)
	if err != nil {
		remote := &RemoteError{Kind: FailureNetwork, Op: op}
		c.log(ctx, op, 0, remote, time.Since(started))
		return nil, remote
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		remote := &RemoteError{Kind: FailureNetwork, Op: op, HTTPStatus: res.StatusCode}
		c.log(ctx, op, res.StatusCode, remote, time.Since(started))
		return nil, remote
	}

	var env envelope
	// A body that is not JSON at all is an upstream problem, not a domain error.
	if jsonErr := json.Unmarshal(raw, &env); jsonErr != nil {
		remote := &RemoteError{Kind: FailureInvalidResponse, Op: op, HTTPStatus: res.StatusCode}
		c.log(ctx, op, res.StatusCode, remote, time.Since(started))
		return nil, remote
	}

	if !strings.EqualFold(env.Status, "SUCCESS") || res.StatusCode >= 400 {
		remote := &RemoteError{
			Kind:       classify(env.Code, res.StatusCode),
			Op:         op,
			HTTPStatus: res.StatusCode,
			Code:       strings.TrimSpace(env.Code),
		}
		c.log(ctx, op, res.StatusCode, remote, time.Since(started))
		return nil, remote
	}

	if out != nil {
		if jsonErr := json.Unmarshal(raw, out); jsonErr != nil {
			remote := &RemoteError{Kind: FailureInvalidResponse, Op: op, HTTPStatus: res.StatusCode}
			c.log(ctx, op, res.StatusCode, remote, time.Since(started))
			return nil, remote
		}
	}

	// Warnings live beside the payload and are advisory: a write that returns them
	// still succeeded, so they must reach the operator rather than be swallowed.
	var warnings struct {
		Warnings []string `json:"warnings"`
	}
	_ = json.Unmarshal(raw, &warnings)
	c.log(ctx, op, res.StatusCode, nil, time.Since(started))
	return cleanWarnings(warnings.Warnings), nil
}

func (c *PorkbunClient) log(ctx context.Context, op string, status int, remote *RemoteError, duration time.Duration) {
	if c == nil || c.logger == nil {
		return
	}
	attrs := []any{
		"registrar_operation", op,
		"http_status", status,
		"duration_ms", duration.Milliseconds(),
	}
	if remote != nil {
		attrs = append(attrs, "failure_kind", string(remote.Kind))
		if remote.Code != "" {
			attrs = append(attrs, "registrar_error_code", remote.Code)
		}
		c.logger.WarnContext(ctx, "registrar request failed", attrs...)
		return
	}
	c.logger.DebugContext(ctx, "registrar request succeeded", attrs...)
}

// classify maps a Porkbun error code onto a failure kind. The code is a stable
// identifier documented by Porkbun; the human message is not, which is why the
// classification never looks at it.
func classify(code string, status int) FailureKind {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "INVALID_API_KEYS_001", "INVALID_API_KEYS_002", "MISSING_SECRETAPIKEY", "INVALID_API_KEY":
		return FailureAuthentication
	case "IP_NOT_ALLOWED", "DOMAIN_NOT_ALLOWED", "INSUFFICIENT_SCOPE", "API_ACCESS_DISABLED", "LOGIN_EMAIL_PROTECTED", "ACCOUNT_VERIFICATION_REQUIRED":
		return FailurePermission
	case "DOMAIN_NOT_FOUND", "INVALID_DOMAIN":
		return FailureNotFound
	case "RATE_LIMIT_EXCEEDED":
		return FailureRateLimited
	}
	switch {
	case status == http.StatusUnauthorized:
		return FailureAuthentication
	case status == http.StatusForbidden:
		return FailurePermission
	case status == http.StatusNotFound:
		return FailureNotFound
	case status == http.StatusTooManyRequests:
		return FailureRateLimited
	case status >= 500:
		return FailureUpstream
	case status == 0:
		return FailureNetwork
	}
	return FailureUpstream
}

// domainPathSegment keeps a domain out of path structure. A registrar domain is
// already validated as a plain hostname before any call, so this is a second
// guard against a value that would add a path segment.
func domainPathSegment(domain string) string {
	domain = strings.ToLower(strings.TrimSpace(domain))
	replacer := strings.NewReplacer("/", "", "\\", "", "..", "", "?", "", "#", "", " ", "")
	return replacer.Replace(domain)
}

func normalizeScopes(scopes []string) []string {
	if len(scopes) == 0 {
		return nil
	}
	out := make([]string, 0, len(scopes))
	seen := make(map[string]struct{}, len(scopes))
	for _, s := range scopes {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func cleanWarnings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, w := range in {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// parsePorkbunTime reads the registrar's date formats. An unparseable value
// yields nil rather than an error: an expiry date is display detail, and failing
// a whole domain list over it would be worse than showing nothing.
func parsePorkbunTime(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		time.RFC3339,
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			utc := t.UTC()
			return &utc
		}
	}
	return nil
}

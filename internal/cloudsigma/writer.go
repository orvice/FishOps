package cloudsigma

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
)

// This file is the only code that can change anything at CloudSigma. It is kept
// apart from Client, which stays strictly read-only, and it can express exactly
// three requests, all against the bound instance:
//
//	POST servers/{uuid}/action/?do=shutdown   graceful ACPI shutdown
//	POST servers/{uuid}/action/?do=start
//	PUT  servers/{uuid}/                      change one NIC's public IPv4
//
// There is deliberately no way to express do=stop, which CloudSigma documents as
// pulling the power cord, and no way to reach a subscription or any other
// endpoint that costs money.

// WriteOutcome is what is known about one write request after it returned.
type WriteOutcome string

const (
	// WriteAccepted: CloudSigma acknowledged the request. It says nothing about
	// the effect: actions run asynchronously, and an edit of a running server is
	// acknowledged and ignored.
	WriteAccepted WriteOutcome = "accepted"
	// WriteRejected: CloudSigma refused the request, so it had no effect.
	WriteRejected WriteOutcome = "rejected"
	// WriteNotSent: the request never left this process.
	WriteNotSent WriteOutcome = "not_sent"
	// WriteUnknown: the request may or may not have taken effect. It must never
	// be repeated; only observing the instance can settle it.
	WriteUnknown WriteOutcome = "unknown"
)

// WriteResult is the outcome of one write request.
type WriteResult struct {
	Outcome WriteOutcome
	// StatusCode is the upstream status, or 0 when no response arrived.
	StatusCode int
}

const (
	actionShutdown = "shutdown"
	actionStart    = "start"
)

// ChangeTarget is the change-capable view of one bound instance. Its write
// methods send at most one request per call and never retry.
type ChangeTarget struct {
	client    *Client
	evaluator *PreflightEvaluator
	settings  ChangeSettings
	http      *http.Client
}

func newChangeTarget(client *Client, base http.RoundTripper, settings ChangeSettings) (*ChangeTarget, error) {
	evaluator, err := NewPreflightEvaluator(client)
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = hardenedTransport()
	}
	return &ChangeTarget{
		client:    client,
		evaluator: evaluator,
		settings:  settings,
		http: &http.Client{
			Transport:     &writeGuard{root: client.root, instance: client.binding.InstanceUUID, base: base},
			Timeout:       client.http.Timeout,
			CheckRedirect: noRedirect,
		},
	}, nil
}

// Settings returns the change settings of the binding.
func (t *ChangeTarget) Settings() ChangeSettings { return t.settings }

// InstanceUUID returns the bound instance.
func (t *ChangeTarget) InstanceUUID() string { return normalizeUUID(t.client.binding.InstanceUUID) }

// Region returns the bound region.
func (t *ChangeTarget) Region() Region { return t.client.binding.Region }

// Preflight runs the read-only preflight.
func (t *ChangeTarget) Preflight(ctx context.Context) Report { return t.evaluator.Evaluate(ctx) }

// Shutdown asks for one graceful ACPI shutdown. CloudSigma signals the guest for
// a minute and then puts the server back to running if it did not power off.
func (t *ChangeTarget) Shutdown(ctx context.Context) WriteResult {
	if !t.settings.Enabled {
		return WriteResult{Outcome: WriteNotSent}
	}
	return t.action(ctx, actionShutdown)
}

// Start asks for one start. It is not gated on ChangeSettings.Enabled: switching
// changes off while an instance is down must not keep it down.
func (t *ChangeTarget) Start(ctx context.Context) WriteResult { return t.action(ctx, actionStart) }

func (t *ChangeTarget) action(ctx context.Context, action string) WriteResult {
	return t.send(ctx, http.MethodPost, "servers/"+t.InstanceUUID()+"/action/", url.Values{"do": {action}}, []byte("{}"))
}

// StaticAssignment is a prepared edit that moves the instance's public NIC to one
// static address. It holds the instance's full definition, VNC password
// included, so it has no exported fields and prints as a placeholder.
type StaticAssignment struct {
	instance string
	body     []byte
}

// String redacts the definition.
func (a *StaticAssignment) String() string { return "cloudsigma.StaticAssignment(redacted)" }

// Format redacts the definition for every fmt verb.
func (a *StaticAssignment) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, a.String()) }

// PrepareStaticIPv4 reads the current definition and returns the edit that points
// its single public NIC at ipv4, changing nothing else. It refuses a definition
// whose InstanceState.Layout is not the expected one.
//
// The whole definition is sent back because an edit replaces it: a NIC that is
// missing from the list is deleted, and a drive that is missing is detached.
// CloudSigma has no conditional edit, so send it right away.
func (t *ChangeTarget) PrepareStaticIPv4(ctx context.Context, ipv4, layout string) (*StaticAssignment, error) {
	const op = "prepare_static_ipv4"
	address := net.ParseIP(strings.TrimSpace(ipv4)).To4()
	if address == nil {
		return nil, newError(KindInvalidConfig, op, 0, "address must be a valid IPv4 literal")
	}
	raw, err := t.client.get(ctx, "get_server", "servers/"+t.client.binding.InstanceUUID+"/", nil)
	if err != nil {
		return nil, err
	}
	server, err := decodeObject[Server](op, raw)
	if err != nil {
		return nil, err
	}
	if err := requireUUID(op, t.client.binding.InstanceUUID, server.UUID); err != nil {
		return nil, err
	}
	if !strings.EqualFold(server.Status, InstanceStopped) {
		// CloudSigma answers 200 and ignores a NIC change on a running server.
		return nil, newError(KindUnconfirmed, op, 0, "the instance must be stopped before its NIC can change")
	}
	if layoutOf(server) != layout {
		return nil, newError(KindUnconfirmed, op, 0, "the instance's NICs or drives have changed")
	}
	if !hasOnePublicNIC(server) {
		return nil, newError(KindUnconfirmed, op, 0, "the instance must have exactly one public NIC")
	}

	definition, err := decodeObject[map[string]json.RawMessage](op, raw)
	if err != nil {
		return nil, err
	}
	var nics []map[string]json.RawMessage
	if err := json.Unmarshal(definition["nics"], &nics); err != nil || len(nics) != len(server.NICs) {
		return nil, newError(KindMalformedResponse, op, 0, "the NIC list could not be read")
	}
	conf, err := json.Marshal(map[string]string{"conf": string(ModeStatic), "ip": address.String()})
	if err != nil {
		return nil, err
	}
	for i, nic := range server.NICs {
		if linkUUID(nic.VLAN) == "" {
			nics[i]["ip_v4_conf"] = conf
		}
	}
	if definition["nics"], err = json.Marshal(nics); err != nil {
		return nil, newError(KindMalformedResponse, op, 0, "the NIC list could not be encoded")
	}
	body, err := json.Marshal(definition)
	if err != nil {
		return nil, newError(KindMalformedResponse, op, 0, "the definition could not be encoded")
	}
	return &StaticAssignment{instance: t.InstanceUUID(), body: body}, nil
}

// hasOnePublicNIC reports whether it is unambiguous which NIC an edit is about.
func hasOnePublicNIC(server Server) bool {
	return len(server.PublicNICs()) == 1 && len(server.NonPrivateNICs()) == 1
}

// AssignStaticIPv4 sends a prepared edit once.
func (t *ChangeTarget) AssignStaticIPv4(ctx context.Context, assignment *StaticAssignment) WriteResult {
	if !t.settings.Enabled || assignment == nil || assignment.instance != t.InstanceUUID() {
		return WriteResult{Outcome: WriteNotSent}
	}
	return t.send(ctx, http.MethodPut, "servers/"+t.InstanceUUID()+"/", nil, assignment.body)
}

// send performs one write request and classifies what is known about it.
func (t *ChangeTarget) send(ctx context.Context, method, relative string, query url.Values, body []byte) WriteResult {
	notSent := WriteResult{Outcome: WriteNotSent}
	target, err := t.client.root.resolve(relative)
	if err != nil {
		return notSent
	}
	target.RawQuery = query.Encode()
	credential, err := t.client.resolver.ResolveCredential(ctx, t.client.binding.CredentialRef)
	if err != nil {
		return notSent
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return notSent
	}
	// Not rewindable, so net/http can never resend it transparently.
	req.GetBody = nil
	email, secret := credential.basicAuthParts()
	req.SetBasicAuth(email, secret)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.http.Do(req)
	if err != nil {
		if !connected.Load() {
			return notSent
		}
		return WriteResult{Outcome: WriteUnknown}
	}
	defer resp.Body.Close()
	// The body echoes the definition and is never kept.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return WriteResult{Outcome: classifyWriteStatus(resp.StatusCode), StatusCode: resp.StatusCode}
}

func classifyWriteStatus(status int) WriteOutcome {
	switch {
	case status == http.StatusOK, status == http.StatusAccepted, status == http.StatusNoContent:
		return WriteAccepted
	case status == http.StatusRequestTimeout:
		return WriteUnknown
	case status >= 300 && status < 500:
		return WriteRejected
	default:
		return WriteUnknown
	}
}

// writeGuard is the transport-level allow-list for writes. Like guardTransport it
// trusts nothing the caller verified: it re-derives the only permitted requests
// from the bound instance.
type writeGuard struct {
	root     endpoint
	instance string
	base     http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (g *writeGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	const op = "write_guard"
	if req == nil || req.URL == nil || req.Response != nil {
		return nil, policyError(op, "request is not permitted")
	}
	u := req.URL
	if !strings.EqualFold(u.Scheme, g.root.scheme()) || !strings.EqualFold(u.Host, g.root.host()) ||
		u.User != nil || u.Fragment != "" || u.RawPath != "" {
		return nil, policyError(op, "request URL is not the bound instance")
	}
	instance := g.root.root.Path + "servers/" + normalizeUUID(g.instance) + "/"
	switch {
	case req.Method == http.MethodPost && u.Path == instance+"action/" &&
		(u.RawQuery == "do="+actionShutdown || u.RawQuery == "do="+actionStart):
	case req.Method == http.MethodPut && u.Path == instance && u.RawQuery == "":
	default:
		return nil, policyError(op, "request is not one of the permitted instance changes")
	}
	return g.base.RoundTrip(req)
}

// Instance states CloudSigma reports. Anything else is a transition.
const (
	InstanceRunning = "running"
	InstanceStopped = "stopped"
)

// InstanceState is what one read shows of the bound instance.
type InstanceState struct {
	// Status is the CloudSigma status in lower case.
	Status string
	Mode   AssignmentMode
	// PublicIPv4 is the address the instance runs, empty when it runs none or
	// more than one.
	PublicIPv4 string
	// ConfiguredIPv4 is the static address its public NIC is set to.
	ConfiguredIPv4 string
	// Editable reports whether PrepareStaticIPv4 accepts the NIC layout.
	Editable bool
	// Layout identifies the NICs and drives the definition holds, without the
	// public address setting. A change means the definition was altered beyond it.
	Layout string
}

// Instance reads the bound instance.
func (t *ChangeTarget) Instance(ctx context.Context) (InstanceState, error) {
	server, err := t.client.GetServer(ctx)
	if err != nil {
		return InstanceState{}, err
	}
	state := InstanceState{
		Status:   strings.ToLower(strings.TrimSpace(server.Status)),
		Mode:     modeFromServer(server),
		Editable: hasOnePublicNIC(server),
		Layout:   layoutOf(server),
	}
	if running := server.PublicAddresses(); len(running) == 1 {
		state.PublicIPv4 = running[0].IPv4
	}
	if nics := server.PublicNICs(); len(nics) == 1 {
		state.ConfiguredIPv4 = nics[0].IPv4Conf.IP
	}
	return state, nil
}

func layoutOf(server Server) string {
	hash := sha256.New()
	for _, nic := range server.NICs {
		fmt.Fprintf(hash, "nic|%s|%s|%s\n", strings.ToLower(nic.MAC), nic.Model, linkUUID(nic.VLAN))
	}
	for _, drive := range server.Drives {
		order := -1
		if drive.BootOrder != nil {
			order = *drive.BootOrder
		}
		fmt.Fprintf(hash, "drive|%s|%s|%s|%d\n", normalizeUUID(linkUUID(drive.Drive)), drive.Device, drive.Channel, order)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// AddressHolder says which server an address is attached to.
type AddressHolder string

const (
	HolderNone  AddressHolder = "none"
	HolderBound AddressHolder = "bound_instance"
	HolderOther AddressHolder = "other_instance"
)

// AddressControl is the account's hold on one public address.
type AddressControl struct {
	IPv4 string
	// Listed reports whether the account lists the address at all.
	Listed bool
	// SubscriptionStatus is empty when the address carries no subscription.
	SubscriptionStatus string
	SubscriptionEnds   string
	AutoRenew          bool
	Holder             AddressHolder
}

// Owned reports whether the account holds the address through an active
// subscription, which is what allows assigning it.
func (c AddressControl) Owned() bool {
	return c.Listed && strings.EqualFold(c.SubscriptionStatus, "active")
}

// AddressControl reads whether the account holds ipv4. The subscription it reads
// is the one the account's own listing names for exactly this address.
func (t *ChangeTarget) AddressControl(ctx context.Context, ipv4 string) (AddressControl, error) {
	const op = "address_control"
	parsed := net.ParseIP(strings.TrimSpace(ipv4)).To4()
	if parsed == nil {
		return AddressControl{}, newError(KindInvalidConfig, op, 0, "address must be a valid IPv4 literal")
	}
	control := AddressControl{IPv4: parsed.String(), Holder: HolderNone}
	ips, truncated, err := t.client.ListIPsDetailPage(ctx)
	if err != nil {
		return control, err
	}
	for _, ip := range ips {
		if ip.UUID != control.IPv4 {
			continue
		}
		control.Listed = true
		if holder := normalizeUUID(linkUUID(ip.Server)); holder == t.InstanceUUID() {
			control.Holder = HolderBound
		} else if ip.Server != nil {
			control.Holder = HolderOther
		}
		if ip.Subscription == nil || strings.TrimSpace(ip.Subscription.ID.String()) == "" {
			return control, nil
		}
		id := strings.TrimSpace(ip.Subscription.ID.String())
		proof := OwnedResources{serverUUID: t.InstanceUUID(), subscriptionID: map[string]struct{}{id: {}}}
		subscription, err := t.client.GetSubscription(ctx, proof, id)
		if err != nil {
			return control, err
		}
		if subject := strings.TrimSpace(subscription.SubscribedObject); subject != "" && subject != control.IPv4 {
			return control, newError(KindUnconfirmed, op, 0, "the subscription names another address")
		}
		control.SubscriptionStatus = strings.ToLower(strings.TrimSpace(subscription.Status))
		control.SubscriptionEnds = subscription.EndTime
		control.AutoRenew = subscription.AutoRenew != nil && *subscription.AutoRenew
		return control, nil
	}
	if truncated {
		return control, newError(KindUnconfirmed, op, 0, "the address listing is incomplete")
	}
	return control, nil
}

var _ http.RoundTripper = (*writeGuard)(nil)

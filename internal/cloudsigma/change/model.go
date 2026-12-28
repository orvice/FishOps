// Package change runs the controlled public-IPv4 change of a CloudSigma instance.
//
// Unlike an http_post rotation, which is one request, this is a sequence of
// asynchronous actions with downtime in the middle: shut the guest down, optionally
// point its NIC at another address, start it, and find out what came back. The
// rules that shape the package:
//
//   - Every step is stored before it is acted on, so a restart resumes where the
//     last process stopped.
//   - A write that may have been delivered is never sent again. Its effect is
//     established by reading the instance.
//   - The guest is only ever shut down gracefully. If it does not power off, a
//     person decides; there is no hard stop.
//   - Once the instance may be down, bringing it back takes precedence over the
//     change: an expired authorization stops the change, never the start.
package change

import (
	"errors"
	"time"

	"github.com/orvice/FishOps/internal/cloudsigma"
)

// Mode is how the address is meant to change.
type Mode string

const (
	// ModeRenewDynamic restarts an instance whose address is assigned at boot.
	// CloudSigma may hand out the same address again.
	ModeRenewDynamic Mode = "renew_dynamic"
	// ModeSwitchStatic points the instance at an address the account already
	// holds. Nothing is bought.
	ModeSwitchStatic Mode = "switch_static"
)

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool { return m == ModeRenewDynamic || m == ModeSwitchStatic }

// Status is the lifecycle state of one change.
type Status string

const (
	StatusRunning Status = "running"
	// StatusNeedsAttention: the change cannot continue without a person. It still
	// holds the instance, and keeps watching it.
	StatusNeedsAttention Status = "needs_attention"
	// StatusSucceeded: the address changed as asked and every configured check
	// passed.
	StatusSucceeded Status = "succeeded"
	// StatusUnchanged: the instance is back and healthy on its previous address.
	StatusUnchanged Status = "unchanged"
	// StatusServiceUnrecovered: the instance is back, but its address is not the
	// expected one or a configured check did not pass in time.
	StatusServiceUnrecovered Status = "service_unrecovered"
	// StatusAborted: ended before the instance was touched.
	StatusAborted Status = "aborted"
	// StatusClosed: a person ended a change that needed attention.
	StatusClosed Status = "closed"
)

// InFlightStatuses hold the instance. The store's unique index is built from it.
var InFlightStatuses = []Status{StatusRunning, StatusNeedsAttention}

// InFlight reports whether the status holds the instance.
func (s Status) InFlight() bool { return s == StatusRunning || s == StatusNeedsAttention }

// Phase is the step a change is at.
type Phase string

const (
	PhaseShutdown      Phase = "shutdown"
	PhaseAwaitStopped  Phase = "await_stopped"
	PhaseAssign        Phase = "assign"
	PhaseAwaitAssigned Phase = "await_assigned"
	PhaseStart         Phase = "start"
	PhaseAwaitRunning  Phase = "await_running"
	PhaseVerify        Phase = "verify"
	PhaseDone          Phase = "done"
)

// WriteKind names a state-changing request.
type WriteKind string

const (
	WriteShutdown WriteKind = "shutdown"
	WriteAssign   WriteKind = "assign"
	WriteStart    WriteKind = "start"
)

// WriteState is what is known about one write.
type WriteState string

const (
	WritePending WriteState = "pending"
	// WriteDispatching is stored before the request is sent. A write found in this
	// state after its lease may have been delivered, and is treated as unknown.
	WriteDispatching WriteState = "dispatching"
	WriteAccepted    WriteState = "accepted"
	WriteRejected    WriteState = "rejected"
	WriteNotSent     WriteState = "not_sent"
	WriteUnknown     WriteState = "unknown"
	WriteSkipped     WriteState = "skipped"
)

// Write is the durable record of one state-changing request.
type Write struct {
	Kind         WriteKind  `bson:"kind"`
	State        WriteState `bson:"state"`
	HTTPStatus   int        `bson:"http_status,omitempty"`
	Reason       Code       `bson:"reason,omitempty"`
	AuthorizedBy string     `bson:"authorized_by"`
	// Attempts counts the times it was dispatched, and Attempt identifies the last.
	Attempts     int        `bson:"attempts,omitempty"`
	Attempt      string     `bson:"attempt,omitempty"`
	DispatchedAt *time.Time `bson:"dispatched_at,omitempty"`
	SettledAt    *time.Time `bson:"settled_at,omitempty"`
}

// sendable reports whether sending the write cannot repeat an effect. A refused
// start had none; a refused shutdown or edit is not wanted again.
func (w *Write) sendable() bool {
	return w.State == WritePending || w.State == WriteNotSent || (w.Kind == WriteStart && w.State == WriteRejected)
}

// CheckKind is one separately recorded verification.
type CheckKind string

const (
	// CheckAddress: CloudSigma reports the expected address on the instance.
	CheckAddress CheckKind = "address"
	// CheckDDNS: the DDNS name resolves to the instance's address.
	CheckDDNS CheckKind = "ddns"
	// CheckTLS: the instance itself presents a valid certificate.
	CheckTLS CheckKind = "tls"
	// CheckService: the business URL answers 2xx.
	CheckService CheckKind = "service"
)

// CheckState is the state of one check.
type CheckState string

const (
	CheckPending CheckState = "pending"
	CheckPassed  CheckState = "passed"
	CheckFailed  CheckState = "failed"
	// CheckNotConfigured: nothing was configured to check, so nothing is known.
	CheckNotConfigured CheckState = "not_configured"
)

// Check is one recorded verification. Failed checks are retried until the
// verification window ends.
type Check struct {
	Kind      CheckKind  `bson:"kind"`
	State     CheckState `bson:"state"`
	Attempts  int        `bson:"attempts"`
	CheckedAt *time.Time `bson:"checked_at,omitempty"`
}

// AddressOutcome compares the address before and after.
type AddressOutcome string

const (
	AddressUnknown   AddressOutcome = "unknown"
	AddressChanged   AddressOutcome = "changed"
	AddressUnchanged AddressOutcome = "unchanged"
	// AddressUnexpected: the instance runs neither its previous address nor the
	// one that was asked for.
	AddressUnexpected AddressOutcome = "unexpected"
)

// RollbackState says whether the previous address can be assigned again.
type RollbackState string

const (
	RollbackAvailable   RollbackState = "available"
	RollbackUnavailable RollbackState = "unavailable"
	// RollbackUnknown: the account's hold on the address could not be read. It is
	// never presented as available.
	RollbackUnknown   RollbackState = "unknown"
	RollbackNotNeeded RollbackState = "not_needed"
)

// Rollback is a statement about one moment; the account may lose the address later.
type Rollback struct {
	State     RollbackState `bson:"state"`
	Reason    Code          `bson:"reason,omitempty"`
	CheckedAt time.Time     `bson:"checked_at"`
}

// Code is a stable reason. It never carries upstream text.
type Code string

const (
	// Why a change cannot be submitted.
	CodeChangeDisabled      Code = "change_disabled"
	CodeInFlight            Code = "operation_in_flight"
	CodeRotationConflict    Code = "http_rotation_configured"
	CodePreflightBlocked    Code = "preflight_blocked"
	CodeNotRunning          Code = "instance_not_running"
	CodeNotDynamic          Code = "address_not_dynamic"
	CodeTargetMissing       Code = "target_address_missing"
	CodeTargetNotApplicable Code = "target_address_not_applicable"
	CodeTargetIsCurrent     Code = "target_address_is_current"
	CodeTargetNotOwned      Code = "target_address_not_owned"
	CodeTargetInUse         Code = "target_address_in_use"
	CodeNICUnsupported      Code = "nic_layout_unsupported"
	CodeUpstreamUnreadable  Code = "upstream_unreadable"

	// Why a change ended or needs a person.
	CodeWindowExpired        Code = "authorization_expired"
	CodePreconditionsChanged Code = "preconditions_changed"
	CodeShutdownRejected     Code = "shutdown_rejected"
	CodeShutdownNotSent      Code = "shutdown_not_sent"
	CodeShutdownTimeout      Code = "shutdown_timeout"
	CodeBindingChanged       Code = "binding_changed"
	CodeAssignRejected       Code = "assign_rejected"
	CodeAssignNotSent        Code = "assign_not_sent"
	CodeAssignUnconfirmed    Code = "assign_unconfirmed"
	CodeTargetLost           Code = "target_address_lost"
	CodeDefinitionChanged    Code = "definition_changed"
	CodeAlreadyRunning       Code = "already_running"
	CodeStartRejected        Code = "start_rejected"
	CodeStartNotSent         Code = "start_not_sent"
	CodeStartUnconfirmed     Code = "start_unconfirmed"
	CodeStoppedAgain         Code = "stopped_after_start"
	CodeAddressUnreadable    Code = "address_unreadable"
	CodeAddressUnexpected    Code = "address_unexpected"
	CodeChecksFailed         Code = "checks_failed"

	// Why the previous address can or cannot be restored.
	CodeDynamicAddress        Code = "dynamic_address_not_held"
	CodePreviousAddressHeld   Code = "previous_address_held"
	CodePreviousAddressLost   Code = "previous_address_not_held"
	CodePreviousAddressInUse  Code = "previous_address_in_use"
	CodePreviousAddressUnread Code = "previous_address_unreadable"
)

// Acknowledgement is one consequence a person must accept explicitly.
type Acknowledgement string

const (
	AckDowntime  Acknowledgement = "downtime"
	AckCost      Acknowledgement = "cost"
	AckRollback  Acknowledgement = "rollback_limits"
	AckOutOfBand Acknowledgement = "out_of_band_access"
)

// RequiredAcknowledgements must all accompany a submission.
var RequiredAcknowledgements = []Acknowledgement{AckDowntime, AckCost, AckRollback, AckOutOfBand}

// Operation is one change. It is stored in full after every step and carries no
// credential, upstream body or instance definition.
type Operation struct {
	ID             string            `bson:"id"`
	ServerID       string            `bson:"server_id"`
	Region         cloudsigma.Region `bson:"region"`
	InstanceUUID   string            `bson:"instance_uuid"`
	IdempotencyKey string            `bson:"idempotency_key"`

	Mode       Mode                      `bson:"mode"`
	PreviousIP string                    `bson:"previous_ip"`
	PrevMode   cloudsigma.AssignmentMode `bson:"previous_mode"`
	TargetIP   string                    `bson:"target_ip,omitempty"`
	ResultIP   string                    `bson:"result_ip,omitempty"`
	// Layout is the NICs and drives this change may start the instance with.
	// ObservedLayout is what the last read showed.
	Layout         string `bson:"layout"`
	ObservedLayout string `bson:"observed_layout,omitempty"`

	Actor            string            `bson:"actor"`
	Reason           string            `bson:"reason,omitempty"`
	Acknowledgements []Acknowledgement `bson:"acknowledgements"`
	AuthorizedUntil  time.Time         `bson:"authorized_until"`

	Status  Status         `bson:"status"`
	Phase   Phase          `bson:"phase"`
	Code    Code           `bson:"code,omitempty"`
	Address AddressOutcome `bson:"address"`
	// InstanceStatus is the last CloudSigma status read, with the time it was read.
	InstanceStatus string     `bson:"instance_status,omitempty"`
	ObservedAt     *time.Time `bson:"observed_at,omitempty"`
	Writes         []Write    `bson:"writes"`
	Checks         []Check    `bson:"checks"`
	Rollback       *Rollback  `bson:"rollback,omitempty"`
	// ClosedBy is who ended a change that needed attention. Code keeps the reason
	// it needed it.
	ClosedBy string `bson:"closed_by,omitempty"`

	PhaseDeadline time.Time  `bson:"phase_deadline"`
	NextRunAt     time.Time  `bson:"next_run_at"`
	CreatedAt     time.Time  `bson:"created_at"`
	UpdatedAt     time.Time  `bson:"updated_at"`
	FinishedAt    *time.Time `bson:"finished_at,omitempty"`
	// Version is the compare-and-set token of every update.
	Version int64 `bson:"version"`
}

// write returns the latest write of a kind, or nil.
func (o *Operation) write(kind WriteKind) *Write {
	for i := len(o.Writes) - 1; i >= 0; i-- {
		if o.Writes[i].Kind == kind {
			return &o.Writes[i]
		}
	}
	return nil
}

func (o *Operation) check(kind CheckKind) *Check {
	for i := range o.Checks {
		if o.Checks[i].Kind == kind {
			return &o.Checks[i]
		}
	}
	return nil
}

func (o *Operation) dispatching() *Write {
	for i := range o.Writes {
		if o.Writes[i].State == WriteDispatching {
			return &o.Writes[i]
		}
	}
	return nil
}

// CanStart reports whether a person may authorize one more start, going by the
// last status read.
func (o *Operation) CanStart() bool {
	return o.Status == StatusNeedsAttention && (o.Phase == PhaseStart || o.Phase == PhaseAwaitRunning) &&
		o.InstanceStatus == cloudsigma.InstanceStopped && o.dispatching() == nil
}

var (
	ErrNotFound            = errors.New("cloudsigma change not found")
	ErrInFlight            = errors.New("another change is in progress for this instance")
	ErrIdempotencyConflict = errors.New("idempotency key was already used for a different change")
	// ErrStale is returned when another writer updated the operation first.
	ErrStale = errors.New("the change was updated by another writer")
	// ErrNotRecoverable is returned when an operation is not in a state the
	// requested action applies to.
	ErrNotRecoverable = errors.New("the change is not in a state that allows this action")
	// ErrDefinitionChanged is returned instead of starting an instance whose NICs or
	// drives differ from what the person was shown.
	ErrDefinitionChanged = errors.New("the instance's NICs or drives have changed; review them and try again")
	ErrInvalidRequest    = errors.New("invalid change request")
)

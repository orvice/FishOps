// Package registrar manages nameserver delegation at a domain registrar.
//
// The scope is deliberately narrow: read the domains in an account, read one
// domain's nameserver set, and replace that set. A, AAAA, CNAME and every other
// record type belong to the DNS provider, not here, and are not reachable from
// this package.
//
// Two rules shape the design:
//
//   - A change is only ever applied after a human reviewed the exact difference.
//     Prepare reads the registry and returns a plan; Apply consumes that plan and
//     writes the set it recorded, never a set supplied by the caller at submit
//     time. A registry that moved in between is reported instead of overwritten.
//   - Credentials never leave the store. Nothing in this package puts a key, a
//     secret or a request header into an error message, a log line or a response;
//     remote failures are reported as a fixed message plus a classified kind.
package registrar

import (
	"errors"
	"fmt"
)

// FailureKind classifies why a registrar call failed. It is the only detail a
// caller gets beyond a fixed message, so an operator can tell a credential
// problem from a permission problem from a network problem without reading
// registrar text that may embed a request id or a domain.
type FailureKind string

const (
	FailureNone            FailureKind = ""
	FailureAuthentication  FailureKind = "authentication"
	FailurePermission      FailureKind = "permission"
	FailureNotFound        FailureKind = "not_found"
	FailureRateLimited     FailureKind = "rate_limited"
	FailureNetwork         FailureKind = "network"
	FailureUpstream        FailureKind = "upstream"
	FailureInvalidResponse FailureKind = "invalid_response"
)

// RemoteError is a classified failure of a registrar request.
//
// Error() returns a fixed sentence per kind. The registrar's own message, the
// request URL and the headers are kept off the string on purpose: they are
// readable surfaces (logs, audit rows, API responses) and a response body can
// echo request context.
type RemoteError struct {
	Kind FailureKind
	// Op names the logical operation, for example "get_nameservers".
	Op string
	// HTTPStatus is the transport status, 0 when the request never completed.
	HTTPStatus int
	// Code is the registrar's machine-readable error code, for example
	// "INVALID_API_KEYS_002". It is a stable identifier, never free text.
	Code string
}

func (e *RemoteError) Error() string {
	if e == nil {
		return "registrar request failed"
	}
	return fmt.Sprintf("%s: %s", e.Op, remoteMessage(e.Kind))
}

func remoteMessage(kind FailureKind) string {
	switch kind {
	case FailureAuthentication:
		return "the registrar rejected the stored API credentials"
	case FailurePermission:
		return "the stored API credentials are not allowed to do this"
	case FailureNotFound:
		return "the registrar does not expose this domain in the account"
	case FailureRateLimited:
		return "the registrar rate limit was reached"
	case FailureNetwork:
		return "the registrar could not be reached"
	case FailureInvalidResponse:
		return "the registrar returned a response that could not be read"
	default:
		return "the registrar returned an error"
	}
}

// AsRemote reports whether err is (or wraps) a classified registrar failure.
func AsRemote(err error) (*RemoteError, bool) {
	var remote *RemoteError
	if errors.As(err, &remote) {
		return remote, true
	}
	return nil, false
}

// Sentinel errors for local preconditions. They carry no remote detail because
// none was involved.
var (
	// ErrAccountNameRequired is returned when an account name is empty.
	ErrAccountNameRequired = errors.New("registrar account name is required")
	// ErrAccountIDRequired is returned when an account id is missing.
	ErrAccountIDRequired = errors.New("registrar account id is required")
	// ErrCredentialsRequired is returned when create has no API key or secret.
	ErrCredentialsRequired = errors.New("registrar api key and secret api key are required")
	// ErrInvalidDomain is returned for a domain that is not a plain hostname.
	ErrInvalidDomain = errors.New("invalid domain name")
	// ErrInvalidNameserver is returned for a nameserver that is not a hostname.
	ErrInvalidNameserver = errors.New("invalid nameserver hostname")
	// ErrNameserverCount is returned when the set is outside 2–12 entries.
	ErrNameserverCount = errors.New("a nameserver set must contain between 2 and 12 hostnames")
	// ErrDuplicateNameserver is returned when the same host appears twice.
	ErrDuplicateNameserver = errors.New("duplicate nameserver hostname")
	// ErrConfirmationRequired is returned when apply has no confirmation id.
	ErrConfirmationRequired = errors.New("a prepared nameserver change is required")
	// ErrConfirmationInvalid is returned when a plan is unknown, expired,
	// cancelled, already used, or was prepared by someone else.
	ErrConfirmationInvalid = errors.New("the prepared nameserver change is no longer valid; prepare it again")
)

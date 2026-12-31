package connectapi

import (
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/certmanager"
	"github.com/orvice/FishOps/internal/iphistory"
	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/objectstore"
	"github.com/orvice/FishOps/internal/registrar"
	"github.com/orvice/FishOps/internal/store"
)

// toConnectError maps store-layer errors onto Connect status codes, mirroring
// the HTTP status mapping the legacy REST API used.
func toConnectError(err error) error {
	if err == nil {
		return nil
	}
	if remote, ok := objectstore.AsRemote(err); ok {
		return connect.NewError(objectStorageRemoteCode(remote.Kind), errors.New(remote.Message()))
	}
	switch {
	case store.IsNotFound(err):
		return connect.NewError(connect.CodeNotFound, errors.New("not found"))
	case errors.Is(err, store.ErrInvalidCredentials):
		return connect.NewError(connect.CodeUnauthenticated, errors.New("invalid email or password"))
	case errors.Is(err, store.ErrGroupNameTaken), errors.Is(err, store.ErrNotifyGroupNameTaken), errors.Is(err, store.ErrDNSProviderAccountNameTaken), errors.Is(err, store.ErrCertificateIssuerNameTaken), errors.Is(err, store.ErrManagedCertificateNameTaken), errors.Is(err, store.ErrCertificateAccessTokenNameTaken):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, store.ErrInvalidGroupIDs), errors.Is(err, store.ErrInvalidNotifyGroupIDs), errors.Is(err, store.ErrInvalidServerIDs), errors.Is(err, store.ErrInvalidVisibility):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, store.ErrInvalidDNSProvider), errors.Is(err, store.ErrInvalidPropagationTimeout), errors.Is(err, certmanager.ErrTokenRequired), errors.Is(err, certmanager.ErrManagedCertificateNameRequired), errors.Is(err, certmanager.ErrInvalidDomains), errors.Is(err, certmanager.ErrTooManyDomains), errors.Is(err, certmanager.ErrInvalidKeyType), errors.Is(err, certmanager.ErrCertificateIssuerRequired), errors.Is(err, certmanager.ErrDNSAccountRequired):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, store.ErrInvalidCertificateIssuerCAType), errors.Is(err, certmanager.ErrIssuerNameRequired), errors.Is(err, certmanager.ErrIssuerEmailRequired), errors.Is(err, certmanager.ErrTermsOfServiceRequired), errors.Is(err, certmanager.ErrEABRequired), errors.Is(err, certmanager.ErrCustomDirectoryRequired), errors.Is(err, certmanager.ErrInvalidDirectoryURL), errors.Is(err, certmanager.ErrIssuerRegistrationPending), errors.Is(err, certmanager.ErrIssuerNotReady):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, certmanager.ErrIssueFieldsLocked), errors.Is(err, certmanager.ErrIssuerAccountURIRequired):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, certmanager.ErrNoActiveVersion), errors.Is(err, certmanager.ErrIssuanceOperationInFlight):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrManagedCertificateHasServerAssignments), errors.Is(err, store.ErrManagedCertificateOperationInFlight), errors.Is(err, store.ErrCertificateResourceReferenced), errors.Is(err, store.ErrVersionRevokePending):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, certmanager.ErrInvalidRevocationReason):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, certmanager.ErrCertificateNotAuthorized):
		return connect.NewError(connect.CodeNotFound, errors.New("not found"))
	case errors.Is(err, certmanager.ErrBundleNotAvailable):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrVersionRevoked):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrVersionNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, store.ErrCertificateIssuerNotRetryable):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, certmanager.ErrCloudflareTokenInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	// Registrar-side nameserver delegation. Local validation failures are client
	// errors; remote failures are mapped to the code that describes the operator's
	// next action (see registrarRemoteCode).
	case errors.Is(err, store.ErrRegistrarAccountNameTaken):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, store.ErrInvalidRegistrarProvider), errors.Is(err, registrar.ErrAccountNameRequired), errors.Is(err, registrar.ErrAccountIDRequired), errors.Is(err, registrar.ErrCredentialsRequired), errors.Is(err, registrar.ErrInvalidDomain), errors.Is(err, registrar.ErrInvalidNameserver), errors.Is(err, registrar.ErrNameserverCount), errors.Is(err, registrar.ErrDuplicateNameserver), errors.Is(err, registrar.ErrConfirmationRequired):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, registrar.ErrConfirmationInvalid):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case isRegistrarRemote(err):
		return connect.NewError(registrarRemoteCode(err), registrarRemoteMessage(err))
	case errors.Is(err, store.ErrObjectStorageBucketNameTaken):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, store.ErrObjectStorageBucketChanged):
		return connect.NewError(connect.CodeAborted, err)
	case errors.Is(err, objectstore.ErrInvalidInput), errors.Is(err, objectstore.ErrOutsideRootPrefix):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, iphistory.ErrTrackerNotFound), errors.Is(err, iphistory.ErrTrackerNotConfigured):
		return connect.NewError(connect.CodeNotFound, errors.New("server ip tracker not found"))
	case errors.Is(err, iphistory.ErrRefreshInProgress):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrInvalidDDNSHost), errors.Is(err, store.ErrInvalidServerIPInterval):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, store.ErrMcpTokenNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, store.ErrIPRotationConfirmationInvalid):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrIPRotationInFlight):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrIPRotationIdempotencyConflict):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, store.ErrIPRotationCurrentIPUnverified), errors.Is(err, store.ErrIPRotationStaleCurrentIP):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrIPRotationTransition), errors.Is(err, store.ErrIPRotationConfigConflict):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, store.ErrIPRotationConfigNotFound):
		return connect.NewError(connect.CodeNotFound, errors.New("ip rotation is not configured for this server"))
	case errors.Is(err, store.ErrIPRotationInvalidRequest), errors.Is(err, store.ErrIPRotationInlineSecret):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case err.Error() == "invalid page_token":
		return connect.NewError(connect.CodeInvalidArgument, err)
	default:
		return internalError(err)
	}
}

// internalError logs a classified error server-side and returns a generic message
// so store/driver details never reach clients.
//
// The log line deliberately carries the error's classification rather than its
// message. A client-go error's message embeds the request URL, the kubeconfig path
// and sometimes the response body, and a log line is a readable surface under
// ADR-0008 just like a response or an audit row. Logging the type keeps the entry
// useful for triage without reproducing the secret.
func internalError(err error) error {
	slog.Error("internal error", "error_class", classifyForLog(err))
	return connect.NewError(connect.CodeInternal, errors.New("internal error"))
}

// classifyForLog renders an error for a log line without its message.
//
// A Kubernetes sentinel is safe to name because its text is a constant. Anything
// else is reported by type, which identifies the layer that failed without
// reproducing a path or a response body.
func classifyForLog(err error) string {
	if err == nil {
		return "none"
	}
	switch {
	case errors.Is(err, k8s.ErrClusterAPIUnauthorized):
		return "kubernetes_unauthorized"
	case errors.Is(err, k8s.ErrClusterAPIForbidden):
		return "kubernetes_forbidden"
	case errors.Is(err, k8s.ErrClusterAPIUnavailable):
		return "kubernetes_unavailable"
	case errors.Is(err, k8s.ErrClusterAPIRejected):
		return "kubernetes_rejected"
	case errors.Is(err, k8s.ErrResourceVersionConflict):
		return "kubernetes_conflict"
	case errors.Is(err, k8s.ErrResourceNotFound):
		return "kubernetes_not_found"
	default:
		return fmt.Sprintf("%T", err)
	}
}

// isRegistrarRemote reports whether err is a classified registrar failure. The
// check is separate from the code mapping so the mapping can be exhaustive over
// the classification without an "unknown" arm that would silently fall through to
// the generic internal error.
func isRegistrarRemote(err error) bool {
	_, ok := registrar.AsRemote(err)
	return ok
}

// registrarRemoteCode maps a classified registrar failure onto a Connect code.
//
// The mapping is about the operator's next action, not about which layer failed:
// a rejected API key is a client-side fix (unauthenticated), a missing scope or
// allowlist is a permission the operator must change at the registrar, a missing
// domain is not found, and anything that is the registrar's own fault or a
// transport problem is unavailable so the console offers a retry instead of
// reporting a FishOps bug.
func registrarRemoteCode(err error) connect.Code {
	remote, _ := registrar.AsRemote(err)
	switch remote.Kind {
	case registrar.FailureAuthentication:
		return connect.CodeUnauthenticated
	case registrar.FailurePermission:
		return connect.CodePermissionDenied
	case registrar.FailureNotFound:
		return connect.CodeNotFound
	case registrar.FailureRateLimited, registrar.FailureNetwork, registrar.FailureUpstream, registrar.FailureInvalidResponse:
		return connect.CodeUnavailable
	default:
		// Unreachable for a value produced by this package's classifier; kept so a
		// future kind cannot be reported as a 500 by accident.
		return connect.CodeUnavailable
	}
}

// registrarRemoteMessage returns the classified, secret-free sentence for a
// registrar failure. It is the message the client sees, so it must never carry
// registrar text: that text can echo a request id or account state, and the fixed
// sentence plus the failure kind is enough for an operator to act.
func registrarRemoteMessage(err error) error {
	remote, ok := registrar.AsRemote(err)
	if !ok {
		return errors.New("registrar request failed")
	}
	return errors.New(remote.Error())
}

// Package objectstore browses Wasabi buckets for the admin console.
//
// It only reads. The Client interface has no method that uploads, changes or
// deletes an object, so nothing built on it can either.
//
// Object bytes are never served from the FishOps origin with their own content
// type: text previews travel as a string inside an RPC response, and images and
// downloads use presigned URLs on the Wasabi host. An HTML or SVG object therefore
// cannot run script where the console keeps its session token.
package objectstore

import (
	"errors"
	"fmt"
)

// FailureKind classifies why a storage request failed.
type FailureKind string

const (
	FailureAuthentication  FailureKind = "authentication"
	FailurePermission      FailureKind = "permission"
	FailureBucketNotFound  FailureKind = "bucket_not_found"
	FailureObjectNotFound  FailureKind = "object_not_found"
	FailureWrongRegion     FailureKind = "wrong_region"
	FailureRateLimited     FailureKind = "rate_limited"
	FailureNetwork         FailureKind = "network"
	FailureUpstream        FailureKind = "upstream"
	FailureInvalidResponse FailureKind = "invalid_response"
)

// RemoteError is a classified failure of a storage request.
//
// Error() is a fixed sentence per kind. The provider's own message and the request
// URL are left out because this string reaches API responses, audit rows and logs,
// and a presigned URL in any of them would be a usable credential.
type RemoteError struct {
	Kind FailureKind
	// Op names the logical operation, for example "list_objects".
	Op string
	// HTTPStatus is 0 when no response arrived.
	HTTPStatus int
	// Code is the provider's machine-readable code, for example "AccessDenied".
	Code string
}

func (e *RemoteError) Error() string {
	return fmt.Sprintf("%s: %s", e.Op, e.Message())
}

// Message is the sentence shown to the operator, without the internal operation
// name.
func (e *RemoteError) Message() string {
	switch e.Kind {
	case FailureAuthentication:
		return "Wasabi rejected the access key"
	case FailurePermission:
		return "the access key is not allowed to do this; it needs s3:ListBucket and s3:GetObject on the bucket"
	case FailureBucketNotFound:
		return "the bucket does not exist"
	case FailureObjectNotFound:
		return "the object does not exist"
	case FailureWrongRegion:
		return "the bucket is in a different region"
	case FailureRateLimited:
		return "Wasabi is limiting requests, try again later"
	case FailureNetwork:
		return "Wasabi could not be reached"
	case FailureInvalidResponse:
		return "Wasabi returned a response that could not be read"
	default:
		return "Wasabi returned an error"
	}
}

// AsRemote reports whether err is (or wraps) a classified storage failure.
func AsRemote(err error) (*RemoteError, bool) {
	var remote *RemoteError
	ok := errors.As(err, &remote)
	return remote, ok
}

// ErrInvalidInput is wrapped by every error caused by the request itself. Nothing
// was sent to the provider.
var ErrInvalidInput = errors.New("invalid request")

func invalidInput(message string) error {
	return &inputError{message: message}
}

type inputError struct{ message string }

func (e *inputError) Error() string { return e.message }
func (e *inputError) Unwrap() error { return ErrInvalidInput }

// ErrOutsideRootPrefix is returned when a request names a key or prefix outside the
// bucket entry's root prefix.
var ErrOutsideRootPrefix = errors.New("the path is outside the configured root prefix")

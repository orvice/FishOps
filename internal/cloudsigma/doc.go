// Package cloudsigma implements the CloudSigma Clark (crk) client for the FishOps
// PH1 IP-rotation preflight, and the few writes a controlled address change needs.
//
// Client is strictly read-only. Every write lives in ChangeTarget (writer.go),
// behind its own transport allow-list; package change decides when one is sent.
//
// # Safety boundaries
//
// Client is built so that a programming or configuration mistake cannot reach a
// CloudSigma write endpoint, cannot leak a credential, and cannot keep a raw
// upstream response:
//
//   - A binding carries only a named credential_ref. The credential itself is
//     resolved at request time from a protected source (environment variables
//     by default) and is never serialized, logged, or wrapped into an error.
//   - The region is a closed whitelist. Only Clark ("crk") maps to an endpoint;
//     a binding has no field for a custom API URL.
//   - Every request is guarded twice. The client only builds GET requests for
//     allow-listed paths, and a RoundTripper refuses anything else before a
//     connection is made. Redirects, request bodies, foreign hosts, inline URL
//     credentials, and query parameters other than pagination are rejected.
//   - Responses are decoded into a narrow projection. Fields that are not named
//     there — notably vnc_password, meta, owner, and the full body — are
//     dropped, so they cannot reach logs, JSON output, or error strings.
//   - drives/{uuid}/ and subscriptions/{id}/ are readable only with an
//     OwnedResources proof derived from the bound instance's own server detail
//     and IP listing. A resource the instance does not reference is refused
//     locally, and an endpoint the region does not serve yields
//     ErrUnsupportedEndpoint instead of a broader scan.
//
// The package never infers an IP assignment mode from inside a guest.
// Package cloudsigmatest provides the loopback httptest double used by the
// tests here and by later preflight stages.
package cloudsigma

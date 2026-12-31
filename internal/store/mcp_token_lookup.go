package store

import (
	"context"
	"errors"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// McpTokenIDResolver resolves a plaintext MCP token to the stored token id.
//
// It is a narrow optional capability rather than a Store method: the MCP
// authorization layer discovers it by type assertion, so unrelated backends and
// storetest.Memory need no change. Callers must treat a missing resolver as
// "no identity", which denies any operation that needs per-token authorization.
type McpTokenIDResolver interface {
	ResolveMcpTokenID(ctx context.Context, plaintext string) (string, error)
}

// McpTokenIdentityResolver resolves a plaintext MCP token to its stored record,
// so the Kubernetes authorization layer can read the token's k8s_permission and
// allowed_clusters without a second lookup and without ever seeing the secret
// again.
//
// Like McpTokenIDResolver this is an optional capability. A backend that does
// not implement it yields no identity, and the Kubernetes surface therefore
// denies the caller: fail-closed by construction rather than by convention.
type McpTokenIdentityResolver interface {
	ResolveMcpTokenIdentity(ctx context.Context, plaintext string) (McpToken, error)
}

var (
	_ McpTokenIDResolver       = (*MongoStore)(nil)
	_ McpTokenIdentityResolver = (*MongoStore)(nil)
)

// ResolveMcpTokenID returns the stored token id whose hash matches plaintext.
//
// It is the identity half of ValidateMcpToken: authentication already proved the
// token is live, and this maps it to the id that per-token authorizations (such
// as server_ip_refresh_grants) are keyed by. An unknown token reports
// mongo.ErrNoDocuments and never invents an identity.
func (s *MongoStore) ResolveMcpTokenID(ctx context.Context, plaintext string) (string, error) {
	if plaintext == "" {
		return "", mongo.ErrNoDocuments
	}
	var token McpToken
	err := s.mcpTokens().FindOne(ctx, bson.M{"token_hash": hashMcpToken(plaintext)}).Decode(&token)
	if err != nil {
		return "", err
	}
	return token.ID, nil
}

// ResolveMcpTokenIdentity returns the stored token record whose hash matches
// plaintext. The record never contains the plaintext secret, so it is safe to
// carry into authorization and audit code.
//
// A token document written before k8s_permission existed decodes with an empty
// value, which the Kubernetes layer treats as none. That mapping is deliberately
// left to the caller (k8s.McpTokenPermission) so this layer stays a plain read.
func (s *MongoStore) ResolveMcpTokenIdentity(ctx context.Context, plaintext string) (McpToken, error) {
	if plaintext == "" {
		return McpToken{}, mongo.ErrNoDocuments
	}
	var token McpToken
	err := s.mcpTokens().FindOne(ctx, bson.M{"token_hash": hashMcpToken(plaintext)}).Decode(&token)
	if err != nil {
		return McpToken{}, err
	}
	return token, nil
}

// ErrMcpTokenK8sPermissionInvalid reports a Kubernetes permission value the
// store refuses to persist.
var ErrMcpTokenK8sPermissionInvalid = errors.New("invalid kubernetes permission for mcp token")

// validMcpTokenK8sPermission is the closed set of persisted values. An empty
// string is rejected on write: a caller granting access must say what it grants,
// so a missing field can never look like a deliberate grant.
func validMcpTokenK8sPermission(value string) bool {
	switch value {
	case "none", "read", "write", "exec":
		return true
	default:
		return false
	}
}

// McpTokenK8sAccess is a token's whole Kubernetes grant.
type McpTokenK8sAccess struct {
	// Permission must be one of none/read/write/exec.
	Permission string
	// Clusters is the cluster allowlist. Empty means no clusters, never a wildcard.
	Clusters []string
	// JobTemplates is the Job template allowlist. Empty means no templates.
	JobTemplates []string
}

// UpdateMcpTokenK8sAccess replaces a token's Kubernetes grant. Every part is
// replaced together: granting a permission while leaving a stale list, or vice
// versa, would leave the token in a state an operator did not intend.
//
// The lists are trimmed and de-duplicated.
func (s *MongoStore) UpdateMcpTokenK8sAccess(ctx context.Context, id string, access McpTokenK8sAccess) (McpToken, error) {
	access.Permission = strings.ToLower(strings.TrimSpace(access.Permission))
	if !validMcpTokenK8sPermission(access.Permission) {
		return McpToken{}, ErrMcpTokenK8sPermissionInvalid
	}
	access.Clusters = NormalizeAllowlist(access.Clusters)
	access.JobTemplates = NormalizeAllowlist(access.JobTemplates)

	res := s.mcpTokens().FindOneAndUpdate(
		ctx,
		bson.M{"id": id},
		buildK8sAccessUpdate(access),
		k8sAccessFindOneAndUpdateOptions(),
	)
	if err := res.Err(); err != nil {
		if IsNotFound(err) {
			return McpToken{}, ErrMcpTokenNotFound
		}
		return McpToken{}, err
	}
	var token McpToken
	if err := res.Decode(&token); err != nil {
		return McpToken{}, err
	}
	return token, nil
}

// k8sAccessFindOneAndUpdateOptions returns the driver options for the token
// Kubernetes-access update.
//
// SetReturnDocument(options.After) is required, not cosmetic: the driver defaults
// to returning the document as it was *before* the update, so without it the
// caller receives the token's previous permission and cluster list even though the
// database was updated. Every other FindOneAndUpdate in this package sets it for
// the same reason.
//
// It is a named function so a unit test can assert the option directly, which is
// the only way to catch this without a live MongoDB.
func k8sAccessFindOneAndUpdateOptions() *options.FindOneAndUpdateOptionsBuilder {
	return options.FindOneAndUpdate().SetReturnDocument(options.After)
}

// buildK8sAccessUpdate builds the $set/$unset pair. An empty list is unset rather
// than stored as an empty array so a later read cannot distinguish it from a
// historical document — both mean "nothing granted", which is the safe reading.
func buildK8sAccessUpdate(access McpTokenK8sAccess) bson.M {
	set := bson.M{"k8s_permission": access.Permission}
	unset := bson.M{}
	for field, values := range map[string][]string{
		"allowed_clusters":      access.Clusters,
		"allowed_job_templates": access.JobTemplates,
	} {
		if len(values) == 0 {
			unset[field] = ""
		} else {
			set[field] = values
		}
	}
	update := bson.M{"$set": set}
	if len(unset) > 0 {
		update["$unset"] = unset
	}
	return update
}

// NormalizeAllowlist trims a grant list and drops blank and repeated entries,
// keeping the order. A list that becomes empty is nil, which grants nothing.
func NormalizeAllowlist(values []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, dup := seen[value]; dup {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

package connectapi

import (
	"context"
	"errors"
	"strings"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

func (s *Service) ListMcpTokens(ctx context.Context, _ *connect.Request[pb.ListMcpTokensRequest]) (*connect.Response[pb.ListMcpTokensResponse], error) {
	tokens, err := s.store.ListMcpTokens(ctx)
	if err != nil {
		return nil, toConnectError(err)
	}
	out := &pb.ListMcpTokensResponse{}
	for _, t := range tokens {
		out.Tokens = append(out.Tokens, mcpTokenToProto(t))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) CreateMcpToken(ctx context.Context, req *connect.Request[pb.CreateMcpTokenRequest]) (*connect.Response[pb.CreateMcpTokenResponse], error) {
	name := strings.TrimSpace(req.Msg.GetName())
	if name == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("name is required"))
	}

	// Validate the requested Kubernetes grant before the token exists, so a
	// rejected value never leaves a token behind at an unintended permission.
	access, err := s.normalizeK8sGrant(ctx, req.Msg)
	if err != nil {
		return nil, err
	}

	token, plaintext, err := s.store.CreateMcpToken(ctx, name)
	if err != nil {
		return nil, toConnectError(err)
	}
	// A grant is applied as a second step because the create call predates this
	// field. If it fails the token is removed again rather than returned at
	// "none" while the operator believes it was granted access.
	if access.Permission != "" {
		updated, err := s.store.UpdateMcpTokenK8sAccess(ctx, token.ID, access)
		if err != nil {
			if delErr := s.store.DeleteMcpToken(ctx, token.ID); delErr != nil {
				// The token exists at "none": fail closed and say so.
				return nil, connect.NewError(connect.CodeInternal, errors.New("token created without kubernetes access and could not be rolled back"))
			}
			return nil, toConnectError(err)
		}
		token = updated
	}
	recordAuditMetadata(ctx, "token_id", token.ID)
	recordAuditMetadata(ctx, "token_name", token.Name)
	recordAuditMetadata(ctx, k8s.MetadataAfter, renderK8sGrant(token))
	return connect.NewResponse(&pb.CreateMcpTokenResponse{
		Token:  mcpTokenToProto(token),
		Secret: plaintext,
	}), nil
}

func (s *Service) DeleteMcpToken(ctx context.Context, req *connect.Request[pb.DeleteMcpTokenRequest]) (*connect.Response[pb.DeleteMcpTokenResponse], error) {
	if err := s.store.DeleteMcpToken(ctx, req.Msg.GetTokenId()); err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.DeleteMcpTokenResponse{}), nil
}

// UpdateMcpTokenK8SAccess replaces a token's Kubernetes grant. The secret is not
// touched, and the MCP endpoint reads the grant on every request, so the change
// applies to the next call. It is admin-only through requiresAdmin
// (McpTokenService), so a Kubernetes viewer cannot widen its own access.
func (s *Service) UpdateMcpTokenK8SAccess(ctx context.Context, req *connect.Request[pb.UpdateMcpTokenK8SAccessRequest]) (*connect.Response[pb.UpdateMcpTokenK8SAccessResponse], error) {
	tokenID := strings.TrimSpace(req.Msg.GetTokenId())
	if tokenID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("token_id is required"))
	}
	access, err := s.normalizeK8sGrantRequired(ctx, req.Msg)
	if err != nil {
		return nil, err
	}
	// The audit row needs what the grant was, which the update does not return.
	tokens, err := s.store.ListMcpTokens(ctx)
	if err != nil {
		return nil, toConnectError(err)
	}
	for _, before := range tokens {
		if before.ID == tokenID {
			recordAuditMetadata(ctx, "token_name", before.Name)
			recordAuditMetadata(ctx, k8s.MetadataBefore, renderK8sGrant(before))
		}
	}
	token, err := s.store.UpdateMcpTokenK8sAccess(ctx, tokenID, access)
	if err != nil {
		return nil, k8sAccessUpdateError(err)
	}
	recordAuditMetadata(ctx, k8s.MetadataAfter, renderK8sGrant(token))
	return connect.NewResponse(&pb.UpdateMcpTokenK8SAccessResponse{Token: mcpTokenToProto(token)}), nil
}

// renderK8sGrant describes a token's grant for the audit log.
func renderK8sGrant(token store.McpToken) string {
	list := func(values []string) string {
		if len(values) == 0 {
			return "none"
		}
		return strings.Join(values, ",")
	}
	return "k8s_permission=" + string(k8s.McpTokenPermission(token.K8sPermission)) +
		"; allowed_clusters=" + list(token.AllowedClusters) +
		"; allowed_job_templates=" + list(token.AllowedJobTemplates)
}

// k8sGrantRequest is the grant half of the create and update requests.
type k8sGrantRequest interface {
	GetK8SPermission() string
	GetAllowedClusters() []string
	GetAllowedJobTemplates() []string
}

// normalizeK8sGrant validates an optional grant from a create request. An empty
// permission means "no grant": the token keeps the fail-closed default and the
// lists are ignored, because they grant nothing without a permission and storing
// them would be misleading.
func (s *Service) normalizeK8sGrant(ctx context.Context, req k8sGrantRequest) (store.McpTokenK8sAccess, error) {
	if strings.TrimSpace(req.GetK8SPermission()) == "" {
		return store.McpTokenK8sAccess{}, nil
	}
	return s.normalizeK8sGrantRequired(ctx, req)
}

// normalizeK8sGrantRequired validates a grant that must be present.
func (s *Service) normalizeK8sGrantRequired(ctx context.Context, req k8sGrantRequest) (store.McpTokenK8sAccess, error) {
	var none store.McpTokenK8sAccess
	invalid := func(message string) (store.McpTokenK8sAccess, error) {
		return none, connect.NewError(connect.CodeInvalidArgument, errors.New(message))
	}
	permission, err := k8s.ParsePermission(req.GetK8SPermission())
	if err != nil {
		return invalid(`k8s_permission must be "none", "read", "write" or "exec"`)
	}
	clusters := normalizeGrantList(req.GetAllowedClusters())
	templates := normalizeGrantList(req.GetAllowedJobTemplates())
	if permission != k8s.PermissionNone && len(clusters) == 0 {
		// A permission with no cluster is inert, and an operator reading the token
		// list would reasonably assume otherwise. Refuse rather than store it.
		return invalid("allowed_clusters must name at least one cluster when k8s_permission is read, write or exec")
	}
	if permission == k8s.PermissionNone && len(templates) > 0 {
		return invalid("allowed_job_templates needs k8s_permission to be at least read")
	}
	if err := s.kubernetesJobTemplates.ValidateGrant(ctx, clusters, templates); err != nil {
		if errors.Is(err, k8s.ErrJobTemplateNotFound) || errors.Is(err, k8s.ErrJobTemplateTargetMismatch) {
			return none, connect.NewError(connect.CodeInvalidArgument, err)
		}
		return none, toK8sConnectError(err)
	}
	return store.McpTokenK8sAccess{Permission: string(permission), Clusters: clusters, JobTemplates: templates}, nil
}

// normalizeGrantList trims and de-duplicates a requested allowlist.
func normalizeGrantList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, c := range raw {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

// k8sAccessUpdateError converts a store validation error for the grant fields.
func k8sAccessUpdateError(err error) error {
	if errors.Is(err, store.ErrMcpTokenK8sPermissionInvalid) {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	return toConnectError(err)
}

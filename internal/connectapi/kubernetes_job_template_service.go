package connectapi

import (
	"context"
	"fmt"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

// The KubernetesJobTemplateService handlers. They only translate and add the
// before and after values to the audit row; the manager validates and authorizes.

func (s *Service) ListKubernetesJobTemplates(ctx context.Context, _ *connect.Request[pb.ListKubernetesJobTemplatesRequest]) (*connect.Response[pb.ListKubernetesJobTemplatesResponse], error) {
	principal, err := consoleK8sPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	templates, err := s.kubernetesJobTemplates.List(ctx, principal)
	if err != nil {
		return nil, toK8sConnectError(err)
	}
	out := &pb.ListKubernetesJobTemplatesResponse{}
	for _, template := range templates {
		out.Templates = append(out.Templates, jobTemplateToProto(template))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) CreateKubernetesJobTemplate(ctx context.Context, req *connect.Request[pb.CreateKubernetesJobTemplateRequest]) (*connect.Response[pb.CreateKubernetesJobTemplateResponse], error) {
	principal, err := consoleK8sPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	created, err := s.kubernetesJobTemplates.Create(ctx, principal, jobTemplateFromProto(req.Msg.GetTemplate()))
	if err != nil {
		return nil, toK8sConnectError(err)
	}
	recordAuditMetadata(ctx, "template_id", created.ID)
	recordAuditMetadata(ctx, k8s.MetadataAfter, renderJobTemplate(created))
	return connect.NewResponse(&pb.CreateKubernetesJobTemplateResponse{Template: jobTemplateToProto(created)}), nil
}

func (s *Service) UpdateKubernetesJobTemplate(ctx context.Context, req *connect.Request[pb.UpdateKubernetesJobTemplateRequest]) (*connect.Response[pb.UpdateKubernetesJobTemplateResponse], error) {
	principal, err := consoleK8sPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := s.kubernetesJobTemplates.Update(ctx, principal, jobTemplateFromProto(req.Msg.GetTemplate()))
	if err != nil {
		return nil, toK8sConnectError(err)
	}
	recordAuditMetadata(ctx, k8s.MetadataBefore, renderJobTemplate(before))
	recordAuditMetadata(ctx, k8s.MetadataAfter, renderJobTemplate(after))
	return connect.NewResponse(&pb.UpdateKubernetesJobTemplateResponse{Template: jobTemplateToProto(after)}), nil
}

func (s *Service) DeleteKubernetesJobTemplate(ctx context.Context, req *connect.Request[pb.DeleteKubernetesJobTemplateRequest]) (*connect.Response[pb.DeleteKubernetesJobTemplateResponse], error) {
	principal, err := consoleK8sPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	deleted, err := s.kubernetesJobTemplates.Delete(ctx, principal, req.Msg.GetId())
	if err != nil {
		return nil, toK8sConnectError(err)
	}
	recordAuditMetadata(ctx, k8s.MetadataBefore, renderJobTemplate(deleted))
	return connect.NewResponse(&pb.DeleteKubernetesJobTemplateResponse{}), nil
}

// renderJobTemplate describes a template for the audit log.
func renderJobTemplate(t store.KubernetesJobTemplate) string {
	return fmt.Sprintf("name=%s; target=%s/%s; image=%s; command=%s; service_account=%s; timeout_seconds=%d; enabled=%t",
		t.Name, t.ClusterID, t.Namespace, t.Image,
		k8s.AuditCommand(append(append([]string{}, t.Command...), t.Args...)),
		t.ServiceAccountName, t.TimeoutSeconds, t.Enabled)
}

func jobTemplateFromProto(t *pb.KubernetesJobTemplate) store.KubernetesJobTemplate {
	return store.KubernetesJobTemplate{
		ID:                 t.GetId(),
		Name:               t.GetName(),
		Description:        t.GetDescription(),
		ClusterID:          t.GetClusterId(),
		Namespace:          t.GetNamespace(),
		Image:              t.GetImage(),
		Command:            t.GetCommand(),
		Args:               t.GetArgs(),
		ServiceAccountName: t.GetServiceAccountName(),
		TimeoutSeconds:     t.GetTimeoutSeconds(),
		Enabled:            t.GetEnabled(),
	}
}

func jobTemplateToProto(t store.KubernetesJobTemplate) *pb.KubernetesJobTemplate {
	return &pb.KubernetesJobTemplate{
		Id:                 t.ID,
		Name:               t.Name,
		Description:        t.Description,
		ClusterId:          t.ClusterID,
		Namespace:          t.Namespace,
		Image:              t.Image,
		Command:            t.Command,
		Args:               t.Args,
		ServiceAccountName: t.ServiceAccountName,
		TimeoutSeconds:     t.TimeoutSeconds,
		Enabled:            t.Enabled,
		CreatedAt:          timeToTS(t.CreatedAt),
		UpdatedAt:          timeToTS(t.UpdatedAt),
	}
}

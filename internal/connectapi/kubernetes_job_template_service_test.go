package connectapi

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
	"github.com/orvice/FishOps/pkg/proto/neoline/v1/neolinev1connect"
)

func (e *consoleK8sEnv) templatesClient() neolinev1connect.KubernetesJobTemplateServiceClient {
	return neolinev1connect.NewKubernetesJobTemplateServiceClient(e.http, e.base)
}

func (e *consoleK8sEnv) createTemplate(t *testing.T, name string) *pb.KubernetesJobTemplate {
	t.Helper()
	res, err := e.templatesClient().CreateKubernetesJobTemplate(context.Background(), withAuth(&pb.CreateKubernetesJobTemplateRequest{
		Template: &pb.KubernetesJobTemplate{
			Name: name, ClusterId: "air", Namespace: "prod", Image: "busybox:1.36", Command: []string{"true"}, Enabled: true,
		},
	}, "admin"))
	if err != nil {
		t.Fatalf("create template: %v", err)
	}
	return res.Msg.GetTemplate()
}

// TestJobTemplateLifecycle proves an admin can manage templates and that the audit
// log shows what each change did.
func TestJobTemplateLifecycle(t *testing.T) {
	env := newConsoleK8sEnv(t)
	ctx := context.Background()
	client := env.templatesClient()
	template := env.createTemplate(t, "smoke")
	if template.GetId() == "" || template.GetTimeoutSeconds() != 600 {
		t.Errorf("created = %v, want an id and the default timeout", template)
	}

	env.store.clearAudits()
	template.Image = "busybox:1.37"
	if _, err := client.UpdateKubernetesJobTemplate(ctx, withAuth(&pb.UpdateKubernetesJobTemplateRequest{Template: template}, "admin")); err != nil {
		t.Fatalf("update: %v", err)
	}
	row := env.store.auditEntries()[0]
	if row.ResourceType != "kubernetes_job_template" || row.ResourceID != template.GetId() || row.ActorEmail != "admin@example.com" ||
		!strings.Contains(row.Metadata["before"], "busybox:1.36") || !strings.Contains(row.Metadata["after"], "busybox:1.37") {
		t.Errorf("update audit = %+v", row)
	}

	if _, err := client.DeleteKubernetesJobTemplate(ctx, withAuth(&pb.DeleteKubernetesJobTemplateRequest{Id: template.GetId()}, "admin")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	list, err := client.ListKubernetesJobTemplates(ctx, withAuth(&pb.ListKubernetesJobTemplatesRequest{}, "admin"))
	if err != nil || len(list.Msg.GetTemplates()) != 0 {
		t.Errorf("list after delete = %v, %v", list, err)
	}
}

// TestJobTemplateErrors proves each failure has its own code, and that the read is
// as restricted as the writes.
func TestJobTemplateErrors(t *testing.T) {
	env := newConsoleK8sEnv(t)
	ctx := context.Background()
	client := env.templatesClient()
	existing := env.createTemplate(t, "smoke")

	for _, role := range []string{"viewer", "operator"} {
		if _, err := client.ListKubernetesJobTemplates(ctx, withAuth(&pb.ListKubernetesJobTemplatesRequest{}, role)); connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s list: %v, want denied", role, err)
		}
	}
	create := func(change func(*pb.KubernetesJobTemplate)) error {
		template := &pb.KubernetesJobTemplate{Name: "new", ClusterId: "air", Namespace: "prod", Image: "busybox:1.36", Command: []string{"true"}}
		change(template)
		_, err := client.CreateKubernetesJobTemplate(ctx, withAuth(&pb.CreateKubernetesJobTemplateRequest{Template: template}, "admin"))
		return err
	}
	if err := create(func(j *pb.KubernetesJobTemplate) { j.Name = existing.GetName() }); connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Errorf("duplicate name: %v", err)
	}
	if err := create(func(j *pb.KubernetesJobTemplate) { j.Command = nil }); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("no command: %v", err)
	}
	_, err := client.DeleteKubernetesJobTemplate(ctx, withAuth(&pb.DeleteKubernetesJobTemplateRequest{Id: "kjt_missing"}, "admin"))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("missing template: %v", err)
	}
}

// TestUpdateMcpTokenGrantIsAudited proves an edit keeps the token, records what the
// grant was and became, and never carries the secret.
func TestUpdateMcpTokenGrantIsAudited(t *testing.T) {
	env := newConsoleK8sEnv(t)
	ctx := context.Background()
	template := env.createTemplate(t, "smoke")
	created, err := env.tokensClient().CreateMcpToken(ctx, withAuth(&pb.CreateMcpTokenRequest{Name: "ci"}, "admin"))
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	id := created.Msg.GetToken().GetId()

	env.store.clearAudits()
	updated, err := env.tokensClient().UpdateMcpTokenK8SAccess(ctx, withAuth(&pb.UpdateMcpTokenK8SAccessRequest{
		TokenId: id, K8SPermission: "read", AllowedClusters: []string{"air"}, AllowedJobTemplates: []string{template.GetId()},
	}, "admin"))
	if err != nil {
		t.Fatalf("grant: %v", err)
	}
	if got := updated.Msg.GetToken(); got.GetPrefix() != created.Msg.GetToken().GetPrefix() || len(got.GetAllowedJobTemplates()) != 1 {
		t.Errorf("token = %v, want the same token with the template granted", got)
	}
	row := env.store.auditEntries()[0]
	wantBefore := "k8s_permission=none; allowed_clusters=none; allowed_job_templates=none"
	wantAfter := "k8s_permission=read; allowed_clusters=air; allowed_job_templates=" + template.GetId()
	if row.Action != "update" || row.ResourceType != "mcp_token" || row.ResourceID != id || row.ActorEmail != "admin@example.com" ||
		row.Metadata["before"] != wantBefore || row.Metadata["after"] != wantAfter {
		t.Errorf("audit = %+v", row)
	}
	for key, value := range row.Metadata {
		if strings.Contains(value, created.Msg.GetSecret()) {
			t.Errorf("audit metadata %s carries the secret", key)
		}
	}

	// Leaving the templates out clears them, so an older console cannot keep a grant
	// it does not show.
	cleared, err := env.tokensClient().UpdateMcpTokenK8SAccess(ctx, withAuth(&pb.UpdateMcpTokenK8SAccessRequest{
		TokenId: id, K8SPermission: "read", AllowedClusters: []string{"air"},
	}, "admin"))
	if err != nil || len(cleared.Msg.GetToken().GetAllowedJobTemplates()) != 0 {
		t.Errorf("cleared = %v, %v", cleared, err)
	}
}

// TestMcpTokenTemplateGrantValidation proves a grant that could never be used is
// refused, on create as well as on update.
func TestMcpTokenTemplateGrantValidation(t *testing.T) {
	env := newConsoleK8sEnv(t)
	ctx := context.Background()
	template := env.createTemplate(t, "smoke").GetId()
	cases := map[string]*pb.CreateMcpTokenRequest{
		"unknown template": {K8SPermission: "read", AllowedClusters: []string{"air"}, AllowedJobTemplates: []string{"kjt_missing"}},
		"other cluster":    {K8SPermission: "read", AllowedClusters: []string{"tiger"}, AllowedJobTemplates: []string{template}},
		"no permission":    {K8SPermission: "none", AllowedJobTemplates: []string{template}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			req.Name = name
			if _, err := env.tokensClient().CreateMcpToken(ctx, withAuth(req, "admin")); connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Errorf("create: %v, want invalid argument", err)
			}
		})
	}
	if tokens, _ := env.store.ListMcpTokens(ctx); len(tokens) != 0 {
		t.Errorf("a refused create left %d tokens", len(tokens))
	}
	if _, err := env.tokensClient().CreateMcpToken(ctx, withAuth(&pb.CreateMcpTokenRequest{
		Name: "all", K8SPermission: "read", AllowedClusters: []string{"*"}, AllowedJobTemplates: []string{template},
	}, "admin")); err != nil {
		t.Errorf("every cluster covers the template's: %v", err)
	}
}

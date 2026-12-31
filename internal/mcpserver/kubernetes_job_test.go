package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/store"
	"github.com/orvice/FishOps/internal/store/storetest"
)

// jobEnv is the two-cluster MCP endpoint with Jobs enabled and one approved template
// on air.
type jobEnv struct {
	*k8sEnv
	template store.KubernetesJobTemplate
}

func newJobEnv(t *testing.T) *jobEnv {
	t.Helper()
	t.Setenv("MCP_AUTH_TOKEN", "")
	t.Setenv("MCP_ALLOW_ANONYMOUS", "")
	st, jobs, registry := newK8sTestStore(), storetest.NewMemory(), newTwoClusterRegistry(t)
	template, err := k8s.NewJobTemplateManager(jobs, registry).Create(context.Background(), e2eAdminPrincipal(), store.KubernetesJobTemplate{
		Name: "smoke", ClusterID: "air", Namespace: "prod", Image: "busybox:1.36", Command: []string{"true"}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create template: %v", err)
	}
	env := newK8sEnvWithService(t, st, k8s.NewService(registry, k8s.WithAuditSink(st), k8s.WithJobStore(jobs)))
	return &jobEnv{k8sEnv: env, template: template}
}

func (e *jobEnv) grant(plaintext, permission string, templates ...string) {
	e.store.addToken(plaintext, store.McpToken{
		ID: "tok_" + plaintext, Name: plaintext, K8sPermission: permission,
		AllowedClusters: []string{"air"}, AllowedJobTemplates: templates,
	})
}

// TestMCPReadTokenDiagnosesStorage is the read-only acceptance path: a token limited
// to air can follow a claim, its mounts, its events and a Service's endpoints, and
// can neither write nor see tiger.
func TestMCPReadTokenDiagnosesStorage(t *testing.T) {
	env := newJobEnv(t)
	env.grant("mcp_reader", "read")
	session := env.client(t, "mcp_reader")
	target := func(clusterID string, extra map[string]any) map[string]any {
		args := map[string]any{"cluster_id": clusterID, "namespace": "prod", "name": "api"}
		for key, value := range extra {
			args[key] = value
		}
		return args
	}

	claim, err := callTool(t, session, getResourceToolName, target("air", map[string]any{"kind": "PersistentVolumeClaim"}))
	if err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if detail, _ := claim["persistent_volume_claim"].(map[string]any); detail["phase"] != "Bound" || detail["storage_class"] != "air-ssd" {
		t.Errorf("claim = %v", claim["persistent_volume_claim"])
	}
	if _, err := callTool(t, session, listEventsToolName, target("air", map[string]any{"kind": "PersistentVolumeClaim"})); err != nil {
		t.Errorf("claim events: %v", err)
	}
	endpoints, err := callTool(t, session, getServiceEndpointsToolName, target("air", nil))
	if err != nil || endpoints["ready"] != float64(1) || endpoints["not_ready"] != float64(1) {
		t.Errorf("endpoints = %v, %v", endpoints, err)
	}

	denied := map[string]map[string]any{
		getServiceEndpointsToolName: target("tiger", nil),
		getResourceToolName:         target("tiger", map[string]any{"kind": "PersistentVolumeClaim"}),
		listJobTemplatesToolName:    {"cluster_id": "tiger"},
		restartWorkloadToolName: {"kind": "Deployment", "target": map[string]any{
			"cluster_id": "air", "namespace": "prod", "name": "api", "resource_version": "100", "dry_run": true,
		}},
		runJobToolName: {
			"cluster_id": "air", "namespace": "prod", "template_id": env.template.ID, "idempotency_key": "k",
		},
	}
	for tool, args := range denied {
		if _, err := callTool(t, session, tool, args); err == nil || !strings.Contains(err.Error(), "token may not") {
			t.Errorf("%s: %v, want denied", tool, err)
		}
	}
}

// TestMCPPreflightThenSubmit proves the tool contract: a preflight is labelled as
// one, and the version it returns applies the same change.
func TestMCPPreflightThenSubmit(t *testing.T) {
	env := newJobEnv(t)
	env.grant("mcp_writer", "write")
	session := env.client(t, "mcp_writer")
	call := func(version string, dryRun bool) (map[string]any, error) {
		out, err := callTool(t, session, updateWorkloadImageToolName, map[string]any{
			"kind": "Deployment", "container_name": "app", "image": "air-image:v2",
			"target": map[string]any{
				"cluster_id": "air", "namespace": "prod", "name": "api", "resource_version": version, "dry_run": dryRun,
			},
		})
		outcome, _ := out["outcome"].(map[string]any)
		return outcome, err
	}
	preflight, err := call("100", true)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if preflight["stage"] != "preflight_passed" || preflight["accepted"] != false || preflight["object"] != nil || preflight["rollout"] != nil {
		t.Errorf("preflight = %v, want nothing that reads as applied", preflight)
	}
	version, _ := preflight["resource_version"].(string)
	submitted, err := call(version, false)
	if err != nil || submitted["stage"] != "accepted" || submitted["accepted"] != true {
		t.Errorf("submit = %v, %v", submitted, err)
	}
	if _, err := call(version, false); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Errorf("second submit: %v, want a conflict", err)
	}
}

// TestMCPTokenEditAppliesToTheNextCall proves a grant change needs neither a new
// token nor a new session, in both directions.
func TestMCPTokenEditAppliesToTheNextCall(t *testing.T) {
	env := newJobEnv(t)
	env.grant("mcp_ci", "none")
	session := env.client(t, "mcp_ci")
	run := func() (map[string]any, error) {
		return callTool(t, session, runJobToolName, map[string]any{
			"cluster_id": "air", "namespace": "prod", "template_id": env.template.ID, "idempotency_key": "deploy-1",
		})
	}

	if _, err := callTool(t, session, listClustersToolName, nil); err == nil {
		t.Fatal("a token without a grant listed clusters")
	}
	env.grant("mcp_ci", "exec")
	if _, err := callTool(t, session, listClustersToolName, nil); err != nil {
		t.Errorf("list clusters after the grant: %v", err)
	}
	if _, err := run(); err == nil {
		t.Error("exec alone ran a job template")
	}

	env.grant("mcp_ci", "read", env.template.ID)
	first, err := run()
	if err != nil || first["replayed"] != false || first["state"] != "pending" {
		t.Fatalf("run = %v, %v", first, err)
	}
	second, err := run()
	if err != nil || second["replayed"] != true || second["job_name"] != first["job_name"] {
		t.Errorf("second run = %v, %v, want a replay", second, err)
	}
	state, err := callTool(t, session, getJobRunToolName, map[string]any{"cluster_id": "air", "run_id": first["run_id"]})
	if err != nil || state["template_name"] != "smoke" {
		t.Errorf("job run = %v, %v", state, err)
	}

	env.grant("mcp_ci", "read")
	if _, err := run(); err == nil {
		t.Error("the template still runs after it was revoked")
	}
}

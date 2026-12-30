package mcpserver

import (
	"strings"
	"testing"

	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/store"
)

// TestMCPExecPod proves an exec token can run a command and gets the exit code as
// a result, while a write token is refused.
func TestMCPExecPod(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", "")
	t.Setenv("MCP_ALLOW_ANONYMOUS", "")
	env := newK8sEnv(t)
	env.store.addToken("mcp_exec", store.McpToken{
		ID: "tok_exec", Name: "exec", K8sPermission: "exec", AllowedClusters: []string{"air"},
	})
	args := map[string]any{
		"cluster_id": "air", "namespace": "prod", "pod_name": "api-0", "command": []string{"greet"},
	}

	out, err := callTool(t, env.client(t, "mcp_exec"), execPodToolName, args)
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if out["stdout"] != "air says hi" || out["exit_code"] != float64(3) || out["container"] != "app" {
		t.Errorf("output = %v", out)
	}

	// Tokens issued with write before exec existed must not gain it.
	if _, err := callTool(t, env.client(t, env.writeToken(t)), execPodToolName, args); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("write token: %v, want permission denied", err)
	}

	// The allowlist applies as it does to every other tool.
	args["cluster_id"] = "tiger"
	if _, err := callTool(t, env.client(t, "mcp_exec"), execPodToolName, args); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("cluster outside the allowlist: %v, want permission denied", err)
	}
}

// TestMCPExecPodErrorsAreExplained proves the exec failures reach the caller with
// their own text rather than the generic sentence.
func TestMCPExecPodErrorsAreExplained(t *testing.T) {
	for _, err := range []error{
		k8s.ErrPodExecCommandRequired, k8s.ErrPodExecTimeoutInvalid, k8s.ErrPodExecContainerNotRunning,
		k8s.ErrPodExecFailed, k8s.ErrPodExecTimeout, k8s.ErrPodExecInterrupted,
	} {
		if got := mapK8sError(err).Error(); got != err.Error() {
			t.Errorf("mapped to %q, want %q", got, err)
		}
	}
}

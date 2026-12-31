package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/orvice/FishOps/internal/k8s"
)

const execPodToolName = "k8s_exec_pod"

// registerKubernetesExecTools adds the exec tool. Like the other Kubernetes tools it
// is present whenever the domain service is wired; a token without the exec
// permission is refused when it calls the tool.
func (t *tools) registerKubernetesExecTools(srv *mcp.Server) {
	if t.kubernetes == nil {
		return
	}

	addServiceAuditedTool(srv, &mcp.Tool{
		Name: execPodToolName,
		Description: "Run one non-interactive command in a running container and return its stdout, stderr and exit code. " +
			"Requires the exec permission, which is separate from and above write. " +
			"command is an argument list, not a shell line: use [\"sh\",\"-c\",\"...\"] for pipes, globs or variables. " +
			"There is no stdin and no TTY. A non-zero exit_code is a result, not an error. stdout and stderr are each capped at 1 MiB. " +
			"timeout_seconds defaults to 30 and may not exceed 50. After a timeout or a dropped connection the command may still be " +
			"running in the container, so check before repeating anything that is not safe to run twice. " +
			"The command is written to the audit log, so do not put secrets in it.",
	}, t.execK8sPod)
}

type execK8sPodInput struct {
	ClusterID      string   `json:"cluster_id" jsonschema:"the kubernetes cluster id; required"`
	Namespace      string   `json:"namespace" jsonschema:"the pod's namespace; required"`
	PodName        string   `json:"pod_name" jsonschema:"the pod name"`
	Container      string   `json:"container,omitempty" jsonschema:"the container name; may be omitted when the pod has exactly one container"`
	Command        []string `json:"command" jsonschema:"the executable and its arguments, one per element; not run through a shell"`
	TimeoutSeconds uint32   `json:"timeout_seconds,omitempty" jsonschema:"seconds to wait for the command, 1-50, defaults to 30"`
}

type k8sExecPodOutput struct {
	PodName         string `json:"pod_name"`
	Container       string `json:"container"`
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
	DurationMs      int64  `json:"duration_ms"`
}

func (t *tools) execK8sPod(ctx context.Context, _ *mcp.CallToolRequest, in execK8sPodInput) (*mcp.CallToolResult, k8sExecPodOutput, error) {
	result, err := t.kubernetes.ExecPod(ctx, mcpK8sPrincipal(ctx), k8s.ExecPodInput{
		ClusterID:      in.ClusterID,
		Namespace:      in.Namespace,
		PodName:        in.PodName,
		Container:      in.Container,
		Command:        in.Command,
		TimeoutSeconds: in.TimeoutSeconds,
	})
	if err != nil {
		return nil, k8sExecPodOutput{}, mapK8sError(err)
	}
	return nil, k8sExecPodOutput{
		PodName:         result.PodName,
		Container:       result.Container,
		ExitCode:        result.ExitCode,
		Stdout:          result.Stdout,
		Stderr:          result.Stderr,
		StdoutTruncated: result.StdoutTruncated,
		StderrTruncated: result.StderrTruncated,
		DurationMs:      result.Duration.Milliseconds(),
	}, nil
}

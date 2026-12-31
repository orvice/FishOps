package k8s

import (
	"context"
	"errors"
)

// OperationExecPod is the audit action for running a command in a container,
// shared by the console RPC and the MCP tool.
const OperationExecPod = "exec_pod"

// ExecPodInput is one command to run in a container.
type ExecPodInput struct {
	ClusterID string
	Namespace string
	PodName   string
	Container string
	// Command is the argument vector. It is not passed through a shell.
	Command        []string
	TimeoutSeconds uint32
}

// ExecPod runs one non-interactive command in a container.
//
// The audit row records the command for every outcome, including a denial. A
// command that exits non-zero ran, so its row is accepted and carries the exit
// code. One that was given up on is "unknown" rather than "rejected", because it may
// have done its work.
func (s *Service) ExecPod(ctx context.Context, p Principal, in ExecPodInput) (PodExecResult, error) {
	result, err := s.doExecPod(ctx, p, in)
	extra := map[string]string{
		"container":     in.Container,
		MetadataCommand: AuditCommand(in.Command),
		MetadataResult:  auditResult(err),
	}
	if errors.Is(err, ErrPodExecTimeout) || errors.Is(err, ErrPodExecInterrupted) {
		extra[MetadataResult] = "unknown"
	}
	if err == nil {
		extra["container"] = result.Container
		extra["exit_code"] = AuditInt(int64(result.ExitCode))
		extra["duration_ms"] = AuditInt(result.Duration.Milliseconds())
		extra["truncated"] = AuditBool(result.StdoutTruncated || result.StderrTruncated)
	}
	entry := AuditEntry(p, AuditSubject{
		ClusterID:    in.ClusterID,
		Namespace:    in.Namespace,
		ResourceKind: string(KindPod),
		ResourceName: in.PodName,
		Operation:    OperationExecPod,
	}, err == nil, auditErrorSummary(err))
	MergeAuditMetadata(&entry, extra)
	s.saveAudit(ctx, entry)
	if err != nil {
		return PodExecResult{}, err
	}
	return result, nil
}

func (s *Service) doExecPod(ctx context.Context, p Principal, in ExecPodInput) (PodExecResult, error) {
	cluster, err := s.registry.ResolveNamespace(p, in.ClusterID, in.Namespace, PermissionExec)
	if err != nil {
		return PodExecResult{}, err
	}
	result, err := ExecPod(ctx, cluster, PodExecRequest{
		Namespace:      in.Namespace,
		PodName:        in.PodName,
		Container:      in.Container,
		Command:        in.Command,
		TimeoutSeconds: in.TimeoutSeconds,
	})
	if err != nil {
		return PodExecResult{}, translateClientError(err)
	}
	return result, nil
}

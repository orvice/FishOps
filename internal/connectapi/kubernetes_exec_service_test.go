package connectapi

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/k8s"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

// TestConsoleExecPod proves an admin can run a command and that its non-zero exit
// code comes back as a result.
func TestConsoleExecPod(t *testing.T) {
	env := newConsoleReadEnv(t)
	resp, err := env.clustersClient().ExecPod(context.Background(), withAuth(&pb.ExecPodRequest{
		ClusterId: "tiger", Namespace: "prod", PodName: "api-0", Command: []string{"greet"},
	}, "admin"))
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if resp.Msg.GetStdout() != "tiger says hi" || resp.Msg.GetExitCode() != 3 || resp.Msg.GetContainer() != "app" {
		t.Errorf("response = %v", resp.Msg)
	}
	if rows := execRows(env); len(rows) != 1 {
		t.Errorf("audit rows = %d, want 1", len(rows))
	}
}

// TestConsoleExecPodIsAdminOnly proves the roles that may read or write resources
// may not run commands, and that the refusal records what was attempted.
func TestConsoleExecPodIsAdminOnly(t *testing.T) {
	for _, role := range []string{"operator", "viewer", "iploop"} {
		t.Run(role, func(t *testing.T) {
			env := newConsoleReadEnv(t)
			_, err := env.clustersClient().ExecPod(context.Background(), withAuth(&pb.ExecPodRequest{
				ClusterId: "air", Namespace: "prod", PodName: "api-0", Container: "app", Command: []string{"cat", "/etc/shadow"},
			}, role))
			if connect.CodeOf(err) != connect.CodePermissionDenied {
				t.Fatalf("exec as %s: %v, want permission denied", role, err)
			}
			rows := execRows(env)
			if len(rows) != 1 {
				t.Fatalf("audit rows = %d, want 1", len(rows))
			}
			for key, want := range map[string]string{
				k8s.MetadataClusterID:    "air",
				k8s.MetadataNamespace:    "prod",
				k8s.MetadataResourceKind: "Pod",
				k8s.MetadataResourceName: "api-0",
				k8s.MetadataCommand:      "cat /etc/shadow",
				k8s.MetadataResult:       "rejected",
			} {
				if got := rows[0][key]; got != want {
					t.Errorf("metadata[%s] = %q, want %q", key, got, want)
				}
			}
		})
	}
}

// TestConsoleExecPodErrorCodes pins the code each exec failure is reported with.
func TestConsoleExecPodErrorCodes(t *testing.T) {
	for err, want := range map[error]connect.Code{
		k8s.ErrPodExecCommandRequired:     connect.CodeInvalidArgument,
		k8s.ErrPodExecTimeoutInvalid:      connect.CodeInvalidArgument,
		k8s.ErrPodExecContainerNotRunning: connect.CodeFailedPrecondition,
		k8s.ErrPodExecFailed:              connect.CodeFailedPrecondition,
		k8s.ErrPodExecTimeout:             connect.CodeDeadlineExceeded,
		k8s.ErrPodExecInterrupted:         connect.CodeUnavailable,
	} {
		mapped := toK8sConnectError(err)
		if connect.CodeOf(mapped) != want {
			t.Errorf("%v: code %v, want %v", err, connect.CodeOf(mapped), want)
		}
		if !strings.Contains(mapped.Error(), err.Error()) {
			t.Errorf("%v: the message was lost: %v", err, mapped)
		}
	}
}

// execRows returns the metadata of every exec audit row.
func execRows(env *consoleK8sEnv) []map[string]string {
	var rows []map[string]string
	for _, entry := range env.store.auditEntries() {
		if entry.Action == k8s.OperationExecPod {
			rows = append(rows, entry.Metadata)
		}
	}
	return rows
}

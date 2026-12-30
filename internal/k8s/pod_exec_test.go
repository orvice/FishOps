package k8s

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/k8s/k8stest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func execPrincipal() Principal {
	return Principal{Source: SourceAPI, ActorEmail: "ops@example.com", Permission: PermissionExec, AllowedClusters: []string{EveryCluster}}
}

func execInput(command ...string) ExecPodInput {
	return ExecPodInput{ClusterID: "air", Namespace: fixtureNamespace, PodName: "api-0", Command: command}
}

// overWebSocket serves every exec request over WebSocket.
func overWebSocket(outcome k8stest.Outcome) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { k8stest.ServeWebSocket(w, r, outcome) }
}

// overSPDY refuses the WebSocket GET the way RBAC does for a credential that holds
// only "create" on pods/exec, and serves the SPDY POST.
func overSPDY(outcome k8stest.Outcome) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeStatusError(w, http.StatusForbidden, "Forbidden", `cannot get resource "pods/exec"`)
			return
		}
		k8stest.ServeSPDY(w, r, outcome)
	}
}

var execTransports = map[string]func(k8stest.Outcome) http.HandlerFunc{
	"websocket": overWebSocket,
	"spdy":      overSPDY,
}

// TestExecPodReturnsOutputAndExitCode proves both transports return the streams
// separately and treat a non-zero exit as a result.
func TestExecPodReturnsOutputAndExitCode(t *testing.T) {
	for name, serve := range execTransports {
		t.Run(name, func(t *testing.T) {
			f := newDualClusterFixture(t)
			f.air.serveExec(serve(k8stest.Outcome{Stdout: "out\n", Stderr: "err\n", ExitCode: 3}))
			sink := &captureSink{}
			svc := NewService(f.reg, WithAuditSink(sink))

			result, err := svc.ExecPod(t.Context(), execPrincipal(), execInput("sh", "-c", "echo out; exit 3"))
			if err != nil {
				t.Fatalf("exec: %v", err)
			}
			if result.Stdout != "out\n" || result.Stderr != "err\n" || result.ExitCode != 3 {
				t.Errorf("result = %+v", result)
			}
			if result.Container != "app" {
				t.Errorf("container = %q, want the pod's only container", result.Container)
			}

			// The command must arrive as separate arguments, never as a shell line.
			sent := f.air.execRequests()
			if len(sent) == 0 {
				t.Fatal("no exec request reached the cluster")
			}
			last := sent[len(sent)-1]
			if got := last.URL.Query()["command"]; !slices.Equal(got, []string{"sh", "-c", "echo out; exit 3"}) {
				t.Errorf("command = %q", got)
			}
			if stdin := last.URL.Query().Get("stdin"); stdin == "true" {
				t.Error("exec must not open stdin")
			}
			if f.tiger.sawPathContaining("/exec") {
				t.Error("the exec reached the other cluster")
			}

			entries := sink.entries()
			if len(entries) != 1 {
				t.Fatalf("audit rows = %d, want 1", len(entries))
			}
			row := entries[0]
			if !row.Success || row.Action != OperationExecPod {
				t.Errorf("row = %+v", row)
			}
			for key, want := range map[string]string{
				MetadataCommand:      `sh -c "echo out; exit 3"`,
				MetadataResourceName: "api-0",
				MetadataResourceKind: string(KindPod),
				MetadataPermission:   string(PermissionExec),
				"container":          "app",
				"exit_code":          "3",
				MetadataResult:       "accepted",
			} {
				if got := row.Metadata[key]; got != want {
					t.Errorf("metadata[%s] = %q, want %q", key, got, want)
				}
			}
		})
	}
}

// TestExecPodDroppedConnectionIsNotSuccess proves a connection that ends without a
// result is an error. client-go reports the SPDY case as success on its own.
func TestExecPodDroppedConnectionIsNotSuccess(t *testing.T) {
	for name, serve := range execTransports {
		t.Run(name, func(t *testing.T) {
			f := newDualClusterFixture(t)
			f.air.serveExec(serve(k8stest.Outcome{Stdout: "partial", Drop: true}))
			_, err := NewService(f.reg).ExecPod(t.Context(), execPrincipal(), execInput("migrate"))
			if !errors.Is(err, ErrPodExecInterrupted) {
				t.Fatalf("err = %v, want ErrPodExecInterrupted", err)
			}
		})
	}
}

// TestExecPodRequiresExecPermission proves write does not include exec, and that a
// refused attempt records its command without touching the cluster.
func TestExecPodRequiresExecPermission(t *testing.T) {
	f := newDualClusterFixture(t)
	f.air.serveExec(overWebSocket(k8stest.Outcome{}))
	sink := &captureSink{}
	svc := NewService(f.reg, WithAuditSink(sink))

	_, err := svc.ExecPod(t.Context(), writerPrincipal(), execInput("cat", "/etc/passwd"))
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("write principal: %v, want ErrPermissionDenied", err)
	}
	if paths := f.air.seenPaths(); len(paths) != 0 {
		t.Errorf("a denied exec reached the cluster: %v", paths)
	}
	entries := sink.entries()
	if len(entries) != 1 || entries[0].Success {
		t.Fatalf("audit rows = %+v, want one denial", entries)
	}
	if got := entries[0].Metadata[MetadataCommand]; got != "cat /etc/passwd" {
		t.Errorf("denied command = %q", got)
	}
	if got := entries[0].Metadata[MetadataResult]; got != "rejected" {
		t.Errorf("denied result = %q", got)
	}

	// The allowlist still applies to a caller that does hold exec.
	onlyTiger := Principal{Source: SourceMCP, Permission: PermissionExec, AllowedClusters: []string{"tiger"}}
	if _, err := svc.ExecPod(t.Context(), onlyTiger, execInput("id")); !errors.Is(err, ErrPermissionDenied) {
		t.Errorf("exec outside the allowlist: %v, want ErrPermissionDenied", err)
	}
}

// TestExecPodCapsOutput proves output past the cap is dropped without losing the
// exit code, and that binary output becomes valid UTF-8.
func TestExecPodCapsOutput(t *testing.T) {
	f := newDualClusterFixture(t)
	f.air.serveExec(overWebSocket(k8stest.Outcome{
		Stdout:   strings.Repeat("x", MaxPodExecOutputBytes+5000),
		Stderr:   "bad \xff byte",
		ExitCode: 7,
	}))
	result, err := NewService(f.reg).ExecPod(t.Context(), execPrincipal(), execInput("dump"))
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if len(result.Stdout) != MaxPodExecOutputBytes || !result.StdoutTruncated {
		t.Errorf("stdout = %d bytes, truncated %v", len(result.Stdout), result.StdoutTruncated)
	}
	if result.Stderr != "bad \uFFFD byte" || result.StderrTruncated {
		t.Errorf("stderr = %q, truncated %v", result.Stderr, result.StderrTruncated)
	}
	if result.ExitCode != 7 {
		t.Errorf("exit code = %d, want 7", result.ExitCode)
	}
}

// TestExecPodTimeoutAndCancel proves a command that never ends is given up on, and
// that the two ways of giving up are told apart.
func TestExecPodTimeoutAndCancel(t *testing.T) {
	for name, serve := range execTransports {
		t.Run(name, func(t *testing.T) {
			f := newDualClusterFixture(t)
			f.air.serveExec(serve(k8stest.Outcome{Stdout: "tick\n", Hang: true}))
			sink := &captureSink{}
			svc := NewService(f.reg, WithAuditSink(sink))

			in := execInput("sleep", "infinity")
			in.TimeoutSeconds = 1
			if _, err := svc.ExecPod(t.Context(), execPrincipal(), in); !errors.Is(err, ErrPodExecTimeout) {
				t.Errorf("err = %v, want ErrPodExecTimeout", err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(200*time.Millisecond, cancel)
			if _, err := svc.ExecPod(ctx, execPrincipal(), execInput("sleep", "infinity")); !errors.Is(err, ErrPodExecInterrupted) {
				t.Errorf("cancelled: %v, want ErrPodExecInterrupted", err)
			}
			// The caller being gone must not cost the audit row, and neither row may
			// claim the command was refused.
			entries := sink.entries()
			if len(entries) != 2 {
				t.Fatalf("audit rows = %d, want 2", len(entries))
			}
			for _, entry := range entries {
				if got := entry.Metadata[MetadataResult]; got != "unknown" || entry.Success {
					t.Errorf("result = %q, success %v, want an unknown failure", got, entry.Success)
				}
			}
		})
	}
}

// TestExecPodRejectsBadRequests proves a request that cannot work is refused before
// any exec is attempted.
func TestExecPodRejectsBadRequests(t *testing.T) {
	f := newDualClusterFixture(t)
	f.air.serveExec(overWebSocket(k8stest.Outcome{}))
	f.air.addObject("/api/v1/namespaces/"+fixtureNamespace+"/pods/done", &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "done", Namespace: fixtureNamespace},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}},
		}}},
	})
	svc := NewService(f.reg)

	cases := map[string]struct {
		change func(*ExecPodInput)
		want   error
	}{
		"no command":        {func(in *ExecPodInput) { in.Command = nil }, ErrPodExecCommandRequired},
		"blank executable":  {func(in *ExecPodInput) { in.Command = []string{" ", "x"} }, ErrPodExecCommandRequired},
		"timeout too long":  {func(in *ExecPodInput) { in.TimeoutSeconds = 51 }, ErrPodExecTimeoutInvalid},
		"huge timeout":      {func(in *ExecPodInput) { in.TimeoutSeconds = 1<<32 - 1 }, ErrPodExecTimeoutInvalid},
		"no namespace":      {func(in *ExecPodInput) { in.Namespace = "" }, ErrNamespaceRequired},
		"no cluster":        {func(in *ExecPodInput) { in.ClusterID = "" }, ErrClusterIDRequired},
		"no pod name":       {func(in *ExecPodInput) { in.PodName = "" }, ErrResourceNotFound},
		"missing pod":       {func(in *ExecPodInput) { in.PodName = "gone" }, ErrResourceNotFound},
		"unknown container": {func(in *ExecPodInput) { in.Container = "nope" }, ErrContainerNotFound},
		"terminated":        {func(in *ExecPodInput) { in.PodName = "done" }, ErrPodExecContainerNotRunning},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			in := execInput("id")
			c.change(&in)
			if _, err := svc.ExecPod(t.Context(), execPrincipal(), in); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}
	if sent := f.air.execRequests(); len(sent) != 0 {
		t.Errorf("%d exec request(s) were sent", len(sent))
	}
}

// TestExecPodUpstreamFailuresAreSentinels proves a refused or failed exec names its
// class and repeats nothing the cluster said.
func TestExecPodUpstreamFailuresAreSentinels(t *testing.T) {
	const marker = "MARKER-/var/lib/kubelet"
	refuse := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeStatusError(w, status, "Refused", marker)
		}
	}
	cases := map[string]struct {
		serve http.HandlerFunc
		want  error
	}{
		"unauthorized":         {refuse(http.StatusUnauthorized), ErrClusterAPIUnauthorized},
		"rbac":                 {refuse(http.StatusForbidden), ErrClusterAPIForbidden},
		"pod vanished":         {refuse(http.StatusNotFound), ErrResourceNotFound},
		"bad request":          {refuse(http.StatusBadRequest), ErrClusterAPIRejected},
		"server error":         {refuse(http.StatusInternalServerError), ErrClusterAPIUnavailable},
		"no executable (ws)":   {overWebSocket(k8stest.Outcome{StartError: marker}), ErrPodExecFailed},
		"no executable (spdy)": {overSPDY(k8stest.Outcome{StartError: marker}), ErrPodExecFailed},
		"connection refused": {func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}, ErrClusterAPIUnavailable},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDualClusterFixture(t)
			f.air.serveExec(c.serve)
			sink := &captureSink{}
			_, err := NewService(f.reg, WithAuditSink(sink)).ExecPod(t.Context(), execPrincipal(), execInput("id"))
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if strings.Contains(err.Error(), "MARKER") || strings.Contains(sink.entries()[0].Error, "MARKER") {
				t.Errorf("the upstream message leaked: %v", err)
			}
		})
	}
}

// TestAuditCommand proves the recorded command keeps its argument boundaries and
// stays bounded.
func TestAuditCommand(t *testing.T) {
	cases := []struct {
		command []string
		want    string
	}{
		{nil, ""},
		{[]string{"ls", "-la", "/tmp"}, "ls -la /tmp"},
		{[]string{"sh", "-c", "a b\nc"}, `sh -c "a b\nc"`},
		{[]string{"echo", "", `it's`}, `echo "" "it's"`},
		{[]string{"echo", "你好"}, "echo 你好"},
		{[]string{strings.Repeat("你", 600)}, strings.Repeat("你", 500) + "…"},
	}
	for _, c := range cases {
		if got := AuditCommand(c.command); got != c.want {
			t.Errorf("AuditCommand(%q) = %q, want %q", c.command, got, c.want)
		}
	}
}

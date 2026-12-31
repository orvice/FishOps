package k8s

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/store"
	"github.com/orvice/FishOps/internal/store/storetest"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const jobsPath = "/apis/batch/v1/namespaces/" + fixtureNamespace + "/jobs"

// jobFixture is the dual-cluster fixture with one approved template on air.
type jobFixture struct {
	*dualClusterFixture
	jobs     *storetest.Memory
	sink     *captureSink
	svc      *Service
	manager  *JobTemplateManager
	template store.KubernetesJobTemplate
}

func adminPrincipalForJobs() Principal {
	return ConsolePrincipal(store.Session{UserID: "u-admin", Email: "admin@example.com", Role: store.RoleAdmin})
}

func newJobFixture(t *testing.T) *jobFixture {
	t.Helper()
	f := &jobFixture{dualClusterFixture: newDualClusterFixture(t), jobs: storetest.NewMemory(), sink: &captureSink{}}
	f.svc = NewService(f.reg, WithAuditSink(f.sink), WithJobStore(f.jobs))
	f.manager = NewJobTemplateManager(f.jobs, f.reg)
	template, err := f.manager.Create(context.Background(), adminPrincipalForJobs(), store.KubernetesJobTemplate{
		Name: "smoke", ClusterID: "air", Namespace: fixtureNamespace, Image: "busybox:1.36",
		Command: []string{"sh", "-c"}, Args: []string{"echo ok"}, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create template: %v", err)
	}
	f.template = template
	return f
}

// runner is a read token on every cluster, granted the fixture's template.
func (f *jobFixture) runner() Principal {
	return McpPrincipal(McpTokenIdentity{Name: "ci", Prefix: "mcp_ci"}, PermissionRead, []string{EveryCluster}).
		WithJobTemplates([]string{f.template.ID})
}

func (f *jobFixture) input(key string) RunJobInput {
	return RunJobInput{ClusterID: "air", Namespace: fixtureNamespace, TemplateID: f.template.ID, IdempotencyKey: key}
}

func (f *jobFixture) run(t *testing.T, key string) JobRun {
	t.Helper()
	run, err := f.svc.RunJob(context.Background(), f.runner(), f.input(key))
	if err != nil {
		t.Fatalf("run job: %v", err)
	}
	return run
}

// TestRunJobCreatesTheApprovedJob proves the Job is exactly the template, and is
// limited to one attempt without an API credential.
func TestRunJobCreatesTheApprovedJob(t *testing.T) {
	f := newJobFixture(t)
	run := f.run(t, "deploy-1")
	if run.Replayed || run.State != JobStatePending || run.Run.SubmittedAt == nil {
		t.Errorf("run = %+v, want a new pending run", run)
	}
	cluster, _ := f.reg.Get("air")
	job, err := cluster.Clientset().BatchV1().Jobs(fixtureNamespace).Get(context.Background(), run.Run.JobName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the job back: %v", err)
	}
	spec, pod := job.Spec, job.Spec.Template.Spec
	container := pod.Containers[0]
	if container.Image != "busybox:1.36" || strings.Join(container.Command, " ") != "sh -c" || strings.Join(container.Args, " ") != "echo ok" {
		t.Errorf("container = %+v, want the template's", container)
	}
	if *spec.BackoffLimit != 0 || pod.RestartPolicy != corev1.RestartPolicyNever || *spec.ActiveDeadlineSeconds != defaultJobTimeoutSeconds {
		t.Errorf("spec = %+v, want one attempt with the default timeout", spec)
	}
	if *pod.AutomountServiceAccountToken {
		t.Error("a template without a service account must not get an API credential")
	}
	entry := f.sink.last(t)
	if entry.Action != OperationRunJob || !entry.Success || entry.TokenPrefix != "mcp_ci" ||
		entry.Metadata["template_name"] != "smoke" || entry.Metadata[MetadataResourceName] != run.Run.JobName ||
		entry.Metadata[MetadataCommand] == "" || entry.Metadata[MetadataResult] != "accepted" {
		t.Errorf("audit = %+v", entry)
	}
	if len(f.tiger.createdPaths()) != 0 {
		t.Error("the job reached the wrong cluster")
	}
}

// TestRunJobIsIdempotent proves one key creates one Job, repeated or concurrent, and
// that another key creates another.
func TestRunJobIsIdempotent(t *testing.T) {
	f := newJobFixture(t)
	first := f.run(t, "deploy-1")
	second := f.run(t, "deploy-1")
	if !second.Replayed || second.Run.ID != first.Run.ID {
		t.Errorf("second = %+v, want a replay of %s", second, first.Run.ID)
	}
	if got := f.sink.last(t).Metadata[MetadataResult]; got != "replayed" {
		t.Errorf("audit result = %q, want replayed", got)
	}

	var wg sync.WaitGroup
	var fresh atomic.Int32
	for range 4 {
		wg.Go(func() {
			run, err := f.svc.RunJob(context.Background(), f.runner(), f.input("deploy-2"))
			if err != nil {
				t.Errorf("concurrent run: %v", err)
			}
			if !run.Replayed {
				fresh.Add(1)
			}
		})
	}
	wg.Wait()
	if fresh.Load() != 1 {
		t.Errorf("%d concurrent calls claim to have created the job, want 1", fresh.Load())
	}
	if created := f.air.createdPaths(); len(created) != 2 {
		t.Errorf("created %v, want one job per key", created)
	}
}

// TestRunJobNeverRecreates proves a confirmed run whose Job was cleaned up is
// reported as gone rather than run again.
func TestRunJobNeverRecreates(t *testing.T) {
	f := newJobFixture(t)
	first := f.run(t, "deploy-1")
	f.air.removeObject(jobsPath + "/" + first.Run.JobName)
	if again := f.run(t, "deploy-1"); !again.Replayed || again.State != JobStateGone {
		t.Errorf("again = %+v, want a replay in state gone", again)
	}
	if created := f.air.createdPaths(); len(created) != 1 {
		t.Errorf("created %v, want no second job", created)
	}
}

// TestRunJobRecoversAnUnconfirmedRun covers the gap between recording a run and
// learning that its Job exists.
func TestRunJobRecoversAnUnconfirmedRun(t *testing.T) {
	ctx := context.Background()

	t.Run("the cluster did not answer", func(t *testing.T) {
		f := newJobFixture(t)
		f.air.setStatus(http.StatusServiceUnavailable)
		if _, err := f.svc.RunJob(ctx, f.runner(), f.input("k")); !errors.Is(err, ErrJobRunOutcomeUnknown) {
			t.Fatalf("outage: %v, want an unknown outcome", err)
		}
		if got := f.sink.last(t); got.Success || got.Metadata[MetadataResult] != "unknown" {
			t.Errorf("audit = %+v, want unknown", got)
		}
		f.air.setStatus(0)
		if run := f.run(t, "k"); run.Replayed || len(f.air.createdPaths()) != 1 {
			t.Errorf("retry = %+v, want the job created once", run)
		}
	})

	t.Run("the job exists but was not recorded", func(t *testing.T) {
		f := newJobFixture(t)
		first := f.run(t, "k")
		f.forgetSubmission(t, first.Run, func(*store.KubernetesJobRun) {})
		if run := f.run(t, "k"); run.Run.SubmittedAt == nil || !run.Replayed || len(f.air.createdPaths()) != 1 {
			t.Errorf("retry = %+v, want the existing job confirmed", run)
		}
	})

	// The caller must not read this as a refusal: a new key would run the job twice.
	t.Run("the answer was cut off", func(t *testing.T) {
		f := newJobFixture(t)
		runID := f.runWithCutAnswer(t, "k")
		if got := f.sink.last(t); got.Success || got.Metadata[MetadataResult] != "unknown" || got.Metadata["job_run_id"] != runID {
			t.Errorf("audit = %+v, want unknown for %s", got, runID)
		}
		if state, err := f.svc.GetJobRun(ctx, readerPrincipal(), "air", runID); err != nil || state.State != JobStatePending {
			t.Errorf("lookup = %+v, %v, want the job that was created", state, err)
		}
		if run := f.run(t, "k"); !run.Replayed || len(f.air.createdPaths()) != 1 {
			t.Errorf("retry = %+v, want a replay", run)
		}
	})

	withdrawn := map[string]struct {
		withdraw func(*jobFixture) error
		want     error
	}{
		"disabled": {func(f *jobFixture) error {
			f.template.Enabled = false
			_, _, err := f.manager.Update(ctx, adminPrincipalForJobs(), f.template)
			return err
		}, ErrJobTemplateDisabled},
		"deleted": {func(f *jobFixture) error {
			_, err := f.manager.Delete(ctx, adminPrincipalForJobs(), f.template.ID)
			return err
		}, ErrJobTemplateNotFound},
	}
	for name, c := range withdrawn {
		t.Run("the template was "+name+" meanwhile", func(t *testing.T) {
			f := newJobFixture(t)
			f.runWithCutAnswer(t, "k")
			f.air.setStatus(http.StatusServiceUnavailable)
			if _, err := f.svc.RunJob(ctx, f.runner(), f.input("never-created")); !errors.Is(err, ErrJobRunOutcomeUnknown) {
				t.Fatalf("outage: %v", err)
			}
			f.air.setStatus(0)
			if err := c.withdraw(f); err != nil {
				t.Fatalf("withdraw: %v", err)
			}
			if run := f.run(t, "k"); !run.Replayed || run.State != JobStatePending {
				t.Errorf("retry = %+v, want the job that was created", run)
			}
			if _, err := f.svc.RunJob(ctx, f.runner(), f.input("never-created")); !errors.Is(err, c.want) {
				t.Errorf("retry without a job: %v, want %v", err, c.want)
			}
			if created := f.air.createdPaths(); len(created) != 1 {
				t.Errorf("created %v, want nothing from a withdrawn template", created)
			}
		})
	}

	stale := map[string]func(*store.KubernetesJobRun){
		"too old":          func(r *store.KubernetesJobRun) { r.CreatedAt = time.Now().Add(-jobRetention) },
		"template changed": func(r *store.KubernetesJobRun) { r.Template.UpdatedAt = r.Template.UpdatedAt.Add(-time.Minute) },
	}
	for name, change := range stale {
		t.Run(name, func(t *testing.T) {
			f := newJobFixture(t)
			first := f.run(t, "k")
			f.forgetSubmission(t, first.Run, change)
			// While the job is there it can still be confirmed.
			f.run(t, "k")
			f.forgetSubmission(t, first.Run, change)
			f.air.removeObject(jobsPath + "/" + first.Run.JobName)
			if _, err := f.svc.RunJob(ctx, f.runner(), f.input("k")); !errors.Is(err, ErrJobRunExpired) {
				t.Errorf("stale retry: %v, want expired", err)
			}
			if created := f.air.createdPaths(); len(created) != 1 {
				t.Errorf("created %v, want no second job", created)
			}
		})
	}
}

// runWithCutAnswer runs the template while the cluster creates the Job but breaks off
// its answer, and returns the run id the error names.
func (f *jobFixture) runWithCutAnswer(t *testing.T, key string) string {
	t.Helper()
	f.air.cutCreates = true
	_, err := f.svc.RunJob(context.Background(), f.runner(), f.input(key))
	f.air.cutCreates = false
	var unknown *JobOutcomeUnknownError
	if !errors.As(err, &unknown) || !strings.Contains(err.Error(), unknown.RunID) {
		t.Fatalf("run with a cut answer: %v, want an unknown outcome naming the run", err)
	}
	if created := f.air.createdPaths(); len(created) != 1 {
		t.Fatalf("created %v, want the job to exist", created)
	}
	return unknown.RunID
}

// forgetSubmission rewrites a run as if the process had stopped before recording
// that its Job was accepted.
func (f *jobFixture) forgetSubmission(t *testing.T, run store.KubernetesJobRun, change func(*store.KubernetesJobRun)) {
	t.Helper()
	run.SubmittedAt = nil
	change(&run)
	f.jobs.PutKubernetesJobRun(run)
}

// TestOnlyA4xxProvesAJobWasNotCreated pins which failures may be reported as a
// refusal.
func TestOnlyA4xxProvesAJobWasNotCreated(t *testing.T) {
	jobs := schema.GroupResource{Group: "batch", Resource: "jobs"}
	cases := map[string]struct {
		err  error
		want bool
	}{
		"forbidden":      {apierrors.NewForbidden(jobs, "j", nil), true},
		"invalid":        {apierrors.NewInvalid(schema.GroupKind{Kind: "Job"}, "j", nil), true},
		"throttled":      {apierrors.NewTooManyRequests("busy", 1), true},
		"internal error": {apierrors.NewInternalError(errors.New("etcd")), false},
		"timeout":        {apierrors.NewTimeoutError("slow", 1), false},
		"cut off":        {fmt.Errorf("read: %w", io.ErrUnexpectedEOF), false},
		"bad answer":     {errors.New("cannot decode"), false},
	}
	for name, c := range cases {
		if got := refusedByAPIServer(c.err); got != c.want {
			t.Errorf("%s: refused = %t, want %t", name, got, c.want)
		}
	}
}

// brokenJobStore fails with an error that names a host.
type brokenJobStore struct{ store.KubernetesJobStore }

func (brokenJobStore) GetKubernetesJobRun(context.Context, string) (store.KubernetesJobRun, error) {
	return store.KubernetesJobRun{}, errors.New("dial tcp " + leakMarker)
}

// TestJobStoreErrorsAreNotLeaked proves a database error reaches neither the caller,
// the log nor the audit row.
func TestJobStoreErrorsAreNotLeaked(t *testing.T) {
	f := newJobFixture(t)
	var logs bytes.Buffer
	svc := NewService(f.reg, WithAuditSink(f.sink), WithJobStore(brokenJobStore{f.jobs}),
		WithServiceLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	_, err := svc.RunJob(context.Background(), f.runner(), f.input("k"))
	if !errors.Is(err, ErrJobStoreUnavailable) || logs.Len() == 0 {
		t.Fatalf("run = %v, logs = %q, want a logged store failure", err, logs.String())
	}
	if seen := err.Error() + logs.String() + f.sink.last(t).Error; strings.Contains(seen, leakMarker) {
		t.Errorf("the database error leaked: %s", seen)
	}
}

// TestRunJobRefusals proves each refusal has its own error, creates nothing and is
// audited.
func TestRunJobRefusals(t *testing.T) {
	f := newJobFixture(t)
	ctx := context.Background()
	f.run(t, "used")
	disabled, err := f.manager.Create(ctx, adminPrincipalForJobs(), store.KubernetesJobTemplate{
		Name: "off", ClusterID: "air", Namespace: fixtureNamespace, Image: "busybox:1.36", Command: []string{"true"},
	})
	if err != nil {
		t.Fatalf("create disabled template: %v", err)
	}
	both := []string{f.template.ID, disabled.ID, "kjt_deleted"}
	granted := f.runner().WithJobTemplates(both)
	token := func(permission Permission, clusters ...string) Principal {
		return McpPrincipal(McpTokenIdentity{}, permission, clusters).WithJobTemplates(both)
	}

	cases := map[string]struct {
		principal Principal
		change    func(*RunJobInput)
		want      error
	}{
		"exec without a grant": {token(PermissionExec, "air").WithJobTemplates(nil), nil, ErrJobTemplateNotAllowed},
		"console admin":        {adminPrincipalForJobs(), nil, ErrJobTemplateNotAllowed},
		"unknown template":     {granted, func(in *RunJobInput) { in.TemplateID = "kjt_guess" }, ErrJobTemplateNotAllowed},
		"deleted template":     {granted, func(in *RunJobInput) { in.TemplateID = "kjt_deleted" }, ErrJobTemplateNotFound},
		"disabled template":    {granted, func(in *RunJobInput) { in.TemplateID = disabled.ID }, ErrJobTemplateDisabled},
		"no permission":        {token(PermissionNone, "air"), nil, ErrPermissionDenied},
		"other cluster token":  {token(PermissionWrite, "tiger"), nil, ErrPermissionDenied},
		"wrong cluster":        {granted, func(in *RunJobInput) { in.ClusterID = "tiger" }, ErrJobTemplateTargetMismatch},
		"wrong namespace":      {granted, func(in *RunJobInput) { in.Namespace = "kube-system" }, ErrJobTemplateTargetMismatch},
		"no key":               {granted, func(in *RunJobInput) { in.IdempotencyKey = "" }, ErrJobIdempotencyKeyInvalid},
		"unprintable key":      {granted, func(in *RunJobInput) { in.IdempotencyKey = "a\nb" }, ErrJobIdempotencyKeyInvalid},
		"key of another template": {granted, func(in *RunJobInput) {
			in.TemplateID, in.IdempotencyKey = disabled.ID, "used"
		}, ErrJobIdempotencyKeyReused},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			in := f.input("new")
			if c.change != nil {
				c.change(&in)
			}
			_, err := f.svc.RunJob(ctx, c.principal, in)
			if !errors.Is(err, c.want) {
				t.Fatalf("run: %v, want %v", err, c.want)
			}
			entry := f.sink.last(t)
			if entry.Success || entry.Error != c.want.Error() || entry.Metadata[MetadataResult] != "rejected" {
				t.Errorf("audit = %+v", entry)
			}
		})
	}
	if created := len(f.air.createdPaths()) + len(f.tiger.createdPaths()); created != 1 {
		t.Errorf("%d jobs exist, want only the first", created)
	}
}

// TestRunJobDryRun proves a preflight needs no key, stores nothing in the cluster
// or the database, and still needs the grant.
func TestRunJobDryRun(t *testing.T) {
	f := newJobFixture(t)
	in := f.input("")
	in.DryRun = true
	run, err := f.svc.RunJob(context.Background(), f.runner(), in)
	if err != nil || !run.DryRun || run.Run.ID != "" {
		t.Fatalf("dry run = %+v, %v", run, err)
	}
	if created := f.air.createdPaths(); len(created) != 0 || !f.air.sawPathContaining("dryRun=All") {
		t.Errorf("created %v, want a dry run only", created)
	}
	if got := f.sink.last(t).Metadata; got[MetadataResult] != "preflight_passed" || got[MetadataDryRun] != "true" {
		t.Errorf("audit = %+v", got)
	}
	if _, err := f.svc.RunJob(context.Background(), readerPrincipal(), in); !errors.Is(err, ErrJobTemplateNotAllowed) {
		t.Errorf("dry run without a grant: %v", err)
	}
}

// TestGetJobRunStates proves the state follows the Job, and that a failure carries
// the pod's exit code.
func TestGetJobRunStates(t *testing.T) {
	f := newJobFixture(t)
	created := f.run(t, "k").Run
	path := jobsPath + "/" + created.JobName
	pod := func(phase corev1.PodPhase, state corev1.ContainerState) corev1.Pod {
		meta := testMeta("air", fixtureNamespace, created.JobName+"-abcde")
		meta.Labels = map[string]string{jobRunLabel: created.ID}
		return corev1.Pod{ObjectMeta: meta, Status: corev1.PodStatus{
			Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: jobContainerName, State: state}},
		}}
	}
	set := func(pod corev1.Pod, conditions ...batchv1.JobCondition) {
		job := buildJob(created)
		job.Name = created.JobName
		job.Status.Conditions = conditions
		f.air.addObject(path, job)
		// The fixture's own api-0 must not be taken for the run's pod.
		foreign := corev1.Pod{ObjectMeta: podMeta("air", fixtureNamespace, "api-0")}
		f.air.addObject(listPath(KindPod, fixtureNamespace), listEnvelope("Pod", "v1", []any{foreign, pod}))
	}
	get := func(p Principal, clusterID string) (JobRun, error) {
		return f.svc.GetJobRun(context.Background(), p, clusterID, created.ID)
	}

	set(pod(corev1.PodRunning, corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}))
	if run, err := get(readerPrincipal(), "air"); err != nil || run.State != JobStateRunning || len(run.Pods) != 1 {
		t.Errorf("running = %+v, %v", run, err)
	}

	// The cluster has stopped the pod but not settled the Job yet.
	set(pod(corev1.PodFailed, corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 137}}),
		batchv1.JobCondition{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"})
	if run, err := get(readerPrincipal(), "air"); err != nil || run.State != JobStateRunning || run.Reason != "DeadlineExceeded" {
		t.Errorf("stopping = %+v, %v, want running with the reason", run, err)
	}

	set(pod(corev1.PodFailed, corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 7}}),
		batchv1.JobCondition{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "gave up"})
	run, err := get(readerPrincipal(), "air")
	if err != nil || run.State != JobStateFailed || run.Reason != "BackoffLimitExceeded" {
		t.Fatalf("failed = %+v, %v", run, err)
	}
	if got := run.Pods[0]; got.ExitCode == nil || *got.ExitCode != 7 || got.Reason != "Error" {
		t.Errorf("pod = %+v, want exit code 7", got)
	}

	set(pod(corev1.PodSucceeded, corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}),
		batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue})
	if run, err := get(readerPrincipal(), "air"); err != nil || run.State != JobStateSucceeded || *run.Pods[0].ExitCode != 0 {
		t.Errorf("succeeded = %+v, %v", run, err)
	}

	if _, err := get(readerPrincipal(), "tiger"); !errors.Is(err, ErrJobRunNotFound) {
		t.Errorf("another cluster's run: %v, want not found", err)
	}
	if _, err := get(McpPrincipal(McpTokenIdentity{}, PermissionRead, []string{"tiger"}), "air"); !errors.Is(err, ErrPermissionDenied) {
		t.Errorf("token without the cluster: %v, want denied", err)
	}
}

// TestListJobTemplatesShowsOnlyRunnableOnes proves a caller sees neither templates it
// was not granted nor ones it cannot run now.
func TestListJobTemplatesShowsOnlyRunnableOnes(t *testing.T) {
	f := newJobFixture(t)
	list := func(p Principal, clusterID string) int {
		templates, err := f.svc.ListJobTemplates(context.Background(), p, clusterID)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		return len(templates)
	}
	if got := list(f.runner(), "air"); got != 1 {
		t.Errorf("granted token sees %d, want 1", got)
	}
	if got := list(f.runner(), "tiger"); got != 0 {
		t.Errorf("tiger has %d, want 0", got)
	}
	if got := list(readerPrincipal(), "air"); got != 0 {
		t.Errorf("ungranted token sees %d, want 0", got)
	}
	f.template.Enabled = false
	if _, _, err := f.manager.Update(context.Background(), adminPrincipalForJobs(), f.template); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := list(f.runner(), "air"); got != 0 {
		t.Errorf("a disabled template is still listed: %d", got)
	}
}

// TestJobTemplateManagerIsAdminOnly proves neither a Kubernetes operator nor any MCP
// token can approve a template.
func TestJobTemplateManagerIsAdminOnly(t *testing.T) {
	f := newJobFixture(t)
	ctx := context.Background()
	operator := ConsolePrincipal(store.Session{Role: RoleK8sOperator})
	token := McpPrincipal(McpTokenIdentity{}, PermissionExec, []string{EveryCluster})
	for name, p := range map[string]Principal{"operator": operator, "token": token} {
		_, listErr := f.manager.List(ctx, p)
		_, createErr := f.manager.Create(ctx, p, f.template)
		_, _, updateErr := f.manager.Update(ctx, p, f.template)
		_, deleteErr := f.manager.Delete(ctx, p, f.template.ID)
		for _, err := range []error{listErr, createErr, updateErr, deleteErr} {
			if !errors.Is(err, ErrPermissionDenied) {
				t.Errorf("%s: %v, want denied", name, err)
			}
		}
	}
}

// TestJobTemplateValidation proves an unusable template is refused with the field at
// fault, and that an update cannot move one to another target.
func TestJobTemplateValidation(t *testing.T) {
	f := newJobFixture(t)
	ctx := context.Background()
	cases := map[string]func(*store.KubernetesJobTemplate){
		"name":                 func(j *store.KubernetesJobTemplate) { j.Name = " " },
		"cluster_id":           func(j *store.KubernetesJobTemplate) { j.ClusterID = "typo" },
		"namespace":            func(j *store.KubernetesJobTemplate) { j.Namespace = "Not/Valid" },
		"image":                func(j *store.KubernetesJobTemplate) { j.Image = "busybox rm -rf" },
		"command":              func(j *store.KubernetesJobTemplate) { j.Command = nil },
		"service_account_name": func(j *store.KubernetesJobTemplate) { j.ServiceAccountName = "Bad Name" },
		"timeout_seconds":      func(j *store.KubernetesJobTemplate) { j.TimeoutSeconds = maxJobTimeoutSeconds + 1 },
	}
	for field, change := range cases {
		t.Run(field, func(t *testing.T) {
			template := f.template
			template.Name = "other"
			change(&template)
			_, err := f.manager.Create(ctx, adminPrincipalForJobs(), template)
			if !errors.Is(err, ErrJobTemplateInvalid) || !strings.Contains(err.Error(), field) {
				t.Errorf("create: %v, want an error naming %s", err, field)
			}
		})
	}
	if _, err := f.manager.Create(ctx, adminPrincipalForJobs(), f.template); !errors.Is(err, store.ErrKubernetesJobTemplateNameTaken) {
		t.Errorf("duplicate name: %v", err)
	}
	moved := f.template
	moved.ClusterID, moved.Namespace = "tiger", "other"
	if _, after, err := f.manager.Update(ctx, adminPrincipalForJobs(), moved); err != nil || after.ClusterID != "air" || after.Namespace != fixtureNamespace {
		t.Errorf("update = %+v, %v, want the target unchanged", after, err)
	}
}

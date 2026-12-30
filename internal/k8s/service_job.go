package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/orvice/FishOps/internal/store"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Job operation names.
const (
	OperationListJobTemplates = "list_job_templates"
	OperationRunJob           = "run_job"
	OperationGetJobRun        = "get_job_run"
)

var (
	// ErrJobTemplateNotAllowed reports a caller without a grant for the template. It
	// is also the answer for a template that does not exist.
	ErrJobTemplateNotAllowed = errors.New("this token may not run this kubernetes job template")
	// ErrJobTemplateDisabled reports a template an administrator switched off.
	ErrJobTemplateDisabled = errors.New("kubernetes job template is disabled")
	// ErrJobTemplateTargetMismatch reports a template approved for another target.
	ErrJobTemplateTargetMismatch = errors.New("kubernetes job template is approved for a different cluster or namespace")
	// ErrJobIdempotencyKeyInvalid reports a missing or unusable key.
	ErrJobIdempotencyKeyInvalid = errors.New("idempotency_key is required: 1 to 128 printable characters")
	// ErrJobIdempotencyKeyReused reports a key that already ran another template.
	ErrJobIdempotencyKeyReused = errors.New("idempotency_key was already used for a different kubernetes job template")
	// ErrJobRunNotFound reports a run id that is not stored for the cluster.
	ErrJobRunNotFound = errors.New("kubernetes job run not found")
	// ErrJobRunExpired reports an unconfirmed run that must not be created any more:
	// its template has changed since, or it is old enough that the cluster may have
	// run the Job and already cleaned it up.
	ErrJobRunExpired = errors.New("this run was never confirmed and can no longer be retried; check whether it took effect, then use a new idempotency_key")
	// ErrJobRunOutcomeUnknown reports that the cluster did not answer the create.
	ErrJobRunOutcomeUnknown = errors.New("the kubernetes cluster did not confirm the job, which may or may not exist; retry with the same idempotency_key")
	// ErrJobNameConflict reports a Job with the run's name that FishOps did not
	// create for it.
	ErrJobNameConflict = errors.New("a different kubernetes job already has this run's name")
)

// Run states.
const (
	// JobStateUnconfirmed is a run whose Job was never confirmed by the cluster.
	JobStateUnconfirmed = "unconfirmed"
	JobStatePending     = "pending"
	JobStateRunning     = "running"
	JobStateSucceeded   = "succeeded"
	JobStateFailed      = "failed"
	// JobStateGone is a run whose Job is no longer in the cluster.
	JobStateGone = "gone"
	// JobStateUnknown is a run whose Job could not be read just now.
	JobStateUnknown = "unknown"
)

const (
	jobRunLabel      = "fishops.orx.me/job-run"
	jobTemplateLabel = "fishops.orx.me/job-template"
	jobContainerName = "job"

	// jobRetention is how long a finished Job stays in the cluster. It also bounds
	// retries of an unconfirmed run: within it, a Job that was created cannot have
	// been cleaned up yet, so its name still blocks a second one.
	jobRetention = 72 * time.Hour
)

// RunJobInput asks for one run of a template. The cluster and namespace must match
// the template's; they are repeated so the caller states what it is acting on.
type RunJobInput struct {
	ClusterID  string
	Namespace  string
	TemplateID string
	// IdempotencyKey identifies the request. Within a cluster and namespace, one key
	// creates at most one Job. A dry run does not use it.
	IdempotencyKey string
	DryRun         bool
}

// JobRun is a run and the state of its Job when it was read.
type JobRun struct {
	// Run is empty for a dry run, except for its template.
	Run    store.KubernetesJobRun
	DryRun bool
	// Replayed reports that the key had already been used, so nothing was created.
	Replayed bool
	State    string
	// Reason and Message explain a failed Job.
	Reason         string
	Message        string
	StartTime      *time.Time
	CompletionTime *time.Time
	Pods           []JobPod
}

// JobPod is one pod of a run. Its log is read with GetPodLogs.
type JobPod struct {
	Name   string
	Phase  string
	Reason string
	// ExitCode is nil until the container has terminated.
	ExitCode *int32
}

// ListJobTemplates returns the templates the principal may run in a cluster.
func (s *Service) ListJobTemplates(ctx context.Context, p Principal, clusterID string) ([]store.KubernetesJobTemplate, error) {
	templates, err := s.doListJobTemplates(ctx, p, clusterID)
	s.auditRead(ctx, p, OperationListJobTemplates, AuditSubject{ClusterID: clusterID}, err, nil)
	if err != nil {
		return nil, err
	}
	return templates, nil
}

func (s *Service) doListJobTemplates(ctx context.Context, p Principal, clusterID string) ([]store.KubernetesJobTemplate, error) {
	if _, err := s.registry.Resolve(p, clusterID, PermissionRead); err != nil {
		return nil, err
	}
	if s.jobs == nil {
		return nil, ErrJobsNotConfigured
	}
	templates, err := s.jobs.ListKubernetesJobTemplates(ctx)
	if err != nil {
		return nil, s.jobStoreError(err)
	}
	return slices.DeleteFunc(templates, func(template store.KubernetesJobTemplate) bool {
		return template.ClusterID != clusterID || !template.Enabled || !p.AllowsJobTemplate(template.ID)
	}), nil
}

// RunJob creates a Job from an approved template.
//
// The run is recorded before the Job is created, under an id derived from the
// idempotency key, and the Job's name is derived from that id. A repeated request
// therefore finds the record, and one that raced or crashed in between finds the
// name taken. Neither creates a second Job.
func (s *Service) RunJob(ctx context.Context, p Principal, in RunJobInput) (JobRun, error) {
	run, err := s.doRunJob(ctx, p, in)

	template := run.Run.Template
	extra := map[string]string{
		"template_id":     in.TemplateID,
		"template_name":   template.Name,
		"image":           template.Image,
		"service_account": template.ServiceAccountName,
		"job_run_id":      run.Run.ID,
		MetadataResult:    auditResult(err),
	}
	if len(template.Command) > 0 {
		extra[MetadataCommand] = AuditCommand(append(slices.Clone(template.Command), template.Args...))
	}
	switch {
	case errors.Is(err, ErrJobRunOutcomeUnknown):
		extra[MetadataResult] = "unknown"
	case run.Replayed:
		extra[MetadataResult] = "replayed"
	}
	entry := AuditEntry(p, AuditSubject{
		ClusterID:    in.ClusterID,
		Namespace:    in.Namespace,
		ResourceKind: string(KindJob),
		ResourceName: run.Run.JobName,
		Operation:    OperationRunJob,
	}, err == nil, auditErrorSummary(err))
	MergeAuditMetadata(&entry, extra)
	if in.DryRun {
		MergeAuditMetadata(&entry, dryRunMetadata(err))
	}
	s.saveAudit(ctx, entry)
	if err != nil {
		return JobRun{}, err
	}
	return run, nil
}

// doRunJob returns what it knows about the run alongside an error, so the audit row
// can name it.
func (s *Service) doRunJob(ctx context.Context, p Principal, in RunJobInput) (JobRun, error) {
	cluster, err := s.registry.ResolveNamespace(p, in.ClusterID, in.Namespace, PermissionRead)
	if err != nil {
		return JobRun{}, err
	}
	if !p.AllowsJobTemplate(in.TemplateID) {
		return JobRun{}, ErrJobTemplateNotAllowed
	}
	if s.jobs == nil {
		return JobRun{}, ErrJobsNotConfigured
	}
	client := cluster.Clientset()

	var runID string
	if !in.DryRun {
		if !validIdempotencyKey(in.IdempotencyKey) {
			return JobRun{}, ErrJobIdempotencyKeyInvalid
		}
		runID = jobRunID(in.ClusterID, in.Namespace, in.IdempotencyKey)
		existing, err := s.jobs.GetKubernetesJobRun(ctx, runID)
		if err != nil && !store.IsNotFound(err) {
			return JobRun{}, s.jobStoreError(err)
		}
		if err == nil {
			if existing.Template.ID != in.TemplateID {
				return JobRun{}, ErrJobIdempotencyKeyReused
			}
			// A confirmed run is reported even if its template has since been disabled.
			if existing.SubmittedAt != nil {
				return s.replayedJobRun(ctx, client, existing), nil
			}
		}
	}

	template, err := s.jobs.GetKubernetesJobTemplate(ctx, in.TemplateID)
	if store.IsNotFound(err) {
		return JobRun{}, ErrJobTemplateNotFound
	}
	if err != nil {
		return JobRun{}, s.jobStoreError(err)
	}
	known := JobRun{Run: store.KubernetesJobRun{Template: template}, DryRun: in.DryRun}
	if template.ClusterID != in.ClusterID || template.Namespace != in.Namespace {
		return known, ErrJobTemplateTargetMismatch
	}
	if !template.Enabled {
		return known, ErrJobTemplateDisabled
	}

	if in.DryRun {
		job := buildJob(known.Run)
		// A generated name keeps the dry run from colliding with a real run.
		job.GenerateName = "fishops-preflight-"
		_, err := client.BatchV1().Jobs(in.Namespace).Create(ctx, job, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		return known, translateClientError(err)
	}

	run, created, err := s.jobs.ClaimKubernetesJobRun(ctx, store.KubernetesJobRun{
		ID:          runID,
		Template:    template,
		JobName:     "fishops-job-" + strings.TrimPrefix(runID, jobRunIDPrefix)[:20],
		RequestedBy: p.TokenName,
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		return known, s.jobStoreError(err)
	}
	if run.Template.ID != in.TemplateID {
		return JobRun{}, ErrJobIdempotencyKeyReused
	}
	if run.SubmittedAt != nil {
		return s.replayedJobRun(ctx, client, run), nil
	}
	known.Run = run
	stale := !created && (time.Since(run.CreatedAt) >= jobRetention || !run.Template.UpdatedAt.Equal(template.UpdatedAt))
	if stale {
		err = confirmJob(ctx, client, run)
	} else {
		err = submitJob(ctx, client, run)
	}
	if err != nil {
		return known, err
	}
	now := time.Now().UTC()
	run.SubmittedAt = &now
	// The Job exists. If this write fails, the next request with the key finds the
	// Job by name and records it then.
	if err := s.jobs.MarkKubernetesJobRunSubmitted(context.WithoutCancel(ctx), run.ID, now); err != nil {
		s.logger.Error("failed to record a submitted kubernetes job", "job_run_id", run.ID, "error", err.Error())
	}
	return s.readJobRun(ctx, client, run), nil
}

// submitJob creates the run's Job, or confirms that an earlier attempt already did.
func submitJob(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun) error {
	job := buildJob(run)
	job.Name = run.JobName
	_, err := client.BatchV1().Jobs(run.Template.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return confirmJob(ctx, client, run)
	}
	return jobSubmitError(err)
}

// confirmJob checks that the run's Job exists, without creating it.
func confirmJob(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun) error {
	existing, err := client.BatchV1().Jobs(run.Template.Namespace).Get(ctx, run.JobName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return ErrJobRunExpired
	case err != nil:
		return jobSubmitError(err)
	case existing.Labels[jobRunLabel] != run.ID:
		return ErrJobNameConflict
	}
	return nil
}

func jobSubmitError(err error) error {
	err = translateClientError(err)
	if errors.Is(err, ErrClusterAPIUnavailable) {
		return ErrJobRunOutcomeUnknown
	}
	return err
}

// buildJob renders a run's template. The caller names the Job.
func buildJob(run store.KubernetesJobRun) *batchv1.Job {
	template := run.Template
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "fishops",
		jobTemplateLabel:               template.ID,
	}
	if run.ID != "" {
		labels[jobRunLabel] = run.ID
	}
	one, zero := int32(1), int32(0)
	retention := int32(jobRetention / time.Second)
	noEscalation := false
	// Without a service account of its own the Job gets no API credential.
	mountToken := template.ServiceAccountName != ""
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: template.Namespace, Labels: labels},
		Spec: batchv1.JobSpec{
			Parallelism: &one,
			Completions: &one,
			// A failed run is reported, never repeated: the command may not be safe to
			// run twice.
			BackoffLimit:            &zero,
			ActiveDeadlineSeconds:   &template.TimeoutSeconds,
			TTLSecondsAfterFinished: &retention,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					ServiceAccountName:           template.ServiceAccountName,
					AutomountServiceAccountToken: &mountToken,
					Containers: []corev1.Container{{
						Name:            jobContainerName,
						Image:           template.Image,
						Command:         template.Command,
						Args:            template.Args,
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &noEscalation},
					}},
				},
			},
		},
	}
}

// GetJobRun returns a run and the current state of its Job.
func (s *Service) GetJobRun(ctx context.Context, p Principal, clusterID, runID string) (JobRun, error) {
	run, err := s.doGetJobRun(ctx, p, clusterID, runID)
	s.auditRead(ctx, p, OperationGetJobRun, AuditSubject{
		ClusterID:    clusterID,
		Namespace:    run.Run.Template.Namespace,
		ResourceKind: string(KindJob),
		ResourceName: run.Run.JobName,
	}, err, map[string]string{"job_run_id": runID, "state": run.State})
	if err != nil {
		return JobRun{}, err
	}
	return run, nil
}

func (s *Service) doGetJobRun(ctx context.Context, p Principal, clusterID, runID string) (JobRun, error) {
	cluster, err := s.registry.Resolve(p, clusterID, PermissionRead)
	if err != nil {
		return JobRun{}, err
	}
	if s.jobs == nil {
		return JobRun{}, ErrJobsNotConfigured
	}
	run, err := s.jobs.GetKubernetesJobRun(ctx, runID)
	if err != nil && !store.IsNotFound(err) {
		return JobRun{}, s.jobStoreError(err)
	}
	// A run on another cluster is reported as missing, so an id cannot be used to
	// probe clusters the caller may not see.
	if err != nil || run.Template.ClusterID != clusterID {
		return JobRun{}, ErrJobRunNotFound
	}
	view := JobRun{Run: run}
	if err := loadJobState(ctx, cluster.Clientset(), &view); err != nil {
		return JobRun{}, translateClientError(err)
	}
	return view, nil
}

func (s *Service) replayedJobRun(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun) JobRun {
	view := s.readJobRun(ctx, client, run)
	view.Replayed = true
	return view
}

// readJobRun reads the Job's state after it was accepted. Failing to read it does
// not fail the request, which would invite a retry.
func (s *Service) readJobRun(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun) JobRun {
	view := JobRun{Run: run}
	if err := loadJobState(ctx, client, &view); err != nil {
		return JobRun{Run: run, State: JobStateUnknown}
	}
	return view
}

// loadJobState fills view with the state of its Job.
func loadJobState(ctx context.Context, client kubernetes.Interface, view *JobRun) error {
	namespace := view.Run.Template.Namespace
	job, err := client.BatchV1().Jobs(namespace).Get(ctx, view.Run.JobName, metav1.GetOptions{})
	// The label check covers a Job someone else created under the same name.
	if apierrors.IsNotFound(err) || (err == nil && job.Labels[jobRunLabel] != view.Run.ID) {
		view.State = JobStateGone
		if view.Run.SubmittedAt == nil {
			view.State = JobStateUnconfirmed
		}
		return nil
	}
	if err != nil {
		return err
	}
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: jobRunLabel + "=" + view.Run.ID})
	if err != nil {
		return err
	}

	view.State = JobStatePending
	view.StartTime = timePtrOf(job.Status.StartTime)
	view.CompletionTime = timePtrOf(job.Status.CompletionTime)
	for i := range pods.Items {
		pod := &pods.Items[i]
		// A pod that has stopped does not settle the run: only the Job's own condition
		// does, and it follows a little later.
		if pod.Status.Phase != corev1.PodPending {
			view.State = JobStateRunning
		}
		view.Pods = append(view.Pods, jobPod(pod))
	}
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			view.State = JobStateSucceeded
		case batchv1.JobFailureTarget:
			// The Job is going to fail, and its pods are still being stopped.
			view.Reason = condition.Reason
			view.Message = condition.Message
		case batchv1.JobFailed:
			view.State = JobStateFailed
			view.Reason = condition.Reason
			view.Message = condition.Message
		}
	}
	return nil
}

func jobPod(pod *corev1.Pod) JobPod {
	out := JobPod{Name: pod.Name, Phase: string(pod.Status.Phase), Reason: podProblem(pod)}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == jobContainerName && status.State.Terminated != nil {
			code := status.State.Terminated.ExitCode
			out.ExitCode = &code
		}
	}
	return out
}

const jobRunIDPrefix = "kjr_"

// jobRunID derives a run's id from its idempotency key. Hashing keeps whatever the
// caller put in the key out of labels and logs.
func jobRunID(clusterID, namespace, key string) string {
	sum := sha256.Sum256([]byte(clusterID + "\x00" + namespace + "\x00" + key))
	return jobRunIDPrefix + hex.EncodeToString(sum[:16])
}

func validIdempotencyKey(key string) bool {
	return len(key) >= 1 && len(key) <= 128 && strings.TrimSpace(key) == key &&
		!strings.ContainsFunc(key, func(r rune) bool { return !unicode.IsPrint(r) })
}

// jobStoreError logs a database failure and returns the sentinel callers may see.
func (s *Service) jobStoreError(err error) error {
	s.logger.Error("kubernetes job store failed", "error", err.Error())
	return ErrJobStoreUnavailable
}

package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
	// ErrJobRunOutcomeUnknown reports that the cluster did not say whether the Job
	// was created. It is returned as a JobOutcomeUnknownError.
	ErrJobRunOutcomeUnknown = errors.New("the kubernetes cluster did not confirm the job, which may or may not exist; retry with the same idempotency_key")
	// ErrJobNameConflict reports a Job with the run's name that FishOps did not
	// create for it.
	ErrJobNameConflict = errors.New("a different kubernetes job already has this run's name")
)

// JobOutcomeUnknownError is ErrJobRunOutcomeUnknown with the run it concerns, so the
// caller can look the run up even when it can no longer retry.
type JobOutcomeUnknownError struct{ RunID string }

func (e *JobOutcomeUnknownError) Error() string {
	return fmt.Sprintf("%s, or check run_id %s", ErrJobRunOutcomeUnknown.Error(), e.RunID)
}

func (e *JobOutcomeUnknownError) Unwrap() error { return ErrJobRunOutcomeUnknown }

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
	// Replayed reports that this call created nothing: the key's Job already existed.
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

	var prior *store.KubernetesJobRun
	runID := ""
	if !in.DryRun {
		if !validIdempotencyKey(in.IdempotencyKey) {
			return JobRun{}, ErrJobIdempotencyKeyInvalid
		}
		runID = jobRunID(in.ClusterID, in.Namespace, in.IdempotencyKey)
		found, err := s.jobs.GetKubernetesJobRun(ctx, runID)
		if err != nil && !store.IsNotFound(err) {
			return JobRun{}, s.jobStoreError(err)
		}
		if err == nil {
			if found.Template.ID != in.TemplateID {
				return JobRun{}, ErrJobIdempotencyKeyReused
			}
			if found.SubmittedAt != nil {
				return s.settledJobRun(ctx, client, found, true), nil
			}
			prior = &found
		}
	}

	template, err := s.jobs.GetKubernetesJobTemplate(ctx, in.TemplateID)
	if err != nil && !store.IsNotFound(err) {
		return JobRun{}, s.jobStoreError(err)
	}
	refusal := templateRefusal(template, err == nil, in)
	known := JobRun{Run: store.KubernetesJobRun{Template: template}, DryRun: in.DryRun}
	if prior != nil {
		known.Run = *prior
	}
	if refusal != nil {
		if prior == nil {
			return known, refusal
		}
		// No Job may be created any more, but an earlier attempt may have created this
		// one, and the caller needs to find out.
		if err := confirmJob(ctx, client, *prior); err != nil {
			if errors.Is(err, ErrJobRunExpired) {
				err = refusal
			}
			return known, err
		}
		return s.settledJobRun(ctx, client, *prior, true), nil
	}

	if in.DryRun {
		job := buildJob(known.Run)
		// A generated name keeps the dry run from colliding with a real run.
		job.GenerateName = "fishops-preflight-"
		_, err := client.BatchV1().Jobs(in.Namespace).Create(ctx, job, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		return known, translateClientError(err)
	}

	run, claimed, err := s.jobs.ClaimKubernetesJobRun(ctx, store.KubernetesJobRun{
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
		return s.settledJobRun(ctx, client, run, true), nil
	}
	known.Run = run
	created := false
	if !claimed && (time.Since(run.CreatedAt) >= jobRetention || !run.Template.UpdatedAt.Equal(template.UpdatedAt)) {
		err = confirmJob(ctx, client, run)
	} else {
		created, err = submitJob(ctx, client, run)
	}
	if err != nil {
		return known, err
	}
	return s.settledJobRun(ctx, client, run, !created), nil
}

// templateRefusal returns why a template may not run now, or nil.
func templateRefusal(template store.KubernetesJobTemplate, exists bool, in RunJobInput) error {
	switch {
	case !exists:
		return ErrJobTemplateNotFound
	case template.ClusterID != in.ClusterID || template.Namespace != in.Namespace:
		return ErrJobTemplateTargetMismatch
	case !template.Enabled:
		return ErrJobTemplateDisabled
	}
	return nil
}

// settledJobRun reports a run whose Job is known to exist or to have existed,
// recording that if it was not recorded yet. replayed says that this call did not
// create the Job.
//
// Failing to read the Job's state does not fail the request, which would invite a
// retry.
func (s *Service) settledJobRun(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun, replayed bool) JobRun {
	if run.SubmittedAt == nil {
		now := time.Now().UTC()
		run.SubmittedAt = &now
		// If this write fails, the next request with the key finds the Job by name and
		// records it then.
		if err := s.jobs.MarkKubernetesJobRunSubmitted(context.WithoutCancel(ctx), run.ID, now); err != nil {
			s.logger.Error("failed to record a submitted kubernetes job", "job_run_id", run.ID, "error_class", errorClass(err))
		}
	}
	view := JobRun{Run: run}
	if err := loadJobState(ctx, client, &view); err != nil {
		view = JobRun{Run: run, State: JobStateUnknown}
	}
	view.Replayed = replayed
	return view
}

// submitJob creates the run's Job and reports whether this call did it. A Job that
// is already there came from an earlier attempt or a concurrent one.
func submitJob(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun) (created bool, err error) {
	job := buildJob(run)
	job.Name = run.JobName
	_, err = client.BatchV1().Jobs(run.Template.Namespace).Create(ctx, job, metav1.CreateOptions{})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsAlreadyExists(err):
		return false, confirmJob(ctx, client, run)
	case refusedByAPIServer(err):
		return false, translateClientError(err)
	}
	return false, &JobOutcomeUnknownError{RunID: run.ID}
}

// confirmJob checks that the run's Job exists, without creating it.
func confirmJob(ctx context.Context, client kubernetes.Interface, run store.KubernetesJobRun) error {
	existing, err := client.BatchV1().Jobs(run.Template.Namespace).Get(ctx, run.JobName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return ErrJobRunExpired
	case err != nil:
		// Failing to look says nothing about whether the Job is there.
		return &JobOutcomeUnknownError{RunID: run.ID}
	case existing.Labels[jobRunLabel] != run.ID:
		return ErrJobNameConflict
	}
	return nil
}

// refusedByAPIServer reports whether err proves that a create did not happen. Only a
// 4xx answer does. A dropped connection, a response cut off halfway or a 5xx can all
// follow a create that succeeded, and calling those a refusal would invite the
// caller to run the Job again under a new key.
func refusedByAPIServer(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	code := status.Status().Code
	return code >= 400 && code < 500 && !apierrors.IsTimeout(err)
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
	s.logger.Error("kubernetes job store failed", "error_class", errorClass(err))
	return ErrJobStoreUnavailable
}

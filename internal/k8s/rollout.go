package k8s

import (
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// Rollout verdicts.
const (
	rolloutComplete   = "complete"
	rolloutInProgress = "in_progress"
	rolloutFailed     = "failed"
)

// rolloutProgress is what a rollout verdict is derived from.
type rolloutProgress struct {
	generation         int64
	observedGeneration int64
	desired            int32
	// total counts every pod the workload has, old and new.
	total     int32
	updated   int32
	ready     int32
	available int32
}

// verdict reports whether the rollout has converged.
//
// The generation is checked first. Until the controller has observed the current
// spec its counters still describe the previous one, so a workload that was
// healthy before an update would otherwise look complete right after it.
func (p rolloutProgress) verdict() string {
	if p.observedGeneration < p.generation ||
		p.total != p.desired || p.updated < p.desired ||
		p.ready < p.desired || p.available < p.desired {
		return rolloutInProgress
	}
	return rolloutComplete
}

// deploymentRollout is the only verdict that can be "failed": a Deployment reports
// when it stopped making progress. The other kinds never give up, so their failures
// show up as the reason on their pods.
func deploymentRollout(obj *appsv1.Deployment) string {
	if obj.Status.ObservedGeneration >= obj.Generation {
		for _, condition := range obj.Status.Conditions {
			if condition.Type == appsv1.DeploymentProgressing && condition.Status == corev1.ConditionFalse &&
				condition.Reason == "ProgressDeadlineExceeded" {
				return rolloutFailed
			}
		}
	}
	return rolloutProgress{
		generation:         obj.Generation,
		observedGeneration: obj.Status.ObservedGeneration,
		desired:            int32OrZero(obj.Spec.Replicas),
		total:              obj.Status.Replicas,
		updated:            obj.Status.UpdatedReplicas,
		ready:              obj.Status.ReadyReplicas,
		available:          obj.Status.AvailableReplicas,
	}.verdict()
}

func statefulSetRollout(obj *appsv1.StatefulSet) string {
	return rolloutProgress{
		generation:         obj.Generation,
		observedGeneration: obj.Status.ObservedGeneration,
		desired:            int32OrZero(obj.Spec.Replicas),
		total:              obj.Status.Replicas,
		updated:            obj.Status.UpdatedReplicas,
		ready:              obj.Status.ReadyReplicas,
		available:          obj.Status.AvailableReplicas,
	}.verdict()
}

func daemonSetRollout(obj *appsv1.DaemonSet) string {
	desired := obj.Status.DesiredNumberScheduled
	return rolloutProgress{
		generation:         obj.Generation,
		observedGeneration: obj.Status.ObservedGeneration,
		desired:            desired,
		total:              desired,
		updated:            obj.Status.UpdatedNumberScheduled,
		ready:              obj.Status.NumberReady,
		available:          obj.Status.NumberAvailable,
	}.verdict()
}

// podProblem returns why a pod is not healthy, or "".
func podProblem(pod *corev1.Pod) string {
	// Set for a pod the node evicted or rejected.
	if pod.Status.Reason != "" {
		return pod.Status.Reason
	}
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, status := range statuses {
			waiting, terminated := status.State.Waiting, status.State.Terminated
			switch {
			// These two are how every pod starts.
			case waiting != nil && waiting.Reason != "ContainerCreating" && waiting.Reason != "PodInitializing":
				return waiting.Reason
			case terminated != nil && terminated.ExitCode != 0:
				return terminated.Reason
			}
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
			return condition.Reason
		}
	}
	return ""
}

func deploymentConditions(conditions []appsv1.DeploymentCondition) []Condition {
	var out []Condition
	for _, c := range conditions {
		out = append(out, Condition{Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message})
	}
	return out
}

func statefulSetConditions(conditions []appsv1.StatefulSetCondition) []Condition {
	var out []Condition
	for _, c := range conditions {
		out = append(out, Condition{Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message})
	}
	return out
}

func daemonSetConditions(conditions []appsv1.DaemonSetCondition) []Condition {
	var out []Condition
	for _, c := range conditions {
		out = append(out, Condition{Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message})
	}
	return out
}

func jobConditions(conditions []batchv1.JobCondition) []Condition {
	var out []Condition
	for _, c := range conditions {
		out = append(out, Condition{Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message})
	}
	return out
}

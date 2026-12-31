package k8s

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestDeploymentRolloutVerdict covers each reason a rollout is not complete.
func TestDeploymentRolloutVerdict(t *testing.T) {
	converged := appsv1.DeploymentStatus{
		ObservedGeneration: 2, Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3,
	}
	stalled := []appsv1.DeploymentCondition{{
		Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
	}}
	cases := map[string]struct {
		desired int32
		change  func(*appsv1.DeploymentStatus)
		want    string
	}{
		"converged":                      {3, func(*appsv1.DeploymentStatus) {}, "complete"},
		"spec not observed yet":          {3, func(s *appsv1.DeploymentStatus) { s.ObservedGeneration = 1 }, "in_progress"},
		"old pods remain":                {3, func(s *appsv1.DeploymentStatus) { s.Replicas = 4 }, "in_progress"},
		"new pods missing":               {3, func(s *appsv1.DeploymentStatus) { s.UpdatedReplicas = 2 }, "in_progress"},
		"not available":                  {3, func(s *appsv1.DeploymentStatus) { s.AvailableReplicas = 2 }, "in_progress"},
		"stalled":                        {3, func(s *appsv1.DeploymentStatus) { s.ReadyReplicas = 0; s.Conditions = stalled }, "failed"},
		"stalled before the latest spec": {3, func(s *appsv1.DeploymentStatus) { s.ObservedGeneration = 1; s.Conditions = stalled }, "in_progress"},
		"scaling to zero":                {0, func(*appsv1.DeploymentStatus) {}, "in_progress"},
		"scaled to zero":                 {0, func(s *appsv1.DeploymentStatus) { *s = appsv1.DeploymentStatus{ObservedGeneration: 2} }, "complete"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			obj := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Generation: 2}, Status: converged}
			obj.Spec.Replicas = &c.desired
			c.change(&obj.Status)
			if got := deploymentRollout(obj); got != c.want {
				t.Errorf("verdict = %q, want %q", got, c.want)
			}
		})
	}
}

// TestPodProblem proves a stuck pod names its reason and a starting or finished one
// does not look broken.
func TestPodProblem(t *testing.T) {
	waiting := func(reason string) corev1.ContainerState {
		return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
	}
	exited := func(reason string, code int32) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: code}}
	}
	container := func(state corev1.ContainerState) corev1.PodStatus {
		return corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: state}}}
	}
	cases := map[string]struct {
		status corev1.PodStatus
		want   string
	}{
		"crash loop": {container(waiting("CrashLoopBackOff")), "CrashLoopBackOff"},
		"starting":   {container(waiting("ContainerCreating")), ""},
		"failed":     {container(exited("Error", 1)), "Error"},
		"finished":   {container(exited("Completed", 0)), ""},
		"init container": {corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{{State: waiting("ImagePullBackOff")}},
			ContainerStatuses:     []corev1.ContainerStatus{{State: waiting("PodInitializing")}},
		}, "ImagePullBackOff"},
		"unschedulable": {corev1.PodStatus{Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
		}}}, "Unschedulable"},
		"evicted": {corev1.PodStatus{Reason: "Evicted"}, "Evicted"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := podProblem(&corev1.Pod{Status: c.status}); got != c.want {
				t.Errorf("problem = %q, want %q", got, c.want)
			}
		})
	}
}

package k8s

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
)

func volumeClaimSummary(obj *corev1.PersistentVolumeClaim) ResourceSummary {
	summary := summaryBase(KindPersistentVolumeClaim, obj.ObjectMeta)
	summary.Status = string(obj.Status.Phase)
	return summary
}

func volumeClaimResource(obj *corev1.PersistentVolumeClaim) Resource {
	detail := &PersistentVolumeClaimDetail{
		Phase:        string(obj.Status.Phase),
		StorageClass: stringPtrOf(obj.Spec.StorageClassName),
		VolumeName:   obj.Spec.VolumeName,
	}
	if obj.Spec.VolumeMode != nil {
		detail.VolumeMode = string(*obj.Spec.VolumeMode)
	}
	for _, mode := range obj.Spec.AccessModes {
		detail.AccessModes = append(detail.AccessModes, string(mode))
	}
	if storage, ok := obj.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		detail.RequestedStorage = storage.String()
	}
	if storage, ok := obj.Status.Capacity[corev1.ResourceStorage]; ok {
		detail.CapacityStorage = storage.String()
	}
	for _, c := range obj.Status.Conditions {
		detail.Conditions = append(detail.Conditions, Condition{
			Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message,
		})
	}
	return Resource{
		Summary:               volumeClaimSummary(obj),
		Annotations:           filterAnnotations(obj.Annotations),
		PersistentVolumeClaim: detail,
	}
}

// podsMountingClaim lists the pods in a namespace that use a claim. A claim does
// not record its users, so the pods are searched.
func podsMountingClaim(ctx context.Context, client kubernetes.Interface, namespace, claim string) ([]ResourceSummary, error) {
	list, err := client.CoreV1().Pods(namespace).List(ctx, listOptions())
	if err != nil {
		return nil, err
	}
	var out []ResourceSummary
	for i := range list.Items {
		pod := &list.Items[i]
		for _, used := range volumeClaims(pod.Spec, pod.Name) {
			if used.ClaimName == claim {
				out = append(out, podSummary(pod))
				break
			}
		}
	}
	sortSummaries(out)
	return out, nil
}

// volumeClaims lists the persistent volume claims a pod spec uses and where each
// container mounts them. podName names the pod, or stands in for it in a template,
// because a generic ephemeral volume's claim is named after its pod.
func volumeClaims(spec corev1.PodSpec, podName string) []VolumeClaim {
	var out []VolumeClaim
	for _, volume := range spec.Volumes {
		claim := VolumeClaim{VolumeName: volume.Name}
		switch {
		case volume.PersistentVolumeClaim != nil:
			claim.ClaimName = volume.PersistentVolumeClaim.ClaimName
			claim.ReadOnly = volume.PersistentVolumeClaim.ReadOnly
		case volume.Ephemeral != nil:
			claim.ClaimName = podName + "-" + volume.Name
			claim.Generated = true
		default:
			continue
		}
		claim.Mounts = volumeMounts(spec, volume.Name, claim.ReadOnly)
		out = append(out, claim)
	}
	return out
}

// statefulSetVolumeClaims adds the claims a StatefulSet creates for each replica.
// They are declared beside the pod template, which only mounts them by name.
func statefulSetVolumeClaims(obj *appsv1.StatefulSet) []VolumeClaim {
	spec := obj.Spec.Template.Spec
	out := volumeClaims(spec, "{pod}")
	for _, template := range obj.Spec.VolumeClaimTemplates {
		out = append(out, VolumeClaim{
			VolumeName: template.Name,
			ClaimName:  template.Name + "-" + obj.Name + "-{ordinal}",
			Generated:  true,
			Mounts:     volumeMounts(spec, template.Name, false),
		})
	}
	return out
}

func volumeMounts(spec corev1.PodSpec, volume string, volumeReadOnly bool) []VolumeMount {
	var out []VolumeMount
	for _, containers := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for _, container := range containers {
			for _, mount := range container.VolumeMounts {
				if mount.Name == volume {
					out = append(out, VolumeMount{
						Container: container.Name,
						MountPath: mount.MountPath,
						SubPath:   mount.SubPath,
						ReadOnly:  mount.ReadOnly || volumeReadOnly,
					})
				}
			}
			for _, device := range container.VolumeDevices {
				if device.Name == volume {
					out = append(out, VolumeMount{
						Container: container.Name,
						MountPath: device.DevicePath,
						ReadOnly:  volumeReadOnly,
						Device:    true,
					})
				}
			}
		}
	}
	return out
}

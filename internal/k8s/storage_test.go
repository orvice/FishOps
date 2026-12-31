package k8s

import (
	"context"
	"errors"
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestVolumeClaimsReportReadOnlyMounts proves a mount is reported read-only whether
// the mount or the volume says so, and that other volumes are left out.
func TestVolumeClaimsReportReadOnlyMounts(t *testing.T) {
	claim := func(name string, readOnly bool) corev1.VolumeSource {
		return corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name, ReadOnly: readOnly}}
	}
	spec := corev1.PodSpec{
		Volumes: []corev1.Volume{
			{Name: "media", VolumeSource: claim("media-pvc", false)},
			{Name: "seed", VolumeSource: claim("seed-pvc", true)},
			{Name: "raw", VolumeSource: claim("raw-pvc", false)},
			{Name: "scratch", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}},
			{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "db"}}},
		},
		InitContainers: []corev1.Container{{Name: "init", VolumeMounts: []corev1.VolumeMount{{Name: "media", MountPath: "/m"}}}},
		Containers: []corev1.Container{{
			Name: "app",
			VolumeMounts: []corev1.VolumeMount{
				{Name: "media", MountPath: "/media", SubPath: "public", ReadOnly: true},
				{Name: "seed", MountPath: "/seed"},
				{Name: "creds", MountPath: "/creds"},
			},
			VolumeDevices: []corev1.VolumeDevice{{Name: "raw", DevicePath: "/dev/xvda"}},
		}},
	}
	want := []VolumeClaim{
		{VolumeName: "media", ClaimName: "media-pvc", Mounts: []VolumeMount{
			{Container: "init", MountPath: "/m"},
			{Container: "app", MountPath: "/media", SubPath: "public", ReadOnly: true},
		}},
		{VolumeName: "seed", ClaimName: "seed-pvc", ReadOnly: true, Mounts: []VolumeMount{
			{Container: "app", MountPath: "/seed", ReadOnly: true},
		}},
		{VolumeName: "raw", ClaimName: "raw-pvc", Mounts: []VolumeMount{{Container: "app", MountPath: "/dev/xvda", Device: true}}},
		{VolumeName: "scratch", ClaimName: "web-0-scratch", Generated: true},
	}
	if got := volumeClaims(spec, "web-0"); !reflect.DeepEqual(got, want) {
		t.Errorf("claims = %+v\nwant %+v", got, want)
	}
}

// TestStatefulSetVolumeClaimTemplates proves the per-replica claims are listed even
// though the pod template does not declare them as volumes.
func TestStatefulSetVolumeClaimTemplates(t *testing.T) {
	set := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db"}}
	set.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}}
	set.Spec.Template.Spec.Containers = []corev1.Container{{
		Name: "pg", VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/var/lib/pg"}},
	}}
	want := []VolumeClaim{{
		VolumeName: "data", ClaimName: "data-db-{ordinal}", Generated: true,
		Mounts: []VolumeMount{{Container: "pg", MountPath: "/var/lib/pg"}},
	}}
	if got := statefulSetVolumeClaims(set); !reflect.DeepEqual(got, want) {
		t.Errorf("claims = %+v\nwant %+v", got, want)
	}
}

// TestGetVolumeClaimListsItsPods proves a claim's binding is reported and the pods
// that mount it are found.
func TestGetVolumeClaimListsItsPods(t *testing.T) {
	f := newDualClusterFixture(t)
	user := corev1.Pod{ObjectMeta: testMeta("air", fixtureNamespace, "api-0")}
	user.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: fixtureApp},
	}}}
	other := corev1.Pod{ObjectMeta: testMeta("air", fixtureNamespace, "worker-0")}
	f.air.addObject(listPath(KindPod, fixtureNamespace), listEnvelope("Pod", "v1", []any{user, other}))

	got, err := NewService(f.reg).GetResource(context.Background(), readerPrincipal(), GetResourceInput{
		ClusterID: "air", Kind: "PersistentVolumeClaim", Namespace: fixtureNamespace, Name: fixtureApp,
	})
	if err != nil {
		t.Fatalf("get claim: %v", err)
	}
	want := &PersistentVolumeClaimDetail{
		Phase: "Bound", StorageClass: "air-ssd", VolumeName: "air-pv", AccessModes: []string{"ReadWriteOnce"},
		RequestedStorage: "5Gi", CapacityStorage: "10Gi",
	}
	if !reflect.DeepEqual(got.PersistentVolumeClaim, want) {
		t.Errorf("claim = %+v, want %+v", got.PersistentVolumeClaim, want)
	}
	if len(got.RelatedPods) != 1 || got.RelatedPods[0].Name != "api-0" {
		t.Errorf("related pods = %+v, want api-0", got.RelatedPods)
	}
}

// TestGetServiceEndpoints proves the counts, the order and the audit row.
func TestGetServiceEndpoints(t *testing.T) {
	f := newDualClusterFixture(t)
	sink := &captureSink{}
	svc := NewService(f.reg, WithAuditSink(sink))
	got, err := svc.GetServiceEndpoints(context.Background(), readerPrincipal(), GetServiceEndpointsInput{
		ClusterID: "tiger", Namespace: fixtureNamespace, Name: fixtureApp,
	})
	if err != nil {
		t.Fatalf("endpoints: %v", err)
	}
	if got.Ready != 1 || got.NotReady != 1 || got.Slices != 1 {
		t.Errorf("counts = %+v, want one ready and one not", got)
	}
	if len(got.Endpoints) != 2 || got.Endpoints[0].TargetName != "api-1" || got.Endpoints[0].Ready {
		t.Errorf("endpoints = %+v, want the unready api-1 first", got.Endpoints)
	}
	if got.Endpoints[1].NodeName != "tiger-node" {
		t.Errorf("node = %q, want one from tiger", got.Endpoints[1].NodeName)
	}
	entry := sink.last(t)
	if entry.Action != OperationGetServiceEndpoints || entry.Metadata["ready_endpoints"] != "1" {
		t.Errorf("audit = %+v", entry)
	}

	// A mistyped name is not a Service without endpoints.
	_, err = svc.GetServiceEndpoints(context.Background(), readerPrincipal(), GetServiceEndpointsInput{
		ClusterID: "tiger", Namespace: fixtureNamespace, Name: "typo",
	})
	if !errors.Is(err, ErrResourceNotFound) {
		t.Errorf("missing service: %v, want not found", err)
	}
}

// TestServiceEndpointsMergeAddressFamilies proves a dual-stack pod is counted once,
// and that unset conditions take the API's defaults.
func TestServiceEndpointsMergeAddressFamilies(t *testing.T) {
	f := newDualClusterFixture(t)
	slice := func(address string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": address, "labels": map[string]any{"kubernetes.io/service-name": fixtureApp}},
			"endpoints": []any{map[string]any{
				"addresses": []any{address}, "targetRef": map[string]any{"kind": "Pod", "name": "api-0"},
			}},
		}
	}
	foreign := slice("10.9.9.9")
	foreign["metadata"] = map[string]any{"name": "x", "labels": map[string]any{"kubernetes.io/service-name": "other"}}
	f.air.addObject("/apis/discovery.k8s.io/v1/namespaces/"+fixtureNamespace+"/endpointslices",
		listEnvelope("EndpointSlice", "discovery.k8s.io/v1", []any{slice("10.0.0.1"), slice("fd00::1"), foreign}))

	got, err := NewService(f.reg).GetServiceEndpoints(context.Background(), readerPrincipal(), GetServiceEndpointsInput{
		ClusterID: "air", Namespace: fixtureNamespace, Name: fixtureApp,
	})
	if err != nil {
		t.Fatalf("endpoints: %v", err)
	}
	if got.Ready != 1 || got.NotReady != 0 || len(got.Endpoints) != 1 || len(got.Endpoints[0].Addresses) != 2 {
		t.Errorf("endpoints = %+v, want one ready pod with two addresses", got)
	}
	if !got.Endpoints[0].Serving || got.Endpoints[0].Terminating {
		t.Errorf("defaults = %+v, want serving and not terminating", got.Endpoints[0])
	}
}

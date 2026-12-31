package k8s

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/orvice/FishOps/internal/store"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// last returns the most recent audit row.
func (s *captureSink) last(t *testing.T) store.AuditLog {
	t.Helper()
	entries := s.entries()
	if len(entries) == 0 {
		t.Fatal("no audit row was written")
	}
	return entries[len(entries)-1]
}

// dryRunCase is one write tool, reduced to what every one of them shares.
type dryRunCase struct {
	kind  Kind
	write func(*Service, Principal, string, bool) (accepted, dryRun bool, version string, changes []FieldChange, err error)
	field string
	after string
}

func dryRunCases() map[string]dryRunCase {
	ctx := context.Background()
	workload := func(o WorkloadWriteOutcome, err error) (bool, bool, string, []FieldChange, error) {
		return o.Accepted, o.DryRun, o.ResourceVersion, o.Changes, err
	}
	return map[string]dryRunCase{
		"image": {KindDeployment, func(s *Service, p Principal, version string, dryRun bool) (bool, bool, string, []FieldChange, error) {
			return workload(s.UpdateWorkloadImage(ctx, p, UpdateWorkloadImageInput{
				ClusterID: "air", Namespace: fixtureNamespace, Name: fixtureApp, Kind: "Deployment",
				ResourceVersion: version, ContainerName: "app", Image: "air-image:v2", DryRun: dryRun,
			}))
		}, "containers[app].image", "air-image:v2"},
		"scale": {KindStatefulSet, func(s *Service, p Principal, version string, dryRun bool) (bool, bool, string, []FieldChange, error) {
			return workload(s.ScaleWorkload(ctx, p, ScaleWorkloadInput{
				ClusterID: "air", Namespace: fixtureNamespace, Name: fixtureApp, Kind: "StatefulSet",
				ResourceVersion: version, Replicas: 5, DryRun: dryRun,
			}))
		}, "replicas", "5"},
		"restart": {KindDaemonSet, func(s *Service, p Principal, version string, dryRun bool) (bool, bool, string, []FieldChange, error) {
			return workload(s.RestartWorkload(ctx, p, RestartWorkloadInput{
				ClusterID: "air", Namespace: fixtureNamespace, Name: fixtureApp, Kind: "DaemonSet",
				ResourceVersion: version, DryRun: dryRun,
			}))
		}, "template.annotations[kubectl.kubernetes.io/restartedAt]", ""},
		"ingress": {KindIngress, func(s *Service, p Principal, version string, dryRun bool) (bool, bool, string, []FieldChange, error) {
			o, err := s.UpdateIngress(ctx, p, UpdateIngressInput{
				ClusterID: "air", Namespace: fixtureNamespace, Name: fixtureApp, ResourceVersion: version, DryRun: dryRun,
				Rules: []IngressRule{{Host: "new.example.test", Paths: []IngressPath{{
					Path: "/", PathType: "Prefix", Backend: IngressBackend{ServiceName: "api", ServicePort: 80},
				}}}},
			})
			return o.Accepted, o.DryRun, o.ResourceVersion, o.Changes, err
		}, "spec.rules+spec.tls", "host=new.example.test;path=/(Prefix)->api:80"},
	}
}

// TestDryRunStoresNothing proves each write tool can be previewed: the server is
// asked for a dry run, the changes come back, the stored object is untouched, and
// the returned version is the one that then applies the change.
func TestDryRunStoresNothing(t *testing.T) {
	for name, c := range dryRunCases() {
		t.Run(name, func(t *testing.T) {
			f := newDualClusterFixture(t)
			sink := &captureSink{}
			svc := NewService(f.reg, WithAuditSink(sink))
			path := objectPath(c.kind, fixtureNamespace, fixtureApp)
			before, _ := f.air.objectAt(path)
			version := currentVersion(t, f, "air", c.kind, fixtureNamespace, fixtureApp)

			accepted, dryRun, returned, changes, err := c.write(svc, writerPrincipal(), version, true)
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			if accepted || !dryRun || returned != version {
				t.Errorf("accepted=%t dryRun=%t version=%q, want an unaccepted dry run at %q", accepted, dryRun, returned, version)
			}
			if len(changes) != 1 || changes[0].Field != c.field || (c.after != "" && changes[0].After != c.after) {
				t.Errorf("changes = %+v, want one to %s", changes, c.field)
			}
			if !f.air.sawPathContaining("dryRun=All") {
				t.Error("the server was never asked for a dry run")
			}
			if after, _ := f.air.objectAt(path); !reflect.DeepEqual(before, after) {
				t.Error("the dry run changed the stored object")
			}
			entry := sink.last(t)
			if !entry.Success || entry.Metadata[MetadataResult] != "preflight_passed" || entry.Metadata[MetadataDryRun] != "true" {
				t.Errorf("audit = %+v, want a passed preflight", entry.Metadata)
			}

			if accepted, _, _, _, err := c.write(svc, writerPrincipal(), returned, false); err != nil || !accepted {
				t.Fatalf("submit after the dry run: accepted=%t err=%v", accepted, err)
			}
			if got := sink.last(t).Metadata; got[MetadataResult] != "accepted" || got[MetadataDryRun] != "" {
				t.Errorf("submit audit = %+v", got)
			}
			// The dry run's version is now stale for both kinds of call.
			for _, dryRun := range []bool{true, false} {
				if _, _, _, _, err := c.write(svc, writerPrincipal(), returned, dryRun); !errors.Is(err, ErrResourceVersionConflict) {
					t.Errorf("stale version, dryRun=%t: %v, want a conflict", dryRun, err)
				}
			}
		})
	}
}

// TestDryRunNeedsWritePermission proves a preview is not a way around permissions.
func TestDryRunNeedsWritePermission(t *testing.T) {
	for name, c := range dryRunCases() {
		t.Run(name, func(t *testing.T) {
			f := newDualClusterFixture(t)
			_, _, _, _, err := c.write(NewService(f.reg), readerPrincipal(), "100", true)
			if !errors.Is(err, ErrPermissionDenied) {
				t.Errorf("read-only dry run: %v, want denied", err)
			}
			if paths := f.air.seenPaths(); len(paths) != 0 {
				t.Errorf("a denied dry run reached the cluster: %s", strings.Join(paths, ", "))
			}
		})
	}
}

// TestChangesShowWhatAdmissionStored proves the preflight, the submit and the audit row
// agree when a webhook rewrites the submitted image.
func TestChangesShowWhatAdmissionStored(t *testing.T) {
	f := newDualClusterFixture(t)
	f.air.admit = func(obj metav1.Object) {
		if deployment, ok := obj.(*appsv1.Deployment); ok {
			container := &deployment.Spec.Template.Spec.Containers[0]
			container.Image = "mirror/" + container.Image
		}
	}
	sink := &captureSink{}
	svc := NewService(f.reg, WithAuditSink(sink))
	want := []FieldChange{{Field: "containers[app].image", Before: "air-image:v1", After: "mirror/air-image:v2"}}
	for _, dryRun := range []bool{true, false} {
		_, _, _, changes, err := dryRunCases()["image"].write(svc, writerPrincipal(), "100", dryRun)
		if err != nil || !reflect.DeepEqual(changes, want) {
			t.Errorf("dryRun=%t: changes = %+v, %v, want %+v", dryRun, changes, err, want)
		}
		if got := sink.last(t).Metadata[MetadataAfter]; got != "containers[app].image=mirror/air-image:v2" {
			t.Errorf("dryRun=%t: audited after = %q", dryRun, got)
		}
	}
}

// TestDiffFieldsShowsWhatTheServerStored proves a dry run reports what admission
// did, not what was asked for.
func TestDiffFieldsShowsWhatTheServerStored(t *testing.T) {
	before := []fieldValue{{"containers[app].image", "app:v1"}, {"replicas", "3"}}
	after := []fieldValue{{"containers[proxy].image", "proxy:v1"}, {"containers[app].image", "mirror/app:v2"}, {"replicas", "3"}}
	want := []FieldChange{
		{Field: "containers[proxy].image", After: "proxy:v1"},
		{Field: "containers[app].image", Before: "app:v1", After: "mirror/app:v2"},
	}
	if got := diffFields(before, after); !reflect.DeepEqual(got, want) {
		t.Errorf("diff = %+v, want %+v", got, want)
	}
}

package k8stest

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	clientscheme "k8s.io/client-go/kubernetes/scheme"
)

var codecs = serializer.NewCodecFactory(clientscheme.Scheme)

// StorageObjects returns a bound volume claim named name and an EndpointSlice for a
// Service of the same name, keyed by the path a fake cluster serves them at. The
// slice has one ready endpoint, api-0, and one that is not, api-1.
func StorageObjects(cluster, namespace, name string) map[string]any {
	meta := metav1.ObjectMeta{
		Name: name, Namespace: namespace, ResourceVersion: "100",
		UID: types.UID(cluster + "-" + namespace + "-" + name),
	}
	class := cluster + "-ssd"
	claim := corev1.PersistentVolumeClaim{
		TypeMeta:   metav1.TypeMeta{Kind: "PersistentVolumeClaim", APIVersion: "v1"},
		ObjectMeta: meta,
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &class,
			VolumeName:       cluster + "-pv",
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse("5Gi"),
			}},
		},
		Status: corev1.PersistentVolumeClaimStatus{
			Phase:    corev1.ClaimBound,
			Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
		},
	}

	ready, notReady, port := true, false, int32(8080)
	node := cluster + "-node"
	sliceMeta := meta
	sliceMeta.Name += "-abc"
	sliceMeta.Labels = map[string]string{discoveryv1.LabelServiceName: name}
	endpoint := func(pod, address string, ready *bool) discoveryv1.Endpoint {
		return discoveryv1.Endpoint{
			Addresses: []string{address}, NodeName: &node,
			Conditions: discoveryv1.EndpointConditions{Ready: ready},
			TargetRef:  &corev1.ObjectReference{Kind: "Pod", Name: pod},
		}
	}
	slice := discoveryv1.EndpointSlice{
		ObjectMeta:  sliceMeta,
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Port: &port}},
		Endpoints:   []discoveryv1.Endpoint{endpoint("api-0", "10.1.0.5", &ready), endpoint("api-1", "10.1.0.6", &notReady)},
	}

	claims := "/api/v1/namespaces/" + namespace + "/persistentvolumeclaims"
	return map[string]any{
		claims: map[string]any{
			"kind": "PersistentVolumeClaimList", "apiVersion": "v1", "metadata": map[string]any{}, "items": []any{claim},
		},
		claims + "/" + name: claim,
		"/apis/discovery.k8s.io/v1/namespaces/" + namespace + "/endpointslices": map[string]any{
			"kind": "EndpointSliceList", "apiVersion": "discovery.k8s.io/v1", "metadata": map[string]any{}, "items": []any{slice},
		},
	}
}

// FilterList applies a request's labelSelector to a JSON list, as an API server
// does.
func FilterList(r *http.Request, body string) string {
	selector, err := labels.Parse(r.URL.Query().Get("labelSelector"))
	if err != nil || selector.Empty() {
		return body
	}
	var list map[string]any
	if json.Unmarshal([]byte(body), &list) != nil {
		return body
	}
	items, _ := list["items"].([]any)
	kept := []any{}
	for _, item := range items {
		var object struct {
			Metadata metav1.ObjectMeta `json:"metadata"`
		}
		raw, _ := json.Marshal(item)
		if json.Unmarshal(raw, &object) == nil && selector.Matches(labels.Set(object.Metadata.Labels)) {
			kept = append(kept, item)
		}
	}
	list["items"] = kept
	filtered, _ := json.Marshal(list)
	return string(filtered)
}

// creating makes checking for a name and taking it one step, as it is on a real API
// server. Otherwise two concurrent creates of one name could both succeed.
var creating sync.Mutex

// ServeCreate answers a POST. It stores the object under its own path unless the
// request is a dry run or the name is taken.
func ServeCreate(w http.ResponseWriter, r *http.Request, exists func(path string) bool, store func(path string, object any)) {
	raw, _ := io.ReadAll(r.Body)
	object, kind, err := codecs.UniversalDeserializer().Decode(raw, nil, nil)
	if err != nil {
		WriteStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest)
		return
	}
	// Decoding clears the kind, which the client needs to read the answer.
	object.GetObjectKind().SetGroupVersionKind(*kind)
	meta := object.(metav1.Object)
	dryRun := r.URL.Query().Get("dryRun") == metav1.DryRunAll
	if meta.GetName() == "" {
		meta.SetName(meta.GetGenerateName() + "x7k2p")
	}
	path := r.URL.Path + "/" + meta.GetName()
	creating.Lock()
	defer creating.Unlock()
	if exists(path) {
		WriteStatus(w, http.StatusConflict, metav1.StatusReasonAlreadyExists)
		return
	}
	meta.SetUID(types.UID("uid-" + meta.GetName()))
	if !dryRun {
		meta.SetResourceVersion("1")
		store(path, object)
	}
	writeObject(w, http.StatusCreated, object)
}

// writeObject writes an object as JSON, which client-go accepts whatever it sent.
func writeObject(w http.ResponseWriter, code int, object runtime.Object) {
	w.Header().Set("Content-Type", runtime.ContentTypeJSON)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(object)
}

// WriteStatus writes a failure the way an API server does.
func WriteStatus(w http.ResponseWriter, code int, reason metav1.StatusReason) {
	w.Header().Set("Content-Type", runtime.ContentTypeJSON)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Reason: reason, Code: int32(code),
	})
}

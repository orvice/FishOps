package k8s

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// OperationGetServiceEndpoints is the audit action for an endpoint readiness read.
const OperationGetServiceEndpoints = "get_service_endpoints"

// maxServiceEndpoints bounds the endpoints one response lists. The counts always
// cover all of them.
const maxServiceEndpoints = 100

// ServiceEndpoints summarises a Service's EndpointSlices.
type ServiceEndpoints struct {
	ServiceName string
	ServiceType string
	Slices      int
	Ready       int
	NotReady    int
	Ports       []EndpointPort
	// Endpoints lists the ones that are not ready first.
	Endpoints []ServiceEndpoint
	Truncated bool
}

// EndpointPort is one port the endpoints serve. Port is 0 when it is unspecified.
type EndpointPort struct {
	Name     string
	Protocol string
	Port     int32
}

// ServiceEndpoint is one backend of a Service.
type ServiceEndpoint struct {
	Addresses []string
	// Ready reports that the Service sends it traffic.
	Ready bool
	// Serving is Ready without regard to termination: a terminating pod can still be
	// serving.
	Serving     bool
	Terminating bool
	TargetKind  string
	TargetName  string
	NodeName    string
}

// GetServiceEndpointsInput names one Service.
type GetServiceEndpointsInput struct {
	ClusterID string
	Namespace string
	Name      string
}

// GetServiceEndpoints reports which backends of a Service are ready.
func (s *Service) GetServiceEndpoints(ctx context.Context, p Principal, in GetServiceEndpointsInput) (ServiceEndpoints, error) {
	endpoints, err := s.doGetServiceEndpoints(ctx, p, in)
	var extra map[string]string
	if err == nil {
		extra = map[string]string{
			"ready_endpoints":     AuditInt(int64(endpoints.Ready)),
			"not_ready_endpoints": AuditInt(int64(endpoints.NotReady)),
		}
	}
	s.auditRead(ctx, p, OperationGetServiceEndpoints, AuditSubject{
		ClusterID:    in.ClusterID,
		Namespace:    in.Namespace,
		ResourceKind: string(KindService),
		ResourceName: in.Name,
	}, err, extra)
	if err != nil {
		return ServiceEndpoints{}, err
	}
	return endpoints, nil
}

func (s *Service) doGetServiceEndpoints(ctx context.Context, p Principal, in GetServiceEndpointsInput) (ServiceEndpoints, error) {
	cluster, err := s.registry.ResolveNamespace(p, in.ClusterID, in.Namespace, PermissionRead)
	if err != nil {
		return ServiceEndpoints{}, err
	}
	if strings.TrimSpace(in.Name) == "" {
		return ServiceEndpoints{}, fmt.Errorf("%w: name is required", ErrResourceNotFound)
	}
	endpoints, err := readServiceEndpoints(ctx, cluster.Clientset(), in.Namespace, in.Name)
	if err != nil {
		return ServiceEndpoints{}, translateClientError(err)
	}
	return endpoints, nil
}

func readServiceEndpoints(ctx context.Context, client kubernetes.Interface, namespace, name string) (ServiceEndpoints, error) {
	// Read the Service first, so a mistyped name is not found rather than a Service
	// with no endpoints.
	service, err := client.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return ServiceEndpoints{}, err
	}
	list, err := client.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=" + name,
	})
	if err != nil {
		return ServiceEndpoints{}, err
	}

	out := ServiceEndpoints{ServiceName: name, ServiceType: string(service.Spec.Type), Slices: len(list.Items)}
	// A dual-stack Service has a slice per address family, and an endpoint can be in
	// two slices while they are rebalanced, so endpoints are merged by target.
	merged := map[string]*ServiceEndpoint{}
	for i := range list.Items {
		slice := &list.Items[i]
		for _, port := range slice.Ports {
			view := endpointPort(port)
			if !slices.Contains(out.Ports, view) {
				out.Ports = append(out.Ports, view)
			}
		}
		for _, endpoint := range slice.Endpoints {
			view := endpointView(endpoint)
			key := view.TargetKind + "/" + view.TargetName
			if view.TargetName == "" {
				key = strings.Join(view.Addresses, ",")
			}
			existing, ok := merged[key]
			if !ok {
				merged[key] = &view
				continue
			}
			for _, address := range view.Addresses {
				if !slices.Contains(existing.Addresses, address) {
					existing.Addresses = append(existing.Addresses, address)
				}
			}
			existing.Ready = existing.Ready || view.Ready
			existing.Serving = existing.Serving || view.Serving
			existing.Terminating = existing.Terminating && view.Terminating
		}
	}

	for _, endpoint := range merged {
		if endpoint.Ready {
			out.Ready++
		} else {
			out.NotReady++
		}
		out.Endpoints = append(out.Endpoints, *endpoint)
	}
	sort.Slice(out.Endpoints, func(i, j int) bool {
		left, right := out.Endpoints[i], out.Endpoints[j]
		if left.Ready != right.Ready {
			return !left.Ready
		}
		if left.TargetName != right.TargetName {
			return left.TargetName < right.TargetName
		}
		return strings.Join(left.Addresses, ",") < strings.Join(right.Addresses, ",")
	})
	if len(out.Endpoints) > maxServiceEndpoints {
		out.Endpoints = out.Endpoints[:maxServiceEndpoints]
		out.Truncated = true
	}
	return out, nil
}

func endpointPort(port discoveryv1.EndpointPort) EndpointPort {
	out := EndpointPort{Name: stringPtrOf(port.Name), Port: int32OrZero(port.Port)}
	if port.Protocol != nil {
		out.Protocol = string(*port.Protocol)
	}
	return out
}

// endpointView applies the API's defaults for unset conditions: an unknown ready
// counts as ready, and an unknown serving follows ready.
func endpointView(endpoint discoveryv1.Endpoint) ServiceEndpoint {
	conditions := endpoint.Conditions
	out := ServiceEndpoint{
		Addresses:   slices.Clone(endpoint.Addresses),
		Ready:       conditions.Ready == nil || *conditions.Ready,
		Terminating: conditions.Terminating != nil && *conditions.Terminating,
		NodeName:    stringPtrOf(endpoint.NodeName),
	}
	out.Serving = out.Ready
	if conditions.Serving != nil {
		out.Serving = *conditions.Serving
	}
	if endpoint.TargetRef != nil {
		out.TargetKind = endpoint.TargetRef.Kind
		out.TargetName = endpoint.TargetRef.Name
	}
	return out
}

package connectapi

import (
	"context"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/k8s"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

// ExecPod runs one command in a container. Like the other Kubernetes handlers it
// only translates: k8s.Service owns authorization, the limits and the audit row.
func (s *Service) ExecPod(ctx context.Context, req *connect.Request[pb.ExecPodRequest]) (*connect.Response[pb.ExecPodResponse], error) {
	principal, err := consoleK8sPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	result, err := s.k8sService().ExecPod(ctx, principal, k8s.ExecPodInput{
		ClusterID:      req.Msg.GetClusterId(),
		Namespace:      req.Msg.GetNamespace(),
		PodName:        req.Msg.GetPodName(),
		Container:      req.Msg.GetContainer(),
		Command:        req.Msg.GetCommand(),
		TimeoutSeconds: req.Msg.GetTimeoutSeconds(),
	})
	if err != nil {
		return nil, toK8sConnectError(err)
	}
	return connect.NewResponse(&pb.ExecPodResponse{
		PodName:         result.PodName,
		Container:       result.Container,
		Stdout:          result.Stdout,
		Stderr:          result.Stderr,
		StdoutTruncated: result.StdoutTruncated,
		StderrTruncated: result.StderrTruncated,
		ExitCode:        int32(result.ExitCode),
		DurationMs:      result.Duration.Milliseconds(),
	}), nil
}

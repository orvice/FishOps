package k8s

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	// client-go's spdy.Upgrader is still declared with these deprecated types.
	upgradestream "k8s.io/apimachinery/pkg/util/httpstream"
	streamprotocol "k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	utilexec "k8s.io/client-go/util/exec"
	"k8s.io/klog/v2"
	// The failures client-go returns come from this module. The apimachinery
	// package has an identically named error type that never matches them.
	"k8s.io/streaming/pkg/httpstream"
)

// Pod exec limits.
const (
	// DefaultPodExecTimeout applies when a caller names no timeout.
	DefaultPodExecTimeout = 30 * time.Second
	// MaxPodExecTimeout stays below the 60 seconds after which nginx and most
	// ingress controllers drop a silent request. Past that point the caller would
	// get a gateway error while the command went on without anyone reading it.
	MaxPodExecTimeout = 50 * time.Second
	// MaxPodExecOutputBytes bounds stdout and stderr separately. Output past the
	// cap is discarded rather than stopping the command, so the exit code is still
	// the command's own.
	MaxPodExecOutputBytes = 1 << 20 // 1 MiB
	// maxAuditCommandLen bounds the command recorded in an audit row. It matches
	// the limit used for SSH commands.
	maxAuditCommandLen = 500
)

// Pod exec sentinels.
//
// Closing an exec connection does not stop the process it started: Kubernetes has
// no call for that. Every error that can follow a started command therefore says
// the command may still be running, so nobody retries it assuming it never ran.
var (
	// ErrPodExecCommandRequired reports an exec without an executable to run.
	ErrPodExecCommandRequired = errors.New("command is required and its first element must name an executable")

	// ErrPodExecTimeoutInvalid reports a timeout above MaxPodExecTimeout.
	ErrPodExecTimeoutInvalid = errors.New("timeout_seconds must be between 1 and 50")

	// ErrPodExecContainerNotRunning reports a container that has no running
	// process namespace to enter.
	ErrPodExecContainerNotRunning = errors.New("kubernetes container is not running")

	// ErrPodExecFailed reports that the command never started.
	ErrPodExecFailed = errors.New("the container runtime could not run the command; check that the executable exists in the container image")

	// ErrPodExecTimeout reports a command that outlived its timeout.
	ErrPodExecTimeout = errors.New("the command did not finish within the timeout; it may still be running in the container")

	// ErrPodExecInterrupted reports a connection that ended before the command's
	// result arrived.
	ErrPodExecInterrupted = errors.New("the connection ended before the command reported a result; it may still be running in the container")
)

// PodExecRequest is one command to run in a container.
type PodExecRequest struct {
	Namespace string
	PodName   string
	Container string
	// Command is the argument vector. It is not passed through a shell.
	Command []string
	// TimeoutSeconds bounds the whole call; zero means DefaultPodExecTimeout.
	TimeoutSeconds uint32
}

// PodExecResult is the outcome of a command that ran to completion. A non-zero
// ExitCode is a result, not an error.
type PodExecResult struct {
	PodName         string
	Container       string
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	ExitCode        int
	Duration        time.Duration
}

// ExecPod runs one non-interactive command in a running container and waits for
// it to finish. There is no stdin and no TTY.
func ExecPod(ctx context.Context, cluster *Cluster, req PodExecRequest) (PodExecResult, error) {
	if cluster == nil || cluster.Clientset() == nil || cluster.RESTConfig() == nil {
		return PodExecResult{}, ErrRegistryNotConfigured
	}
	if strings.TrimSpace(req.Namespace) == "" {
		return PodExecResult{}, ErrNamespaceRequired
	}
	if strings.TrimSpace(req.PodName) == "" {
		return PodExecResult{}, ErrResourceNotFound
	}
	if len(req.Command) == 0 || strings.TrimSpace(req.Command[0]) == "" {
		return PodExecResult{}, ErrPodExecCommandRequired
	}
	timeout := DefaultPodExecTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}
	if timeout > MaxPodExecTimeout {
		return PodExecResult{}, ErrPodExecTimeoutInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := cluster.Clientset().CoreV1()
	pod, err := client.Pods(req.Namespace).Get(ctx, req.PodName, metav1.GetOptions{})
	if err != nil {
		return PodExecResult{}, err
	}
	container, err := resolveContainer(pod, req.Container)
	if err != nil {
		return PodExecResult{}, err
	}
	if err := checkContainerRunning(pod, container); err != nil {
		return PodExecResult{}, err
	}

	target := client.RESTClient().Post().
		Resource("pods").
		Namespace(req.Namespace).
		Name(req.PodName).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   req.Command,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec).
		URL()

	var stdout, stderr cappedOutput
	started := time.Now()
	exitCode, err := streamPodExec(ctx, cluster.RESTConfig(), target, remotecommand.StreamOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return PodExecResult{}, err
	}
	result := PodExecResult{
		PodName:   req.PodName,
		Container: container,
		ExitCode:  exitCode,
		Duration:  time.Since(started),
	}
	result.Stdout, result.StdoutTruncated = stdout.text()
	result.Stderr, result.StderrTruncated = stderr.text()
	return result, nil
}

// checkContainerRunning refuses a container that cannot be entered, so the caller
// learns why instead of getting the kubelet's generic upgrade failure.
func checkContainerRunning(pod *corev1.Pod, container string) error {
	for _, status := range slices.Concat(pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses) {
		if status.Name != container {
			continue
		}
		switch {
		case status.State.Running != nil:
			return nil
		case status.State.Terminated != nil:
			return fmt.Errorf("%w: container %q has terminated", ErrPodExecContainerNotRunning, container)
		default:
			return fmt.Errorf("%w: container %q is waiting to start", ErrPodExecContainerNotRunning, container)
		}
	}
	return fmt.Errorf("%w: container %q has no recorded status yet", ErrPodExecContainerNotRunning, container)
}

// streamPodExec runs the command over WebSocket and falls back to SPDY when the
// server refuses the WebSocket upgrade, which is what kubectl does.
//
// The fallback cannot run a command twice: a refused upgrade means the first
// attempt never reached the container. It also keeps "create" on pods/exec
// sufficient, since a WebSocket upgrade is a GET and needs the "get" verb.
func streamPodExec(ctx context.Context, config *rest.Config, target *url.URL, options remotecommand.StreamOptions) (int, error) {
	// client-go logs raw connection errors, cluster address included, whenever a
	// stream is cut short. The zero Logger discards them.
	ctx = klog.NewContext(ctx, klog.Logger{})

	probe := &upgradeProbe{}
	probed := rest.CopyConfig(config)
	probed.Wrap(func(next http.RoundTripper) http.RoundTripper {
		probe.next = next
		return probe
	})

	webSocket, err := remotecommand.NewWebSocketExecutor(probed, http.MethodGet, target.String())
	if err != nil {
		// The error can embed config fields, so it is replaced.
		return 0, ErrKubeconfigInvalid
	}
	err = webSocket.StreamWithContext(ctx, options)
	if !httpstream.IsUpgradeFailure(err) && !httpstream.IsHTTPSProxyError(err) {
		return podExecOutcome(ctx, probe, err)
	}

	transport, upgrader, err := spdy.RoundTripperFor(probed)
	if err != nil {
		return 0, ErrKubeconfigInvalid
	}
	result := &resultUpgrader{Upgrader: upgrader}
	// Protocols before v4 cannot carry an exit code.
	fallback, err := remotecommand.NewSPDYExecutorForProtocols(transport, result, http.MethodPost, target,
		streamprotocol.StreamProtocolV5Name, streamprotocol.StreamProtocolV4Name)
	if err != nil {
		return 0, ErrKubeconfigInvalid
	}
	err = fallback.StreamWithContext(ctx, options)
	if err == nil && !result.reported.Load() {
		return 0, ErrPodExecInterrupted
	}
	return podExecOutcome(ctx, probe, err)
}

// podExecOutcome reduces a stream error to an exit code or a sentinel.
//
// The original error is never returned: it can carry the request URL, which
// contains the command, or a message from the node.
func podExecOutcome(ctx context.Context, probe *upgradeProbe, err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var exit utilexec.CodeExitError
	if errors.As(err, &exit) {
		return exit.Code, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 0, ErrPodExecTimeout
	}
	if ctx.Err() != nil {
		return 0, ErrPodExecInterrupted
	}
	if !probe.upgraded {
		return 0, upgradeStatusError(probe.status)
	}
	// client-go wraps a broken connection, and returns the status message the
	// server sent for a command it could not start as a plain error.
	if errors.Unwrap(err) != nil {
		return 0, ErrPodExecInterrupted
	}
	return 0, ErrPodExecFailed
}

// upgradeStatusError maps the HTTP status of a refused upgrade to a sentinel.
// Zero means no response arrived at all.
func upgradeStatusError(status int) error {
	switch {
	case status == http.StatusUnauthorized:
		return ErrClusterAPIUnauthorized
	case status == http.StatusForbidden:
		return ErrClusterAPIForbidden
	case status == http.StatusNotFound:
		return ErrResourceNotFound
	case status == 0, status == http.StatusTooManyRequests, status >= http.StatusInternalServerError:
		return ErrClusterAPIUnavailable
	default:
		return ErrClusterAPIRejected
	}
}

// upgradeProbe records how the server answered an upgrade request. client-go drops
// the status of a refused SPDY upgrade, and nothing else tells a refused exec apart
// from one that started and then broke.
type upgradeProbe struct {
	next     http.RoundTripper
	upgraded bool
	status   int
}

func (p *upgradeProbe) RoundTrip(req *http.Request) (*http.Response, error) {
	p.upgraded, p.status = false, 0
	resp, err := p.next.RoundTrip(req)
	if err == nil && resp != nil {
		p.status = resp.StatusCode
		p.upgraded = resp.StatusCode == http.StatusSwitchingProtocols
	}
	return resp, err
}

// resultUpgrader records whether the server sent anything on the error stream.
//
// From protocol v4 on the server always sends a status there, for success too.
// client-go reads a stream that ends without one as success, so without this check
// a dropped SPDY connection would be reported as exit code 0.
type resultUpgrader struct {
	spdy.Upgrader
	reported atomic.Bool
}

func (u *resultUpgrader) NewConnection(resp *http.Response) (upgradestream.Connection, error) {
	conn, err := u.Upgrader.NewConnection(resp)
	if err != nil {
		return nil, err
	}
	return &resultConnection{Connection: conn, reported: &u.reported}, nil
}

type resultConnection struct {
	upgradestream.Connection
	reported *atomic.Bool
}

func (c *resultConnection) CreateStream(headers http.Header) (upgradestream.Stream, error) {
	stream, err := c.Connection.CreateStream(headers)
	if err != nil || headers.Get(corev1.StreamType) != corev1.StreamTypeError {
		return stream, err
	}
	return &resultStream{Stream: stream, reported: c.reported}, nil
}

type resultStream struct {
	upgradestream.Stream
	reported *atomic.Bool
}

func (s *resultStream) Read(p []byte) (int, error) {
	n, err := s.Stream.Read(p)
	if n > 0 {
		s.reported.Store(true)
	}
	return n, err
}

// cappedOutput keeps the first MaxPodExecOutputBytes of a stream and discards the
// rest. It is locked because client-go's copy goroutine can outlive a call that
// ended on its timeout.
type cappedOutput struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	truncated bool
}

func (o *cappedOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept := p
	if room := MaxPodExecOutputBytes - o.buf.Len(); len(p) > room {
		kept = p[:room]
		o.truncated = true
	}
	o.buf.Write(kept)
	return len(p), nil
}

// text returns the kept output as valid UTF-8, which a protobuf string requires:
// a command may print binary data, and the cap may split a character.
func (o *cappedOutput) text() (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.ToValidUTF8(o.buf.String(), "\uFFFD"), o.truncated
}

// AuditCommand renders an argument vector for an audit row. Arguments that contain
// spaces, quotes or control characters are quoted, so the row shows where each one
// starts and ends.
func AuditCommand(command []string) string {
	parts := make([]string, 0, len(command))
	for _, arg := range command {
		if arg == "" || strings.ContainsFunc(arg, needsAuditQuoting) {
			arg = strconv.Quote(arg)
		}
		parts = append(parts, arg)
	}
	runes := []rune(strings.Join(parts, " "))
	if len(runes) > maxAuditCommandLen {
		return string(runes[:maxAuditCommandLen]) + "…"
	}
	return string(runes)
}

func needsAuditQuoting(r rune) bool {
	return unicode.IsSpace(r) || !unicode.IsPrint(r) || r == '"' || r == '\''
}

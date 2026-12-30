// Package k8stest serves the pods/exec half of the Kubernetes API, so tests in
// several packages can drive the real client-go exec path against a fake cluster.
package k8stest

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"
)

// Outcome is what the fake container does with a command.
type Outcome struct {
	Stdout   string
	Stderr   string
	ExitCode int
	// StartError, when set, reports that the runtime could not start the command.
	StartError string
	// Drop ends the connection without reporting a result.
	Drop bool
	// Hang never finishes; it holds the connection until the client leaves.
	Hang bool
}

// status is the message the kubelet sends on the error stream.
func (o Outcome) status() []byte {
	status := metav1.Status{Status: metav1.StatusSuccess}
	switch {
	case o.StartError != "":
		status = metav1.Status{Status: metav1.StatusFailure, Reason: metav1.StatusReasonInternalError, Message: o.StartError}
	case o.ExitCode != 0:
		status = metav1.Status{
			Status: metav1.StatusFailure,
			Reason: remotecommand.NonZeroExitCodeReason,
			Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{
				Type: remotecommand.ExitCodeCauseType, Message: strconv.Itoa(o.ExitCode),
			}}},
		}
	}
	raw, _ := json.Marshal(status)
	return raw
}

// ServeWebSocket answers an exec request over the v5 WebSocket protocol.
func ServeWebSocket(w http.ResponseWriter, r *http.Request, outcome Outcome) {
	upgrader := websocket.Upgrader{Subprotocols: []string{remotecommand.StreamProtocolV5Name}}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	send := func(stream byte, data []byte) {
		for len(data) > 0 {
			n := min(len(data), 16*1024)
			_ = conn.WriteMessage(websocket.BinaryMessage, append([]byte{stream}, data[:n]...))
			data = data[n:]
		}
	}
	send(remotecommand.StreamStdOut, []byte(outcome.Stdout))
	send(remotecommand.StreamStdErr, []byte(outcome.Stderr))
	switch {
	case outcome.Hang:
		_, _, _ = conn.ReadMessage()
	case outcome.Drop:
	default:
		send(remotecommand.StreamErr, outcome.status())
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		// Wait for the client's close so the data is not cut off by a reset.
		_, _, _ = conn.ReadMessage()
	}
}

// ServeSPDY answers an exec request over the v4 SPDY protocol.
func ServeSPDY(w http.ResponseWriter, r *http.Request, outcome Outcome) {
	if _, err := httpstream.Handshake(r, w, []string{remotecommand.StreamProtocolV4Name}); err != nil {
		return
	}
	accepted := make(chan httpstream.Stream, 3)
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, _ <-chan struct{}) error {
		accepted <- stream
		return nil
	})
	if conn == nil {
		return
	}
	defer func() { _ = conn.Close() }()

	streams := map[string]httpstream.Stream{}
	for len(streams) < 3 {
		select {
		case stream := <-accepted:
			streams[stream.Headers().Get(corev1.StreamType)] = stream
		case <-conn.CloseChan():
			return
		}
	}
	_, _ = io.WriteString(streams[corev1.StreamTypeStdout], outcome.Stdout)
	_, _ = io.WriteString(streams[corev1.StreamTypeStderr], outcome.Stderr)
	switch {
	case outcome.Hang:
		<-conn.CloseChan()
	case outcome.Drop:
	default:
		_, _ = streams[corev1.StreamTypeError].Write(outcome.status())
		for _, stream := range streams {
			_ = stream.Close()
		}
		<-conn.CloseChan()
	}
}

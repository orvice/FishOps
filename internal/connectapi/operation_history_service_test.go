package connectapi

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/ophistory"
	nlssh "github.com/orvice/FishOps/internal/ssh"
	"github.com/orvice/FishOps/internal/ssh/sshtest"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
	"github.com/orvice/FishOps/pkg/proto/neoline/v1/neolinev1connect"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	histRotation    = pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_IP_ROTATION
	histSSH         = pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_SSH
	histCertificate = pb.OperationHistorySource_OPERATION_HISTORY_SOURCE_CERTIFICATE
)

// historyStore holds one record per source on srv-1 and notes which were read.
type historyStore struct {
	*sessionStore
	server store.Server

	mu     sync.Mutex
	reads  []string
	audits []store.AuditLog
}

func (s *historyStore) GetServer(_ context.Context, id string) (store.Server, error) {
	if id != s.server.ID {
		return store.Server{}, mongo.ErrNoDocuments
	}
	return s.server, nil
}

func (s *historyStore) SaveAuditLog(_ context.Context, e store.AuditLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audits = append(s.audits, e)
	return nil
}

func (s *historyStore) read(source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, source)
}

func (s *historyStore) ListServerIPRotationWindow(context.Context, string, store.OperationWindow) ([]store.IPRotationOperation, error) {
	s.read("ip_rotation")
	return []store.IPRotationOperation{{ID: "same-id", Status: "changed", PreviousIP: "192.0.2.1", ResultIP: "192.0.2.2", CreatedAt: time.Unix(300, 0),
		Authorization: store.IPRotationAuthorization{Actor: "policy:automation", Source: "policy", Trigger: "automatic"}}}, nil
}

func (s *historyStore) ListServerSSHExecutionWindow(context.Context, string, store.OperationWindow) ([]store.AuditLog, error) {
	s.read("ssh")
	return []store.AuditLog{{ID: "same-id", Source: "mcp", TokenPrefix: "nlmcp_ab", Action: store.AuditActionSSHExec, Success: true, OccurredAt: time.Unix(200, 0),
		Metadata: map[string]string{"command": "mysql -psecret", "ssh_status": "succeeded", "exit_code": "0"}}}, nil
}

func (s *historyStore) ListSSHJobResults(context.Context, []string) (map[string]store.AuditLog, error) {
	return nil, nil
}

func (s *historyStore) ListServerCertificateWindow(context.Context, string, store.OperationWindow) ([]store.CertificateOperation, error) {
	s.read("certificate")
	return []store.CertificateOperation{{ID: "same-id", ManagedCertificateID: "cert-1", Type: store.CertOpTypeRenew, Status: store.CertOpStatusRunning,
		ConfigSnapshot: store.IssueConfigSnapshot{Domains: []string{"example.com", "www.example.com"}}, CreatedAt: time.Unix(100, 0)}}, nil
}

func newHistoryServer(t *testing.T, st *historyStore, ssh *nlssh.Runner, opts ...Option) *httptest.Server {
	t.Helper()
	sessions := map[string]store.Session{}
	for _, role := range []string{store.RoleAdmin, store.RoleIPRotationViewer, store.RoleIPRotationConfigurator, store.RoleIPRotationOperator, k8s.RoleK8sViewer, k8s.RoleK8sOperator, "viewer"} {
		sessions[role+"-token"] = store.Session{Token: role + "-token", UserID: role, Email: role + "@example.com", Role: role}
	}
	st.sessionStore = &sessionStore{sessions: sessions}
	if st.server.ID == "" {
		st.server = store.Server{ID: "srv-1"}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, st, nil, ssh, nil, nil, opts...)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func historyClient(t *testing.T) (*historyStore, neolinev1connect.OperationHistoryServiceClient) {
	st := &historyStore{}
	srv := newHistoryServer(t, st, nil, WithOperationHistory(ophistory.New(st, nil)))
	return st, neolinev1connect.NewOperationHistoryServiceClient(srv.Client(), srv.URL+BasePath)
}

func TestOperationHistoryShowsOnlySourcesTheRoleMayView(t *testing.T) {
	for role, want := range map[string][]pb.OperationHistorySource{
		store.RoleAdmin:                  {histRotation, histSSH, histCertificate},
		store.RoleIPRotationViewer:       {histRotation},
		store.RoleIPRotationConfigurator: {histRotation},
		store.RoleIPRotationOperator:     {histRotation},
	} {
		t.Run(role, func(t *testing.T) {
			st, client := historyClient(t)
			res, err := client.ListServerOperations(context.Background(), withToken(&pb.ListServerOperationsRequest{ServerId: "srv-1"}, role+"-token"))
			if err != nil {
				t.Fatal(err)
			}
			var got []pb.OperationHistorySource
			for _, op := range res.Msg.GetOperations() {
				got = append(got, op.GetSource())
			}
			if !slices.Equal(got, want) || !slices.Equal(res.Msg.GetAvailableSources(), want) {
				t.Fatalf("operations from %v, available %v; want %v", got, res.Msg.GetAvailableSources(), want)
			}
			// Hidden sources must not even be read, or paging would leak their volume.
			if len(st.reads) != len(want) {
				t.Fatalf("read %v, want %d sources", st.reads, len(want))
			}
		})
	}
}

func TestOperationHistoryDenials(t *testing.T) {
	st, client := historyClient(t)
	call := func(token string, sources ...pb.OperationHistorySource) error {
		_, err := client.ListServerOperations(context.Background(), withToken(&pb.ListServerOperationsRequest{ServerId: "srv-1", Sources: sources}, token))
		return err
	}
	assertCode(t, call(""), connect.CodeUnauthenticated)
	for _, role := range []string{k8s.RoleK8sViewer, k8s.RoleK8sOperator, "viewer"} {
		assertCode(t, call(role+"-token"), connect.CodePermissionDenied)
	}
	// Asking for a hidden source is refused, not silently narrowed.
	assertCode(t, call(store.RoleIPRotationViewer+"-token", histRotation, histSSH), connect.CodePermissionDenied)
	assertCode(t, call(store.RoleIPRotationOperator+"-token", histCertificate), connect.CodePermissionDenied)
	if len(st.reads) != 0 {
		t.Fatalf("denied calls read %v", st.reads)
	}
}

// The timeline must never be more permissive than the module that owns a source.
func TestOperationHistorySourcesFollowTheirModules(t *testing.T) {
	for _, procedure := range []string{neolinev1connect.SshServiceExecProcedure, neolinev1connect.ManagedCertificateServiceListManagedCertificatesProcedure} {
		if !requiresAdmin(procedure) {
			t.Errorf("%s is no longer admin-only; revisit operationHistorySources", procedure)
		}
	}
	if perm, ok := ipRotationRequiredPermission(neolinev1connect.IPRotationServiceListIPRotationOperationsProcedure); !ok || perm != ipRotationPermView {
		t.Errorf("rotation history needs %q; revisit operationHistorySources", perm)
	}
}

func TestOperationHistoryRejectsBadRequests(t *testing.T) {
	_, client := historyClient(t)
	for name, tc := range map[string]struct {
		req  *pb.ListServerOperationsRequest
		want connect.Code
	}{
		"no server":           {&pb.ListServerOperationsRequest{}, connect.CodeInvalidArgument},
		"unknown server":      {&pb.ListServerOperationsRequest{ServerId: "srv-9"}, connect.CodeNotFound},
		"unspecified source":  {&pb.ListServerOperationsRequest{ServerId: "srv-1", Sources: []pb.OperationHistorySource{0}}, connect.CodeInvalidArgument},
		"unspecified outcome": {&pb.ListServerOperationsRequest{ServerId: "srv-1", Outcomes: []pb.OperationOutcome{0}}, connect.CodeInvalidArgument},
		"bad page token":      {&pb.ListServerOperationsRequest{ServerId: "srv-1", PageToken: "nope"}, connect.CodeInvalidArgument},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := client.ListServerOperations(context.Background(), adminReq(tc.req))
			assertCode(t, err, tc.want)
		})
	}

	srv := newHistoryServer(t, &historyStore{}, nil)
	unwired := neolinev1connect.NewOperationHistoryServiceClient(srv.Client(), srv.URL+BasePath)
	_, err := unwired.ListServerOperations(context.Background(), adminReq(&pb.ListServerOperationsRequest{ServerId: "srv-1"}))
	assertCode(t, err, connect.CodeFailedPrecondition)
}

func TestOperationHistoryResponseIsComplete(t *testing.T) {
	_, client := historyClient(t)
	res, err := client.ListServerOperations(context.Background(), adminReq(&pb.ListServerOperationsRequest{ServerId: "srv-1"}))
	if err != nil {
		t.Fatal(err)
	}
	rotation, ssh, cert := res.Msg.GetOperations()[0], res.Msg.GetOperations()[1], res.Msg.GetOperations()[2]
	if rotation.GetPreviousIp() != "192.0.2.1" || rotation.GetResultIp() != "192.0.2.2" || rotation.GetEntrypoint() != "policy" ||
		rotation.GetTrigger() != pb.OperationTrigger_OPERATION_TRIGGER_AUTOMATIC || rotation.GetOutcome() != pb.OperationOutcome_OPERATION_OUTCOME_SUCCEEDED || rotation.ExitCode != nil {
		t.Errorf("rotation = %v", rotation)
	}
	if ssh.ExitCode == nil || ssh.GetExitCode() != 0 || ssh.GetActor() != "nlmcp_ab" || ssh.GetFinishedAt() == nil {
		t.Errorf("ssh = %v", ssh)
	}
	if cert.GetManagedCertificateId() != "cert-1" || cert.GetPrimaryDomain() != "example.com" || !cert.GetServerInferred() || cert.GetFinishedAt() != nil ||
		cert.GetTrigger() != pb.OperationTrigger_OPERATION_TRIGGER_UNSPECIFIED || cert.GetOutcome() != pb.OperationOutcome_OPERATION_OUTCOME_IN_PROGRESS {
		t.Errorf("certificate = %v", cert)
	}
	if strings.Contains(res.Msg.String(), "mysql") {
		t.Errorf("response carries an SSH command: %v", res.Msg)
	}
}

func TestSSHExecAuditRecordsTheResult(t *testing.T) {
	backend := sshtest.Start(t)
	runner, err := nlssh.New(nlssh.Config{KeyPath: backend.KeyPath, InsecureSkipHostKey: true, User: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	st := &historyStore{server: store.Server{ID: "srv-1", Host: "127.0.0.1", SSH: &store.ServerSSH{Enabled: true, Port: uint32(backend.Port)}}}
	srv := newHistoryServer(t, st, runner)
	client := neolinev1connect.NewSshServiceClient(srv.Client(), srv.URL+BasePath)
	ctx := context.Background()

	if _, err := client.Exec(ctx, adminReq(&pb.SshServiceExecRequest{ServerId: "srv-1", Command: "out hidden; exit 4"})); err != nil {
		t.Fatal(err)
	}
	_, err = client.Exec(ctx, adminReq(&pb.SshServiceExecRequest{ServerId: "srv-1", Command: "sleep 30s", TimeoutSeconds: 1}))
	assertCode(t, err, connect.CodeDeadlineExceeded)
	_, err = client.Exec(ctx, adminReq(&pb.SshServiceExecRequest{ServerId: "srv-1"}))
	assertCode(t, err, connect.CodeInvalidArgument)

	st.mu.Lock()
	defer st.mu.Unlock()
	ran, timedOut, rejected := st.audits[0], st.audits[1], st.audits[2]
	if ran.Metadata["ssh_status"] != "failed" || ran.Metadata["exit_code"] != "4" || ran.Path != store.AuditPathSSHExec || ran.ResourceID != "srv-1" {
		t.Errorf("ran = %+v", ran)
	}
	if timedOut.Metadata["ssh_status"] != "timed_out" || timedOut.Metadata["exit_code"] != "" {
		t.Errorf("timed out = %+v", timedOut)
	}
	if len(rejected.Metadata) != 0 {
		t.Errorf("a rejected call must not claim the command ran: %+v", rejected)
	}
}

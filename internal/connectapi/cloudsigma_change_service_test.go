package connectapi

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/change"
	"github.com/orvice/FishOps/internal/cloudsigma/cloudsigmatest"
	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
	"github.com/orvice/FishOps/pkg/proto/neoline/v1/neolinev1connect"
)

// changeStore keeps at most one change, which is all these tests need.
type changeStore struct {
	*historyStore
	mu sync.Mutex
	op *change.Operation
}

func (s *changeStore) find(match func(change.Operation) bool) (change.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.op == nil || !match(*s.op) {
		return change.Operation{}, change.ErrNotFound
	}
	op := *s.op
	op.Writes, op.Checks = slices.Clone(op.Writes), slices.Clone(op.Checks)
	return op, nil
}

func (s *changeStore) CreateCloudSigmaChange(_ context.Context, op change.Operation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.op = &op
	return nil
}
func (s *changeStore) GetCloudSigmaChange(_ context.Context, serverID, id string) (change.Operation, error) {
	return s.find(func(op change.Operation) bool { return op.ServerID == serverID && op.ID == id })
}
func (s *changeStore) FindCloudSigmaChangeByKey(_ context.Context, _, key string) (change.Operation, error) {
	return s.find(func(op change.Operation) bool { return op.IdempotencyKey == key })
}
func (s *changeStore) FindCloudSigmaChangeInFlight(context.Context, cloudsigma.Region, string) (change.Operation, error) {
	return s.find(func(op change.Operation) bool { return op.Status.InFlight() })
}
func (s *changeStore) ListCloudSigmaChanges(context.Context, string, int64, string) ([]change.Operation, string, error) {
	op, err := s.find(func(change.Operation) bool { return true })
	if err != nil {
		return nil, "", nil
	}
	return []change.Operation{op}, "", nil
}
func (s *changeStore) ListDueCloudSigmaChanges(_ context.Context, now time.Time, _ int64) ([]change.Operation, error) {
	op, err := s.find(func(op change.Operation) bool { return op.Status.InFlight() && !op.NextRunAt.After(now) })
	if err != nil {
		return nil, nil
	}
	return []change.Operation{op}, nil
}
func (s *changeStore) UpdateCloudSigmaChange(_ context.Context, op change.Operation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	op.Version++
	s.op = &op
	return nil
}

type quietWorld struct{}

func (quietWorld) ResolveIPv4(context.Context, string) ([]netip.Addr, error) { return nil, nil }
func (quietWorld) CheckTLS(context.Context, netip.AddrPort, string) error    { return nil }
func (quietWorld) CheckHTTPS(context.Context, string) error                  { return nil }

func newChangeServer(t *testing.T) (*cloudsigmatest.Simulator, *changeStore, *change.Service, *time.Time, neolinev1connect.CloudSigmaChangeServiceClient) {
	t.Helper()
	sim := cloudsigmatest.NewSimulator()
	t.Cleanup(sim.Close)
	resolver, err := cloudsigma.NewEnvCredentialResolver("clark-test")
	if err != nil {
		t.Fatal(err)
	}
	resolver.LookupEnv = func(string) (string, bool) { return "fictional-credential", true }
	registry, err := cloudsigma.ParseRegistry(fmt.Appendf(nil, `bindings:
  - {server_id: srv-1, region: crk, instance_uuid: %s, credential_ref: clark-test, enabled: true, change: {enabled: true, verify_https_url: "https://tw1.example.com/private-path"}}
`, sim.Fixture().ServerUUID), cloudsigma.RegistryOptions{Resolver: resolver, BaseURL: sim.APIBase, AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	sessions := map[string]store.Session{}
	for _, role := range []string{store.RoleAdmin, store.RoleIPRotationViewer, store.RoleIPRotationConfigurator, store.RoleIPRotationOperator, k8s.RoleK8sViewer, k8s.RoleK8sOperator, "viewer"} {
		sessions[role+"-token"] = store.Session{Token: role + "-token", UserID: role, Email: role + "@example.com", Role: role}
	}
	st := &changeStore{historyStore: &historyStore{sessionStore: &sessionStore{sessions: sessions}, server: store.Server{ID: "srv-1"}}}
	now := time.Now()
	svc := change.New(st, registry, quietWorld{}, func(context.Context, string) (bool, error) { return false, nil }, nil,
		change.Config{Clock: func() time.Time { return now }})
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	Register(engine, st, nil, nil, nil, nil, WithCloudSigmaChanges(svc))
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	return sim, st, svc, &now, neolinev1connect.NewCloudSigmaChangeServiceClient(srv.Client(), srv.URL+BasePath)
}

func asRole[T any](role string, msg *T) *connect.Request[T] {
	req := connect.NewRequest(msg)
	if role != "" {
		req.Header().Set("Authorization", "Bearer "+role+"-token")
	}
	return req
}

func submitMessage() *pb.SubmitCloudSigmaChangeRequest {
	return &pb.SubmitCloudSigmaChangeRequest{
		ServerId: "srv-1", Mode: pb.CloudSigmaChangeMode_CLOUD_SIGMA_CHANGE_MODE_RENEW_DYNAMIC,
		ExpectedCurrentIp: "198.51.100.24", IdempotencyKey: "key-00000001",
		Acknowledgements: []pb.CloudSigmaChangeAcknowledgement{1, 2, 3, 4},
	}
}

func TestCloudSigmaChangeIsAdminOnly(t *testing.T) {
	sim, st, _, _, client := newChangeServer(t)
	ctx := context.Background()
	calls := map[string]func(role string) error{
		"settings": func(role string) error {
			_, err := client.GetCloudSigmaChangeSettings(ctx, asRole(role, &pb.GetCloudSigmaChangeSettingsRequest{ServerId: "srv-1"}))
			return err
		},
		"preflight": func(role string) error {
			_, err := client.PreflightCloudSigmaChange(ctx, asRole(role, &pb.PreflightCloudSigmaChangeRequest{ServerId: "srv-1", Mode: 1}))
			return err
		},
		"submit": func(role string) error {
			_, err := client.SubmitCloudSigmaChange(ctx, asRole(role, submitMessage()))
			return err
		},
		"get": func(role string) error {
			_, err := client.GetCloudSigmaChange(ctx, asRole(role, &pb.GetCloudSigmaChangeRequest{ServerId: "srv-1", OperationId: "x"}))
			return err
		},
		"list": func(role string) error {
			_, err := client.ListCloudSigmaChanges(ctx, asRole(role, &pb.ListCloudSigmaChangesRequest{ServerId: "srv-1"}))
			return err
		},
		"recover": func(role string) error {
			_, err := client.RecoverCloudSigmaChange(ctx, asRole(role, &pb.RecoverCloudSigmaChangeRequest{ServerId: "srv-1", OperationId: "x", Action: 1}))
			return err
		},
	}
	for name, call := range calls {
		for _, role := range []string{store.RoleIPRotationViewer, store.RoleIPRotationConfigurator, store.RoleIPRotationOperator, k8s.RoleK8sViewer, k8s.RoleK8sOperator, "viewer"} {
			if code := connect.CodeOf(call(role)); code != connect.CodePermissionDenied {
				t.Errorf("%s as %s: %v", name, role, code)
			}
		}
		if code := connect.CodeOf(call("")); code != connect.CodeUnauthenticated {
			t.Errorf("%s anonymously: %v", name, code)
		}
	}
	if len(sim.Requests()) != 0 || st.op != nil {
		t.Errorf("a refused caller reached CloudSigma (%d requests) or stored a change", len(sim.Requests()))
	}
}

func TestCloudSigmaChangeOverTheAPI(t *testing.T) {
	sim, st, svc, now, client := newChangeServer(t)
	ctx := context.Background()

	settings, err := client.GetCloudSigmaChangeSettings(ctx, asRole(store.RoleAdmin, &pb.GetCloudSigmaChangeSettingsRequest{ServerId: "srv-1"}))
	if err != nil || !settings.Msg.Settings.Configured || settings.Msg.Settings.VerifyHttpsHost != "tw1.example.com" {
		t.Fatalf("settings = %v, %v", settings, err)
	}
	if strings.Contains(settings.Msg.String(), "private-path") {
		t.Error("the verification URL path was returned")
	}
	other, err := client.GetCloudSigmaChangeSettings(ctx, asRole(store.RoleAdmin, &pb.GetCloudSigmaChangeSettingsRequest{ServerId: "srv-2"}))
	if err != nil || other.Msg.Settings.Configured {
		t.Fatalf("an unbound server: %v, %v", other, err)
	}

	preflight, err := client.PreflightCloudSigmaChange(ctx, asRole(store.RoleAdmin, &pb.PreflightCloudSigmaChangeRequest{ServerId: "srv-1", Mode: 1}))
	if err != nil {
		t.Fatal(err)
	}
	plan := preflight.Msg.Plan
	if len(plan.Blocks) != 0 || plan.CurrentIp != "198.51.100.24" || plan.AssignmentMode != "dhcp" || plan.Rollback.State != "unavailable" || len(plan.RequiredAcknowledgements) != 4 {
		t.Fatalf("plan = %v", plan)
	}
	missing, err := client.PreflightCloudSigmaChange(ctx, asRole(store.RoleAdmin, &pb.PreflightCloudSigmaChangeRequest{ServerId: "srv-1", Mode: 2, TargetIp: "192.0.2.44"}))
	if err != nil || !slices.Equal(missing.Msg.Plan.Blocks, []string{"target_address_not_owned"}) {
		t.Fatalf("plan for an address the account does not hold = %v, %v", missing, err)
	}

	for name, tc := range map[string]struct {
		edit func(*pb.SubmitCloudSigmaChangeRequest)
		code connect.Code
	}{
		"no acknowledgement": {func(m *pb.SubmitCloudSigmaChangeRequest) { m.Acknowledgements = m.Acknowledgements[1:] }, connect.CodeInvalidArgument},
		"no mode":            {func(m *pb.SubmitCloudSigmaChangeRequest) { m.Mode = 0 }, connect.CodeInvalidArgument},
		"stale address":      {func(m *pb.SubmitCloudSigmaChangeRequest) { m.ExpectedCurrentIp = "198.51.100.99" }, connect.CodeFailedPrecondition},
		"unbound":            {func(m *pb.SubmitCloudSigmaChangeRequest) { m.ServerId = "srv-2" }, connect.CodeFailedPrecondition},
	} {
		msg := submitMessage()
		tc.edit(msg)
		if _, err := client.SubmitCloudSigmaChange(ctx, asRole(store.RoleAdmin, msg)); connect.CodeOf(err) != tc.code {
			t.Errorf("%s: %v, want %v", name, err, tc.code)
		}
	}

	// The answer to the start is lost and it did not work, so a person has to act.
	sim.FailNext(cloudsigmatest.WriteStart, cloudsigmatest.Fault{Drop: true})
	submitted, err := client.SubmitCloudSigmaChange(ctx, asRole(store.RoleAdmin, submitMessage()))
	if err != nil {
		t.Fatal(err)
	}
	id := submitted.Msg.Change.OperationId
	run := func() *pb.CloudSigmaChange {
		for range 25 {
			svc.RunOnce(ctx)
			*now = now.Add(30 * time.Second)
		}
		got, err := client.GetCloudSigmaChange(ctx, asRole(store.RoleAdmin, &pb.GetCloudSigmaChangeRequest{ServerId: "srv-1", OperationId: id}))
		if err != nil {
			t.Fatal(err)
		}
		return got.Msg.Change
	}
	stuck := run()
	if stuck.Status != pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_NEEDS_ATTENTION || stuck.Code != "start_unconfirmed" || !stuck.CanStart || stuck.InstanceStatus != "stopped" {
		t.Fatalf("change = %v", stuck)
	}
	if _, err := client.RecoverCloudSigmaChange(ctx, asRole(store.RoleAdmin, &pb.RecoverCloudSigmaChangeRequest{ServerId: "srv-1", OperationId: id})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("recover without an action: %v", err)
	}
	if _, err := client.RecoverCloudSigmaChange(ctx, asRole(store.RoleAdmin, &pb.RecoverCloudSigmaChangeRequest{ServerId: "srv-1", OperationId: id,
		Action: pb.CloudSigmaChangeRecovery_CLOUD_SIGMA_CHANGE_RECOVERY_START})); err != nil {
		t.Fatal(err)
	}
	done := run()
	if done.Status != pb.CloudSigmaChangeStatus_CLOUD_SIGMA_CHANGE_STATUS_UNCHANGED || done.FinishedAt == nil || done.CanStart {
		t.Fatalf("change = %v", done)
	}
	if _, err := client.RecoverCloudSigmaChange(ctx, asRole(store.RoleAdmin, &pb.RecoverCloudSigmaChangeRequest{ServerId: "srv-1", OperationId: id,
		Action: pb.CloudSigmaChangeRecovery_CLOUD_SIGMA_CHANGE_RECOVERY_CLOSE})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("close a finished change: %v", err)
	}
	list, err := client.ListCloudSigmaChanges(ctx, asRole(store.RoleAdmin, &pb.ListCloudSigmaChangesRequest{ServerId: "srv-1"}))
	if err != nil || len(list.Msg.Changes) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}

	st.historyStore.mu.Lock()
	defer st.historyStore.mu.Unlock()
	audited := map[string]bool{}
	for _, row := range st.audits {
		if row.ResourceType != "cloudsigma_change" || row.ActorEmail != "admin@example.com" {
			t.Errorf("audit row %+v", row)
		}
		audited[row.Action+" "+row.Metadata["operation_id"]+row.Metadata["recovery"]] = true
	}
	for _, want := range []string{"preflight ", "execute " + id, "execute start"} {
		if !audited[want] {
			t.Errorf("no audit row %q in %v", want, audited)
		}
	}
}

func TestCloudSigmaChangeWithoutBindings(t *testing.T) {
	st := &historyStore{}
	srv := newHistoryServer(t, st, nil)
	client := neolinev1connect.NewCloudSigmaChangeServiceClient(srv.Client(), srv.URL+BasePath)
	settings, err := client.GetCloudSigmaChangeSettings(context.Background(), asRole(store.RoleAdmin, &pb.GetCloudSigmaChangeSettingsRequest{ServerId: "srv-1"}))
	if err != nil || settings.Msg.Settings.Configured {
		t.Fatalf("settings = %v, %v", settings, err)
	}
	if _, err := client.SubmitCloudSigmaChange(context.Background(), asRole(store.RoleAdmin, submitMessage())); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("submit: %v", err)
	}
}

// Every value of the domain enums must have a protobuf counterpart.
func TestCloudSigmaChangeEnumsAreMapped(t *testing.T) {
	if got, want := len(cloudSigmaStatusToProto), len(pb.CloudSigmaChangeStatus_name)-1; got != want {
		t.Errorf("%d statuses mapped, want %d", got, want)
	}
	if got, want := len(cloudSigmaAckFromProto), len(pb.CloudSigmaChangeAcknowledgement_name)-1; got != want || got != len(change.RequiredAcknowledgements) {
		t.Errorf("%d acknowledgements mapped, want %d", got, want)
	}
	if got, want := len(cloudSigmaModeFromProto), len(pb.CloudSigmaChangeMode_name)-1; got != want {
		t.Errorf("%d modes mapped, want %d", got, want)
	}
}

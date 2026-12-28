package connectapi

import (
	"context"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	"github.com/gin-gonic/gin"
	"github.com/orvice/FishOps/internal/k8s"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
	"github.com/orvice/FishOps/pkg/proto/neoline/v1/neolinev1connect"
)

// notifyReadStore serves a group whose channel carries a bot token and counts
// reads, so a denial can be shown to happen before the store is reached.
type notifyReadStore struct {
	*sessionStore
	reads int
}

var notifyGroupWithSecret = store.NotifyGroup{
	ID:       "ng_1",
	Name:     "ops",
	Channels: []store.AlertChannel{{Type: "telegram", Target: "42", Extra: map[string]string{"bot_token": "secret"}}},
}

func (s *notifyReadStore) ListNotifyGroups(context.Context, int64, string) ([]store.NotifyGroup, string, error) {
	s.reads++
	return []store.NotifyGroup{notifyGroupWithSecret}, "", nil
}

func (s *notifyReadStore) GetNotifyGroup(context.Context, string) (store.NotifyGroup, error) {
	s.reads++
	return notifyGroupWithSecret, nil
}

func TestNotifyGroupReadsAreAdminOnly(t *testing.T) {
	roles := []string{store.RoleIPRotationViewer, store.RoleIPRotationConfigurator, store.RoleIPRotationOperator, k8s.RoleK8sViewer, k8s.RoleK8sOperator, "viewer"}
	sessions := map[string]store.Session{"admin-token": {Token: "admin-token", UserID: "u-admin", Email: "admin@example.com", Role: store.RoleAdmin}}
	for _, role := range roles {
		sessions["token-"+role] = store.Session{Token: "token-" + role, UserID: "u-" + role, Email: "user@example.com", Role: role}
	}
	st := &notifyReadStore{sessionStore: &sessionStore{sessions: sessions}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, st, nil, nil, nil, nil)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	client := neolinev1connect.NewNotifyGroupServiceClient(srv.Client(), srv.URL+BasePath)
	ctx := context.Background()

	for _, role := range roles {
		t.Run(role, func(t *testing.T) {
			_, err := client.ListNotifyGroups(ctx, withToken(&pb.ListNotifyGroupsRequest{}, "token-"+role))
			assertCode(t, err, connect.CodePermissionDenied)
			_, err = client.GetNotifyGroup(ctx, withToken(&pb.GetNotifyGroupRequest{NotifyGroupId: "ng_1"}, "token-"+role))
			assertCode(t, err, connect.CodePermissionDenied)
		})
	}
	if st.reads != 0 {
		t.Fatalf("denied callers reached the store %d times", st.reads)
	}

	// The edit form needs the stored channel settings, so an admin still gets them.
	res, err := client.GetNotifyGroup(ctx, adminReq(&pb.GetNotifyGroupRequest{NotifyGroupId: "ng_1"}))
	if err != nil {
		t.Fatalf("admin GetNotifyGroup: %v", err)
	}
	if got := res.Msg.GetGroup().GetChannels()[0].GetExtra()["bot_token"]; got != "secret" {
		t.Fatalf("admin sees bot_token = %q", got)
	}
}

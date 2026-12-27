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

// auditReadStore serves one recorded SSH command, the most sensitive thing an
// audit row carries, and counts reads so a denial can be shown to happen before
// the store is reached.
type auditReadStore struct {
	*sessionStore
	reads int
}

func (s *auditReadStore) ListAuditLogs(context.Context, store.AuditLogFilter, int64, string) ([]store.AuditLog, string, error) {
	s.reads++
	return []store.AuditLog{{
		ID:           "aud_1",
		Source:       "mcp",
		Action:       "ssh_exec",
		ResourceType: "ssh",
		ResourceID:   "srv_1",
		Success:      true,
		Metadata:     map[string]string{"command": "mysql -psecret"},
	}}, "", nil
}

func TestListAuditLogsIsAdminOnly(t *testing.T) {
	nonAdminRoles := []string{
		store.RoleIPRotationViewer,
		store.RoleIPRotationConfigurator,
		store.RoleIPRotationOperator,
		k8s.RoleK8sViewer,
		k8s.RoleK8sOperator,
		"viewer",
		"",
	}
	sessions := map[string]store.Session{
		"admin-token": {Token: "admin-token", UserID: "u-admin", Email: "admin@example.com", Role: store.RoleAdmin},
	}
	for _, role := range nonAdminRoles {
		sessions["token-"+role] = store.Session{Token: "token-" + role, UserID: "u-" + role, Email: "user@example.com", Role: role}
	}
	st := &auditReadStore{sessionStore: &sessionStore{sessions: sessions}}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, st, nil, nil, nil, nil)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	client := neolinev1connect.NewAuditLogServiceClient(srv.Client(), srv.URL+BasePath)
	ctx := context.Background()

	for _, role := range nonAdminRoles {
		t.Run("role="+role, func(t *testing.T) {
			_, err := client.ListAuditLogs(ctx, withToken(&pb.ListAuditLogsRequest{}, "token-"+role))
			assertCode(t, err, connect.CodePermissionDenied)
		})
	}
	_, err := client.ListAuditLogs(ctx, withToken(&pb.ListAuditLogsRequest{}, ""))
	assertCode(t, err, connect.CodeUnauthenticated)
	if st.reads != 0 {
		t.Fatalf("denied callers reached the audit store %d times", st.reads)
	}

	res, err := client.ListAuditLogs(ctx, adminReq(&pb.ListAuditLogsRequest{}))
	if err != nil {
		t.Fatalf("admin ListAuditLogs: %v", err)
	}
	if got := len(res.Msg.GetLogs()); got != 1 {
		t.Fatalf("admin got %d logs, want 1", got)
	}
}

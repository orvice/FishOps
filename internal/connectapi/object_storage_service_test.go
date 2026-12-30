package connectapi

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/orvice/FishOps/internal/objectstore"
	"github.com/orvice/FishOps/internal/store"
	"github.com/orvice/FishOps/pkg/proto/neoline/v1/neolinev1connect"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var objectStorageTestVersion = time.Date(2026, 12, 1, 2, 3, 4, 567_000_000, time.UTC)

// objectStorageTestStore implements only sessions, audit and bucket entries. The
// embedded interface panics on anything else.
type objectStorageTestStore struct {
	store.Store

	mu       sync.Mutex
	sessions map[string]store.Session
	buckets  map[string]store.ObjectStorageBucket
	audits   []store.AuditLog
	reads    int
}

func newObjectStorageTestStore() *objectStorageTestStore {
	return &objectStorageTestStore{
		sessions: map[string]store.Session{
			"admin": {UserID: "u1", Email: "admin@example.test", Role: store.RoleAdmin},
		},
		buckets: map[string]store.ObjectStorageBucket{
			"osb_1": {ID: "osb_1", Name: "prod", Provider: "wasabi", Region: "ap-northeast-1", Bucket: "logs", RootPrefix: "app/", AccessKeyID: "AK1", SecretAccessKey: "stored-secret", UpdatedAt: objectStorageTestVersion},
		},
	}
}

func (s *objectStorageTestStore) GetSession(_ context.Context, token string) (store.Session, error) {
	session, ok := s.sessions[token]
	if !ok {
		return store.Session{}, mongo.ErrNoDocuments
	}
	return session, nil
}

func (s *objectStorageTestStore) SaveAuditLog(_ context.Context, entry store.AuditLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audits = append(s.audits, entry)
	return nil
}

func (s *objectStorageTestStore) ListObjectStorageBuckets(context.Context, int64, string) ([]store.ObjectStorageBucket, string, error) {
	s.reads++
	return []store.ObjectStorageBucket{s.buckets["osb_1"]}, "", nil
}

func (s *objectStorageTestStore) GetObjectStorageBucket(_ context.Context, id string) (store.ObjectStorageBucket, error) {
	s.reads++
	b, ok := s.buckets[id]
	if !ok {
		return b, mongo.ErrNoDocuments
	}
	return b, nil
}

func (s *objectStorageTestStore) UpdateObjectStorageBucket(_ context.Context, id string, b store.ObjectStorageBucket) (store.ObjectStorageBucket, error) {
	b.ID = id
	s.buckets[id] = b
	return b, nil
}

func (s *objectStorageTestStore) lastAudit(t *testing.T) store.AuditLog {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.audits) == 0 {
		t.Fatal("no audit entry")
	}
	return s.audits[len(s.audits)-1]
}

type objectStorageFakeClient struct {
	calls int
	err   error
}

func (c *objectStorageFakeClient) List(context.Context, objectstore.Location, string, int32, string) (objectstore.Listing, error) {
	c.calls++
	return objectstore.Listing{Folders: []string{"app/2026/"}, Objects: []objectstore.Object{{Key: "app/a.png", Size: 3}}, NextToken: "n1"}, c.err
}

func (c *objectStorageFakeClient) Head(_ context.Context, _ objectstore.Location, key string) (objectstore.ObjectInfo, error) {
	c.calls++
	return objectstore.ObjectInfo{Object: objectstore.Object{Key: key, Size: 3, LastModified: time.Unix(1, 0)}, ContentType: "image/png"}, c.err
}

func (c *objectStorageFakeClient) ReadStart(context.Context, objectstore.Location, string, int64) ([]byte, bool, error) {
	c.calls++
	return []byte("object-content"), false, c.err
}

func (c *objectStorageFakeClient) PresignGet(_ context.Context, _ objectstore.Location, key string, _ objectstore.PresignOptions) (string, error) {
	c.calls++
	return "https://s3.example.test/" + key + "?X-Amz-Signature=presigned-signature", c.err
}

func objectStorageRouter(st store.Store, client objectstore.Client) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, st, nil, nil, nil, nil, WithObjectStorage(objectstore.NewManager(st, client, slog.New(slog.DiscardHandler))))
	return r
}

var objectStorageProcedures = []string{
	neolinev1connect.ObjectStorageServiceListObjectStorageBucketsProcedure,
	neolinev1connect.ObjectStorageServiceCreateObjectStorageBucketProcedure,
	neolinev1connect.ObjectStorageServiceUpdateObjectStorageBucketProcedure,
	neolinev1connect.ObjectStorageServiceDeleteObjectStorageBucketProcedure,
	neolinev1connect.ObjectStorageServiceListStorageObjectsProcedure,
	neolinev1connect.ObjectStorageServiceGetStorageObjectProcedure,
	neolinev1connect.ObjectStorageServicePreviewStorageObjectProcedure,
	neolinev1connect.ObjectStorageServicePresignStorageObjectProcedure,
}

func TestObjectStorageIsAdminOnly(t *testing.T) {
	st, client := newObjectStorageTestStore(), &objectStorageFakeClient{}
	r := objectStorageRouter(st, client)
	body := map[string]any{"objectStorageBucketId": "osb_1", "key": "app/a.png"}

	for _, role := range []string{store.RoleIPRotationViewer, store.RoleIPRotationConfigurator, store.RoleIPRotationOperator, "k8s_viewer", "k8s_operator"} {
		st.sessions[role] = store.Session{UserID: "u2", Email: "other@example.test", Role: role}
		for _, procedure := range objectStorageProcedures {
			if w := connectPost(t, r, procedure, body, "Bearer "+role); connectErrorCode(w.Body.Bytes()) != "permission_denied" {
				t.Errorf("%s as %s: %d %s", procedure, role, w.Code, w.Body)
			}
		}
	}
	for _, procedure := range objectStorageProcedures {
		if w := connectPost(t, r, procedure, body, ""); connectErrorCode(w.Body.Bytes()) != "unauthenticated" {
			t.Errorf("%s without a session: %d %s", procedure, w.Code, w.Body)
		}
	}
	if st.reads != 0 || client.calls != 0 {
		t.Errorf("refused calls reached the store %d times and the provider %d times", st.reads, client.calls)
	}
}

func TestObjectStorageNeverReturnsOrAuditsSecrets(t *testing.T) {
	st := newObjectStorageTestStore()
	r := objectStorageRouter(st, &objectStorageFakeClient{})

	w := connectPost(t, r, neolinev1connect.ObjectStorageServiceListObjectStorageBucketsProcedure, map[string]any{}, "Bearer admin")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"secretAccessKeyConfigured":true`) {
		t.Fatalf("list buckets: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "stored-secret") {
		t.Error("list returned the stored secret")
	}

	w = connectPost(t, r, neolinev1connect.ObjectStorageServiceUpdateObjectStorageBucketProcedure, map[string]any{
		"objectStorageBucketId": "osb_1",
		"bucket":                map[string]any{"name": "prod", "region": "ap-northeast-1", "bucket": "logs", "accessKeyId": "AK2", "updatedAt": "2026-12-01T02:03:04.567Z"},
		"secretAccessKey":       "rotated-secret",
	}, "Bearer admin")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "rotated-secret") {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if st.buckets["osb_1"].SecretAccessKey != "rotated-secret" {
		t.Error("rotation was not stored")
	}
	if got := st.lastAudit(t); got.Metadata["credentials_rotated"] != "true" || got.Action != "update" {
		t.Errorf("rotation audit = %+v", got)
	}

	w = connectPost(t, r, neolinev1connect.ObjectStorageServicePresignStorageObjectProcedure, map[string]any{
		"objectStorageBucketId": "osb_1", "key": "app/a.png", "disposition": "STORAGE_OBJECT_DISPOSITION_ATTACHMENT",
	}, "Bearer admin")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "presigned-signature") {
		t.Fatalf("presign: %d %s", w.Code, w.Body)
	}

	for _, entry := range st.audits {
		for _, value := range entry.Metadata {
			if strings.Contains(value, "secret") || strings.Contains(value, "presigned-signature") {
				t.Errorf("audit metadata contains a secret: %+v", entry.Metadata)
			}
		}
	}
}

func TestObjectStorageAuditNamesTheObject(t *testing.T) {
	tests := []struct {
		procedure  string
		body       map[string]any
		wantAction string
		wantKey    string
		wantValue  string
	}{
		{neolinev1connect.ObjectStorageServiceListStorageObjectsProcedure, map[string]any{"prefix": "app/2026/"}, "read", "prefix", "app/2026/"},
		{neolinev1connect.ObjectStorageServiceGetStorageObjectProcedure, map[string]any{"key": "app/a.png"}, "read", "object_key", "app/a.png"},
		{neolinev1connect.ObjectStorageServicePreviewStorageObjectProcedure, map[string]any{"key": "app/a.txt"}, "read", "object_key", "app/a.txt"},
		{neolinev1connect.ObjectStorageServicePresignStorageObjectProcedure, map[string]any{"key": "app/a.png", "disposition": "STORAGE_OBJECT_DISPOSITION_INLINE"}, "presign", "disposition", "inline"},
		// A refused read is still an attempt somebody made.
		{neolinev1connect.ObjectStorageServiceGetStorageObjectProcedure, map[string]any{"key": "other/a.png"}, "read", "object_key", "other/a.png"},
	}
	for _, tt := range tests {
		st := newObjectStorageTestStore()
		tt.body["objectStorageBucketId"] = "osb_1"
		connectPost(t, objectStorageRouter(st, &objectStorageFakeClient{}), tt.procedure, tt.body, "Bearer admin")
		got := st.lastAudit(t)
		// The row must identify the object after the entry is gone.
		if got.Metadata["bucket"] != "logs" {
			t.Errorf("%s: audit does not name the bucket: %+v", tt.procedure, got.Metadata)
		}
		if got.ResourceType != "object_storage" || got.ResourceID != "osb_1" || got.Action != tt.wantAction || got.ActorEmail != "admin@example.test" || got.Metadata[tt.wantKey] != tt.wantValue {
			t.Errorf("%s: audit = %+v", tt.procedure, got)
		}
	}
}

func TestObjectStorageUpdateOfAnOutdatedVersionIsAborted(t *testing.T) {
	st, client := newObjectStorageTestStore(), &objectStorageFakeClient{}
	r := objectStorageRouter(st, client)
	for _, bucket := range []map[string]any{
		{"name": "new", "region": "ap-northeast-1", "bucket": "logs", "accessKeyId": "AK1", "updatedAt": "2026-12-01T02:03:04.566Z"},
		{"name": "new", "region": "ap-northeast-1", "bucket": "logs", "accessKeyId": "AK1"},
	} {
		w := connectPost(t, r, neolinev1connect.ObjectStorageServiceUpdateObjectStorageBucketProcedure,
			map[string]any{"objectStorageBucketId": "osb_1", "bucket": bucket}, "Bearer admin")
		if got := connectErrorCode(w.Body.Bytes()); got != "aborted" {
			t.Errorf("updatedAt %v: %d %s", bucket["updatedAt"], w.Code, w.Body)
		}
	}
	if st.buckets["osb_1"].Name != "prod" || client.calls != 0 {
		t.Errorf("stored = %+v, provider calls = %d", st.buckets["osb_1"], client.calls)
	}
}

func TestObjectStorageFailuresKeepTheConsoleSession(t *testing.T) {
	want := map[objectstore.FailureKind]string{
		objectstore.FailureAuthentication:  "failed_precondition",
		objectstore.FailurePermission:      "failed_precondition",
		objectstore.FailureBucketNotFound:  "failed_precondition",
		objectstore.FailureWrongRegion:     "failed_precondition",
		objectstore.FailureObjectNotFound:  "not_found",
		objectstore.FailureRateLimited:     "resource_exhausted",
		objectstore.FailureNetwork:         "unavailable",
		objectstore.FailureUpstream:        "unavailable",
		objectstore.FailureInvalidResponse: "unavailable",
	}
	for kind, code := range want {
		client := &objectStorageFakeClient{err: &objectstore.RemoteError{Kind: kind, Op: "head_object"}}
		w := connectPost(t, objectStorageRouter(newObjectStorageTestStore(), client), neolinev1connect.ObjectStorageServiceGetStorageObjectProcedure,
			map[string]any{"objectStorageBucketId": "osb_1", "key": "app/a.png"}, "Bearer admin")
		// unauthenticated would sign the admin out of the console.
		if got := connectErrorCode(w.Body.Bytes()); got != code {
			t.Errorf("%s: code = %q, want %q", kind, got, code)
		}
	}
}

func TestObjectStorageWithoutAManagerSaysSo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, newObjectStorageTestStore(), nil, nil, nil, nil)
	for _, procedure := range objectStorageProcedures {
		if w := connectPost(t, r, procedure, map[string]any{}, "Bearer admin"); connectErrorCode(w.Body.Bytes()) != "failed_precondition" {
			t.Errorf("%s: %s", procedure, w.Body)
		}
	}
}

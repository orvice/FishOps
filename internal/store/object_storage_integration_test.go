package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestObjectStorageBucketLifecycle(t *testing.T) {
	uri := testMongoURI()
	if uri == "" {
		t.Skip("FISHOPS_TEST_MONGO_URI not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("neoline_object_storage_test_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	s := &MongoStore{client: client, database: db}
	// Startup creates the indexes on every boot.
	for range 2 {
		if err := s.EnsureObjectStorageIndexes(ctx); err != nil {
			t.Fatal(err)
		}
	}

	first, err := s.CreateObjectStorageBucket(ctx, ObjectStorageBucket{Name: "prod", Provider: ObjectStorageProviderWasabi, Region: "ap-northeast-1", Bucket: "logs", AccessKeyID: "AK1", SecretAccessKey: "sk1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first.ID, "osb_") {
		t.Errorf("id = %q, want an osb_ prefix", first.ID)
	}
	stored, err := s.GetObjectStorageBucket(ctx, first.ID)
	if err != nil || stored.SecretAccessKey != "sk1" {
		t.Fatalf("get = %+v, %v", stored, err)
	}
	if raw, _ := json.Marshal(stored); strings.Contains(string(raw), "sk1") {
		t.Errorf("JSON contains the secret: %s", raw)
	}

	if _, err := s.CreateObjectStorageBucket(ctx, ObjectStorageBucket{Name: "prod"}); !errors.Is(err, ErrObjectStorageBucketNameTaken) {
		t.Errorf("duplicate create: %v", err)
	}
	second, err := s.CreateObjectStorageBucket(ctx, ObjectStorageBucket{Name: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	second.Name = "prod"
	if _, err := s.UpdateObjectStorageBucket(ctx, second.ID, second); !errors.Is(err, ErrObjectStorageBucketNameTaken) {
		t.Errorf("duplicate rename: %v", err)
	}

	stored.RootPrefix = "app/"
	stored.CreatedAt = time.Time{}
	updated, err := s.UpdateObjectStorageBucket(ctx, first.ID, stored)
	if err != nil || updated.RootPrefix != "app/" || updated.CreatedAt.IsZero() {
		t.Errorf("update = %+v, %v", updated, err)
	}

	// stored is now one version behind, so saving it must not undo the last update.
	stored.RootPrefix = ""
	if _, err := s.UpdateObjectStorageBucket(ctx, first.ID, stored); !errors.Is(err, ErrObjectStorageBucketChanged) {
		t.Errorf("update of an outdated version: %v", err)
	}
	// A returned entry can be updated again without reading it back, even within the
	// same millisecond.
	for range 5 {
		previous := updated.UpdatedAt
		if updated, err = s.UpdateObjectStorageBucket(ctx, first.ID, updated); err != nil {
			t.Fatal(err)
		}
		if !updated.UpdatedAt.After(previous) {
			t.Errorf("version stayed at %v", previous)
		}
	}
	if current, err := s.GetObjectStorageBucket(ctx, first.ID); err != nil || current.RootPrefix != "app/" || !current.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Errorf("stored = %+v, %v, want %+v", current, err, updated)
	}

	page, next, err := s.ListObjectStorageBuckets(ctx, 1, "")
	if err != nil || len(page) != 1 || next == "" {
		t.Errorf("first page = %d entries, next %q, %v", len(page), next, err)
	}

	if err := s.DeleteObjectStorageBucket(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObjectStorageBucket(ctx, first.ID); !IsNotFound(err) {
		t.Errorf("second delete: %v", err)
	}
	if _, err := s.UpdateObjectStorageBucket(ctx, first.ID, stored); !IsNotFound(err) {
		t.Errorf("update after delete: %v", err)
	}
}

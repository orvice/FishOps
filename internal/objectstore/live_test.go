package objectstore

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/orvice/FishOps/internal/store"
)

// TestLiveBucket reads a real bucket. It never writes. It is skipped unless
// FISHOPS_TEST_S3_BUCKET is set, together with FISHOPS_TEST_S3_REGION,
// FISHOPS_TEST_S3_ACCESS_KEY_ID and FISHOPS_TEST_S3_SECRET_ACCESS_KEY.
//
// The bucket needs at least one non-empty object at its top level or inside a
// folder. FISHOPS_TEST_S3_ENDPOINT points the test at another S3 server; without it
// the request goes to Wasabi.
func TestLiveBucket(t *testing.T) {
	bucket := os.Getenv("FISHOPS_TEST_S3_BUCKET")
	if bucket == "" {
		t.Skip("FISHOPS_TEST_S3_BUCKET not set")
	}
	client := NewWasabiClient()
	if endpoint := os.Getenv("FISHOPS_TEST_S3_ENDPOINT"); endpoint != "" {
		client = newS3Client(func(string) string { return endpoint })
	}
	ctx := context.Background()
	m := NewManager(&fakeStore{buckets: map[string]store.ObjectStorageBucket{}}, client, slog.New(slog.DiscardHandler))
	input := BucketInput{
		Name:            "live",
		Region:          os.Getenv("FISHOPS_TEST_S3_REGION"),
		Bucket:          bucket,
		AccessKeyID:     os.Getenv("FISHOPS_TEST_S3_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("FISHOPS_TEST_S3_SECRET_ACCESS_KEY"),
	}
	entry, err := m.CreateBucket(ctx, input)
	if err != nil {
		t.Fatalf("verify bucket: %v", err)
	}

	object := firstObject(t, m, entry)
	details, err := m.Object(ctx, entry, object.Key)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if details.Size != object.Size || details.ETag != object.ETag {
		t.Errorf("head = %+v, listing = %+v", details.Object, object)
	}

	data, truncated, err := client.ReadStart(ctx, location(entry), object.Key, 1)
	if err != nil {
		t.Fatalf("range read: %v", err)
	}
	if len(data) != 1 || truncated != (object.Size > 1) {
		t.Errorf("range read returned %d bytes, truncated=%v, size %d", len(data), truncated, object.Size)
	}

	presigned, err := m.PresignDownload(ctx, entry, object.Key)
	if err != nil {
		t.Fatalf("presign: %v", err)
	}
	res, err := http.Get(presigned.URL)
	if err != nil {
		t.Fatal("presigned download failed") // The error would print the URL.
	}
	defer res.Body.Close()
	first := make([]byte, 1)
	_, _ = io.ReadFull(res.Body, first)
	if res.StatusCode != http.StatusOK || first[0] != data[0] {
		t.Errorf("presigned download: status %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", got)
	}

	t.Run("wrong secret", func(t *testing.T) {
		bad := input
		bad.SecretAccessKey = "wrong"
		_, err := m.CreateBucket(ctx, bad)
		if remote, ok := AsRemote(err); !ok || remote.Kind != FailureAuthentication {
			t.Errorf("err = %v, want authentication", err)
		}
	})
	t.Run("wrong secret for an object", func(t *testing.T) {
		bad := entry
		bad.SecretAccessKey = "wrong"
		_, err := m.Object(ctx, bad, object.Key)
		if remote, ok := AsRemote(err); !ok || remote.Kind != FailureAuthentication {
			t.Errorf("err = %v, want authentication", err)
		}
	})
	t.Run("missing object", func(t *testing.T) {
		_, err := m.Object(ctx, entry, "fishops-live-test/does-not-exist")
		if remote, ok := AsRemote(err); !ok || remote.Kind != FailureObjectNotFound {
			t.Errorf("err = %v, want object_not_found", err)
		}
	})
}

// firstObject walks down the first folders until it finds a non-empty object.
func firstObject(t *testing.T, m *Manager, bucket store.ObjectStorageBucket) Object {
	t.Helper()
	prefix := ""
	for range 10 {
		page, err := m.List(context.Background(), bucket, prefix, 0, "")
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, o := range page.Objects {
			if o.Size > 0 {
				return o
			}
		}
		if len(page.Folders) == 0 {
			break
		}
		prefix = page.Folders[0]
	}
	t.Fatal("found no non-empty object")
	return Object{}
}

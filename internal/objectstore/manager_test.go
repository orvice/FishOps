package objectstore

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type fakeStore struct {
	Store
	buckets map[string]store.ObjectStorageBucket
}

func (s *fakeStore) CreateObjectStorageBucket(_ context.Context, b store.ObjectStorageBucket) (store.ObjectStorageBucket, error) {
	b.ID = "osb_new"
	s.buckets[b.ID] = b
	return b, nil
}

func (s *fakeStore) GetObjectStorageBucket(_ context.Context, id string) (store.ObjectStorageBucket, error) {
	b, ok := s.buckets[id]
	if !ok {
		return b, mongo.ErrNoDocuments
	}
	return b, nil
}

func (s *fakeStore) UpdateObjectStorageBucket(_ context.Context, id string, b store.ObjectStorageBucket) (store.ObjectStorageBucket, error) {
	if !b.UpdatedAt.Equal(s.buckets[id].UpdatedAt) {
		return store.ObjectStorageBucket{}, store.ErrObjectStorageBucketChanged
	}
	b.ID, b.UpdatedAt = id, b.UpdatedAt.Add(time.Second)
	s.buckets[id] = b
	return b, nil
}

// fakeClient records what was asked of the provider.
type fakeClient struct {
	calls   []string
	lastLoc Location
	listing Listing
	info    ObjectInfo
	data    []byte
	cut     bool
	err     error
	presign PresignOptions
	// onList runs while the provider is being asked for a listing.
	onList func()
}

func (c *fakeClient) List(_ context.Context, loc Location, prefix string, _ int32, _ string) (Listing, error) {
	c.calls, c.lastLoc = append(c.calls, "list "+prefix), loc
	if c.onList != nil {
		c.onList()
	}
	return c.listing, c.err
}

func (c *fakeClient) Head(_ context.Context, _ Location, key string) (ObjectInfo, error) {
	c.calls = append(c.calls, "head "+key)
	info := c.info
	info.Key = key
	return info, c.err
}

func (c *fakeClient) ReadStart(_ context.Context, _ Location, key string, _ int64) ([]byte, bool, error) {
	c.calls = append(c.calls, "read "+key)
	return c.data, c.cut, c.err
}

func (c *fakeClient) PresignGet(_ context.Context, _ Location, key string, opts PresignOptions) (string, error) {
	c.calls, c.presign = append(c.calls, "presign "+key), opts
	return "https://example.test/" + key, c.err
}

var testBucket = store.ObjectStorageBucket{
	ID: "osb_1", Name: "prod", Provider: "wasabi", Region: "ap-northeast-1", Bucket: "logs", RootPrefix: "app/",
	AccessKeyID: "AK1", SecretAccessKey: "sk1", UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
}

func newTestManager() (*Manager, *fakeStore, *fakeClient) {
	st := &fakeStore{buckets: map[string]store.ObjectStorageBucket{testBucket.ID: testBucket}}
	c := &fakeClient{}
	return NewManager(st, c, slog.New(slog.DiscardHandler)), st, c
}

func validInput() BucketInput {
	return BucketInput{Name: "prod", Region: "ap-northeast-1", Bucket: "logs", RootPrefix: "app/", AccessKeyID: "AK1", UpdatedAt: testBucket.UpdatedAt}
}

func TestReadsNeverLeaveTheRootPrefix(t *testing.T) {
	ctx := context.Background()
	for _, p := range []string{"", "other/file.txt", "app", "application/x.txt", "/app/x.txt", "app/../other/x.txt", "app/./x.txt", "app/..", "app/x\x00", "app/\xff", "app/" + strings.Repeat("k", 1024)} {
		m, _, c := newTestManager()
		calls := map[string]func() error{
			"object":   func() error { _, err := m.Object(ctx, testBucket, p); return err },
			"preview":  func() error { _, err := m.Preview(ctx, testBucket, p); return err },
			"download": func() error { _, err := m.PresignDownload(ctx, testBucket, p); return err },
			"image":    func() error { _, err := m.PresignImage(ctx, testBucket, p); return err },
		}
		// An empty prefix is the root prefix itself.
		if p != "" {
			calls["list"] = func() error { _, err := m.List(ctx, testBucket, p, 0, ""); return err }
		}
		for name, call := range calls {
			if err := call(); !errors.Is(err, ErrOutsideRootPrefix) && !errors.Is(err, ErrInvalidInput) {
				t.Errorf("%s %.40q: err = %v, want a refusal", name, p, err)
			}
		}
		if len(c.calls) != 0 {
			t.Errorf("%.40q reached the provider: %v", p, c.calls)
		}
	}
}

func TestListDefaultsToTheRootPrefixAndHidesTheFolderMarker(t *testing.T) {
	m, _, c := newTestManager()
	c.listing = Listing{Objects: []Object{{Key: "app/"}, {Key: "app/a.txt"}}}
	page, err := m.List(context.Background(), testBucket, "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Prefix != "app/" || c.calls[0] != "list app/" {
		t.Errorf("prefix = %q, calls = %v", page.Prefix, c.calls)
	}
	if len(page.Objects) != 1 || page.Objects[0].Key != "app/a.txt" {
		t.Errorf("objects = %+v", page.Objects)
	}

	// A partial name is a filter, so an object with exactly that name is a match.
	c.listing = Listing{Objects: []Object{{Key: "app/a.txt"}}}
	if page, err = m.List(context.Background(), testBucket, "app/a.txt", 0, ""); err != nil || len(page.Objects) != 1 {
		t.Errorf("exact match: objects = %+v, err = %v", page.Objects, err)
	}
}

func TestCreateStoresNothingUntilTheKeyWorks(t *testing.T) {
	m, st, c := newTestManager()
	delete(st.buckets, "osb_1")
	input := validInput()
	input.RootPrefix = "/app/logs"
	input.SecretAccessKey = "sk"

	c.err = &RemoteError{Kind: FailurePermission, Op: "list_objects"}
	if _, err := m.CreateBucket(context.Background(), input); err == nil {
		t.Fatal("create succeeded with a rejected key")
	}
	if len(st.buckets) != 0 {
		t.Fatal("a rejected key was stored")
	}

	c.err = nil
	got, err := m.CreateBucket(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if got.RootPrefix != "app/logs/" || got.Provider != "wasabi" || got.CredentialsVerifiedAt == nil {
		t.Errorf("created = %+v", got)
	}
}

func TestUpdateVerifiesOnlyWhatMatters(t *testing.T) {
	tests := []struct {
		name       string
		change     func(*BucketInput)
		clientErr  error
		wantErr    bool
		wantVerify bool
		wantSecret string
	}{
		{"rename", func(in *BucketInput) { in.Name = "new" }, nil, false, false, "sk1"},
		{"other bucket, stored secret", func(in *BucketInput) { in.Bucket = "backup" }, nil, false, true, "sk1"},
		{"wider root prefix", func(in *BucketInput) { in.RootPrefix = "" }, nil, false, true, "sk1"},
		{"rotation", func(in *BucketInput) { in.AccessKeyID, in.SecretAccessKey = "AK2", "sk2" }, nil, false, true, "sk2"},
		{"failed rotation", func(in *BucketInput) { in.AccessKeyID, in.SecretAccessKey = "AK2", "sk2" }, &RemoteError{Kind: FailureAuthentication}, true, true, "sk1"},
		{"new key id without its secret", func(in *BucketInput) { in.AccessKeyID = "AK2" }, nil, true, false, "sk1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, st, c := newTestManager()
			c.err = tt.clientErr
			input := validInput()
			tt.change(&input)
			_, err := m.UpdateBucket(context.Background(), "osb_1", input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if verified := len(c.calls) > 0; verified != tt.wantVerify {
				t.Errorf("verified = %v, want %v", verified, tt.wantVerify)
			}
			stored := st.buckets["osb_1"]
			if stored.SecretAccessKey != tt.wantSecret {
				t.Errorf("stored secret = %q, want %q", stored.SecretAccessKey, tt.wantSecret)
			}
			if tt.wantErr && stored.AccessKeyID != "AK1" {
				t.Errorf("a refused update changed the entry: %+v", stored)
			}
		})
	}
}

// Both changes below would be undone by an update that started from the older version:
// a narrower root prefix, and a rotated key.
func TestUpdateDoesNotUndoANewerChange(t *testing.T) {
	newer := testBucket
	newer.RootPrefix = "app/public/"
	newer.AccessKeyID, newer.SecretAccessKey = "AK2", "sk2"
	newer.UpdatedAt = testBucket.UpdatedAt.Add(time.Minute)

	rename := validInput()
	rename.Name = "new"
	rotate := validInput()
	rotate.AccessKeyID, rotate.SecretAccessKey = "AK3", "sk3"
	noVersion := rename
	noVersion.UpdatedAt = time.Time{}

	tests := []struct {
		name  string
		input BucketInput
		// during saves the newer version while the submitted key is being verified,
		// instead of before the update starts.
		during bool
	}{
		{"changed before the update", rename, false},
		{"changed during verification", rotate, true},
		{"version missing", noVersion, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, st, c := newTestManager()
			change := func() { st.buckets["osb_1"] = newer }
			if tt.during {
				c.onList = change
			} else {
				change()
			}
			if _, err := m.UpdateBucket(context.Background(), "osb_1", tt.input); !errors.Is(err, store.ErrObjectStorageBucketChanged) {
				t.Errorf("err = %v, want ErrObjectStorageBucketChanged", err)
			}
			if st.buckets["osb_1"] != newer {
				t.Errorf("stored = %+v, want the newer version", st.buckets["osb_1"])
			}
			if verified := len(c.calls) > 0; verified != tt.during {
				t.Errorf("verified = %v, want %v", verified, tt.during)
			}
		})
	}
}

func TestInvalidBucketSettingsAreRefused(t *testing.T) {
	for name, change := range map[string]func(*BucketInput){
		"no name":            func(in *BucketInput) { in.Name = " " },
		"other provider":     func(in *BucketInput) { in.Provider = "aws" },
		"region with a host": func(in *BucketInput) { in.Region = "evil.example/x" },
		"region with a dot":  func(in *BucketInput) { in.Region = "ap-northeast-1.evil" },
		"bucket with a path": func(in *BucketInput) { in.Bucket = "logs/other" },
		"no key id":          func(in *BucketInput) { in.AccessKeyID = "" },
		"no secret":          func(in *BucketInput) { in.SecretAccessKey = "" },
		"dot-dot prefix":     func(in *BucketInput) { in.RootPrefix = "a/../b" },
	} {
		t.Run(name, func(t *testing.T) {
			m, _, c := newTestManager()
			input := validInput()
			input.SecretAccessKey = "sk"
			change(&input)
			if _, err := m.CreateBucket(context.Background(), input); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if len(c.calls) != 0 {
				t.Fatal("contacted the provider")
			}
		})
	}
}

func TestPreviewKinds(t *testing.T) {
	tests := []struct {
		key, contentType, encoding string
		size                       int64
		want                       PreviewKind
		wantType                   string
	}{
		{key: "a.log", contentType: "application/octet-stream", want: PreviewText},
		{key: "a", contentType: "text/plain; charset=utf-8", want: PreviewText},
		{key: "a.JPG", contentType: "binary/octet-stream", want: PreviewImage, wantType: "image/jpeg"},
		{key: "a", contentType: "image/png", want: PreviewImage, wantType: "image/png"},
		{key: "a.png", contentType: "text/html", want: PreviewImage, wantType: "image/png"},
		{key: "a.svg", contentType: "image/svg+xml", want: PreviewText},
		{key: "a.html", contentType: "text/html", want: PreviewText},
		{key: "a.json", contentType: "application/json", encoding: "gzip", want: PreviewNone},
		{key: "a.png", size: MaxImagePreviewBytes + 1, want: PreviewNone},
		{key: "a.zip", contentType: "application/zip", want: PreviewNone},
	}
	for _, tt := range tests {
		kind, contentType := classifyPreview(ObjectInfo{Object: Object{Key: tt.key, Size: tt.size}, ContentType: tt.contentType, ContentEncoding: tt.encoding})
		if kind != tt.want || contentType != tt.wantType {
			t.Errorf("%s (%s): got %s %q, want %s %q", tt.key, tt.contentType, kind, contentType, tt.want, tt.wantType)
		}
	}
}

func TestPresignImageRefusesDocuments(t *testing.T) {
	m, _, c := newTestManager()
	c.info = ObjectInfo{ContentType: "text/html"}
	if _, err := m.PresignImage(context.Background(), testBucket, "app/page.html"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	// The response type comes from FishOps, not from the object.
	if _, err := m.PresignImage(context.Background(), testBucket, "app/really-html.png"); err != nil {
		t.Fatal(err)
	}
	if c.presign.ContentType != "image/png" || c.presign.Expires != PresignTTL {
		t.Errorf("presign options = %+v", c.presign)
	}
}

func TestPreviewDecodesTextAndRecognisesBinary(t *testing.T) {
	tests := []struct {
		name       string
		data       string
		cut        bool
		want       string
		wantBinary bool
	}{
		{"plain", "日志\n", false, "日志\n", false},
		{"cut inside a character", "ok日"[:4], true, "ok", false},
		{"cut after a character", "ok日", true, "ok日", false},
		{"broken but not cut", "ok日"[:4], false, "", true},
		{"nul bytes", "a\x00b", false, "", true},
		{"empty", "", false, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _, c := newTestManager()
			c.data, c.cut = []byte(tt.data), tt.cut
			got, err := m.Preview(context.Background(), testBucket, "app/x")
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != tt.want || got.Binary != tt.wantBinary {
				t.Errorf("got %+v, want text %q binary %v", got, tt.want, tt.wantBinary)
			}
		})
	}
}

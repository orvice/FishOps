package objectstore

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/orvice/FishOps/internal/store"
)

const (
	defaultPageSize = 100
	maxPageSize     = 1000
	maxKeyBytes     = 1024
	// PresignTTL is how long a presigned URL works.
	PresignTTL = 5 * time.Minute
)

var (
	// The endpoint host is built from the region, so this pattern is also what keeps
	// requests, and the key pair that signs them, on wasabisys.com.
	regionPattern = regexp.MustCompile(`^[a-z]{2}-[a-z]+-[0-9]{1,2}$`)
	bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
)

// Store is the persistence this package needs.
type Store interface {
	ListObjectStorageBuckets(ctx context.Context, limit int64, pageToken string) ([]store.ObjectStorageBucket, string, error)
	CreateObjectStorageBucket(ctx context.Context, bucket store.ObjectStorageBucket) (store.ObjectStorageBucket, error)
	GetObjectStorageBucket(ctx context.Context, id string) (store.ObjectStorageBucket, error)
	UpdateObjectStorageBucket(ctx context.Context, id string, bucket store.ObjectStorageBucket) (store.ObjectStorageBucket, error)
	DeleteObjectStorageBucket(ctx context.Context, id string) error
}

// BucketInput is what an admin submits for a bucket entry.
type BucketInput struct {
	Name        string
	Provider    string
	Region      string
	Bucket      string
	RootPrefix  string
	AccessKeyID string
	// SecretAccessKey may be empty on update to keep the stored one.
	SecretAccessKey string
	// UpdatedAt is the version an update is based on, as it was read. An entry that
	// changed since then is not overwritten. It is ignored on create.
	UpdatedAt time.Time
}

// DirectoryPage is one page of a folder.
type DirectoryPage struct {
	Listing
	// Prefix is what was listed after the root prefix was applied.
	Prefix string
}

// ObjectDetails is an object's metadata and how it can be previewed.
type ObjectDetails struct {
	ObjectInfo
	Preview PreviewKind
}

// TextPreview is the start of an object as text.
type TextPreview struct {
	Text      string
	Truncated bool
	// Binary means the content is not text, so none of it is returned.
	Binary bool
}

// PresignedURL grants read access to one object until ExpiresAt.
type PresignedURL struct {
	URL       string
	ExpiresAt time.Time
}

// Manager owns the rules for bucket entries and for what may be read through them.
type Manager struct {
	store  Store
	client Client
	logger *slog.Logger
}

// NewManager builds a manager. A nil logger falls back to the default one.
func NewManager(st Store, client Client, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{store: st, client: client, logger: logger}
}

// ListBuckets returns one page of bucket entries.
func (m *Manager) ListBuckets(ctx context.Context, limit int64, pageToken string) ([]store.ObjectStorageBucket, string, error) {
	return m.store.ListObjectStorageBuckets(ctx, limit, pageToken)
}

// Bucket returns one bucket entry, which the methods that read objects take.
func (m *Manager) Bucket(ctx context.Context, id string) (store.ObjectStorageBucket, error) {
	if strings.TrimSpace(id) == "" {
		return store.ObjectStorageBucket{}, invalidInput("object storage bucket id is required")
	}
	return m.store.GetObjectStorageBucket(ctx, id)
}

// CreateBucket stores a bucket entry once its key pair has listed the bucket.
func (m *Manager) CreateBucket(ctx context.Context, input BucketInput) (store.ObjectStorageBucket, error) {
	bucket, err := normalizeInput(input)
	if err != nil {
		return store.ObjectStorageBucket{}, err
	}
	if bucket.SecretAccessKey == "" {
		return store.ObjectStorageBucket{}, invalidInput("secret access key is required")
	}
	if err := m.verify(ctx, &bucket); err != nil {
		return store.ObjectStorageBucket{}, err
	}
	return m.store.CreateObjectStorageBucket(ctx, bucket)
}

// UpdateBucket replaces a bucket entry. Anything but a rename is verified first, and
// a failed verification leaves the stored entry as it was.
//
// An update based on an outdated version is refused, because it would undo the newer
// change: restore a rotated key, or widen a root prefix that was just narrowed. The
// store checks the version again when it writes, as verification takes seconds.
func (m *Manager) UpdateBucket(ctx context.Context, id string, input BucketInput) (store.ObjectStorageBucket, error) {
	existing, err := m.Bucket(ctx, id)
	if err != nil {
		return store.ObjectStorageBucket{}, err
	}
	if !input.UpdatedAt.Equal(existing.UpdatedAt) {
		return store.ObjectStorageBucket{}, store.ErrObjectStorageBucketChanged
	}
	bucket, err := normalizeInput(input)
	if err != nil {
		return store.ObjectStorageBucket{}, err
	}
	if bucket.SecretAccessKey == "" {
		if bucket.AccessKeyID != existing.AccessKeyID {
			return store.ObjectStorageBucket{}, invalidInput("a new access key id needs its secret access key")
		}
		bucket.SecretAccessKey = existing.SecretAccessKey
	}
	bucket.ID, bucket.UpdatedAt = existing.ID, existing.UpdatedAt
	if location(bucket) == location(existing) && bucket.RootPrefix == existing.RootPrefix {
		bucket.CredentialsVerifiedAt = existing.CredentialsVerifiedAt
	} else if err := m.verify(ctx, &bucket); err != nil {
		return store.ObjectStorageBucket{}, err
	}
	return m.store.UpdateObjectStorageBucket(ctx, id, bucket)
}

// DeleteBucket removes a bucket entry. The bucket itself is not touched.
func (m *Manager) DeleteBucket(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return invalidInput("object storage bucket id is required")
	}
	return m.store.DeleteObjectStorageBucket(ctx, id)
}

// List returns one page of the folders and objects directly below prefix.
func (m *Manager) List(ctx context.Context, bucket store.ObjectStorageBucket, prefix string, pageSize uint32, pageToken string) (DirectoryPage, error) {
	if prefix == "" {
		prefix = bucket.RootPrefix
	} else if err := checkPath(bucket, prefix); err != nil {
		return DirectoryPage{}, err
	}
	limit := int32(defaultPageSize)
	if pageSize > 0 {
		limit = int32(min(pageSize, maxPageSize))
	}
	listing, err := m.client.List(ctx, location(bucket), prefix, limit, pageToken)
	if err != nil {
		return DirectoryPage{}, m.failed(ctx, bucket.ID, err)
	}
	// Some tools create an empty object named after the folder itself.
	objects := make([]Object, 0, len(listing.Objects))
	for _, o := range listing.Objects {
		if o.Key != prefix || !strings.HasSuffix(o.Key, "/") {
			objects = append(objects, o)
		}
	}
	listing.Objects = objects
	return DirectoryPage{Listing: listing, Prefix: prefix}, nil
}

// Object returns an object's metadata.
func (m *Manager) Object(ctx context.Context, bucket store.ObjectStorageBucket, key string) (ObjectDetails, error) {
	if err := checkPath(bucket, key); err != nil {
		return ObjectDetails{}, err
	}
	info, err := m.client.Head(ctx, location(bucket), key)
	if err != nil {
		return ObjectDetails{}, m.failed(ctx, bucket.ID, err)
	}
	kind, _ := classifyPreview(info)
	return ObjectDetails{ObjectInfo: info, Preview: kind}, nil
}

// Preview returns the start of an object as text. It does not depend on
// ObjectDetails.Preview: the content decides, so a log file without an extension
// can be read too.
func (m *Manager) Preview(ctx context.Context, bucket store.ObjectStorageBucket, key string) (TextPreview, error) {
	if err := checkPath(bucket, key); err != nil {
		return TextPreview{}, err
	}
	data, truncated, err := m.client.ReadStart(ctx, location(bucket), key, MaxTextPreviewBytes)
	if err != nil {
		return TextPreview{}, m.failed(ctx, bucket.ID, err)
	}
	text, ok := decodeText(data, truncated)
	if !ok {
		return TextPreview{Binary: true}, nil
	}
	return TextPreview{Text: text, Truncated: truncated}, nil
}

// PresignDownload returns a URL that saves the object as a file.
func (m *Manager) PresignDownload(ctx context.Context, bucket store.ObjectStorageBucket, key string) (PresignedURL, error) {
	if err := checkPath(bucket, key); err != nil {
		return PresignedURL{}, err
	}
	return m.presign(ctx, bucket, key, PresignOptions{ContentDisposition: attachmentDisposition(key)})
}

// PresignImage returns a URL that displays the object, which must be a raster image
// within MaxImagePreviewBytes. The content type is set here rather than taken from
// the object, so a mislabelled object cannot be rendered as a page.
func (m *Manager) PresignImage(ctx context.Context, bucket store.ObjectStorageBucket, key string) (PresignedURL, error) {
	if err := checkPath(bucket, key); err != nil {
		return PresignedURL{}, err
	}
	info, err := m.client.Head(ctx, location(bucket), key)
	if err != nil {
		return PresignedURL{}, m.failed(ctx, bucket.ID, err)
	}
	kind, contentType := classifyPreview(info)
	if kind != PreviewImage {
		return PresignedURL{}, invalidInput("only images up to 20 MiB can be displayed inline")
	}
	return m.presign(ctx, bucket, key, PresignOptions{ContentType: contentType, ContentDisposition: "inline"})
}

func (m *Manager) presign(ctx context.Context, bucket store.ObjectStorageBucket, key string, opts PresignOptions) (PresignedURL, error) {
	opts.Expires = PresignTTL
	// Taken before signing, so the reported expiry is never later than the real one.
	expiresAt := time.Now().UTC().Add(PresignTTL)
	url, err := m.client.PresignGet(ctx, location(bucket), key, opts)
	if err != nil {
		return PresignedURL{}, m.failed(ctx, bucket.ID, err)
	}
	return PresignedURL{URL: url, ExpiresAt: expiresAt}, nil
}

func (m *Manager) verify(ctx context.Context, bucket *store.ObjectStorageBucket) error {
	if _, err := m.client.List(ctx, location(*bucket), bucket.RootPrefix, 1, ""); err != nil {
		return m.failed(ctx, bucket.ID, err)
	}
	now := time.Now().UTC()
	bucket.CredentialsVerifiedAt = &now
	return nil
}

// failed logs a storage failure by its classification and returns it unchanged.
func (m *Manager) failed(ctx context.Context, id string, err error) error {
	if remote, ok := AsRemote(err); ok {
		m.logger.WarnContext(ctx, "object storage request failed",
			"object_storage_bucket_id", id,
			"op", remote.Op,
			"kind", string(remote.Kind),
			"http_status", remote.HTTPStatus,
			"code", remote.Code,
		)
	}
	return err
}

func location(b store.ObjectStorageBucket) Location {
	return Location{Region: b.Region, Bucket: b.Bucket, AccessKeyID: b.AccessKeyID, SecretAccessKey: b.SecretAccessKey}
}

func normalizeInput(input BucketInput) (store.ObjectStorageBucket, error) {
	out := store.ObjectStorageBucket{
		Name:            strings.TrimSpace(input.Name),
		Provider:        strings.TrimSpace(input.Provider),
		Region:          strings.TrimSpace(input.Region),
		Bucket:          strings.TrimSpace(input.Bucket),
		RootPrefix:      strings.TrimLeft(strings.TrimSpace(input.RootPrefix), "/"),
		AccessKeyID:     strings.TrimSpace(input.AccessKeyID),
		SecretAccessKey: strings.TrimSpace(input.SecretAccessKey),
	}
	if out.Provider == "" {
		out.Provider = store.ObjectStorageProviderWasabi
	}
	if out.RootPrefix != "" && !strings.HasSuffix(out.RootPrefix, "/") {
		out.RootPrefix += "/"
	}
	switch {
	case out.Name == "":
		return out, invalidInput("name is required")
	case out.Provider != store.ObjectStorageProviderWasabi:
		return out, invalidInput("unsupported object storage provider")
	case !regionPattern.MatchString(out.Region):
		return out, invalidInput("region must look like ap-northeast-1")
	case !bucketPattern.MatchString(out.Bucket):
		return out, invalidInput("invalid bucket name")
	case out.AccessKeyID == "":
		return out, invalidInput("access key id is required")
	}
	if out.RootPrefix != "" {
		if err := checkKeySyntax(out.RootPrefix); err != nil {
			return out, err
		}
	}
	return out, nil
}

// checkPath reports whether a key or listing prefix may be read through the bucket
// entry.
func checkPath(bucket store.ObjectStorageBucket, p string) error {
	if p == "" {
		return invalidInput("object key is required")
	}
	if err := checkKeySyntax(p); err != nil {
		return err
	}
	if !strings.HasPrefix(p, bucket.RootPrefix) {
		return ErrOutsideRootPrefix
	}
	return nil
}

// checkKeySyntax rejects keys no request could address reliably. S3 treats "." and
// ".." literally, but browsers and proxies resolve them inside a URL path, which
// could turn a key below the root prefix into one outside it.
func checkKeySyntax(key string) error {
	if len(key) > maxKeyBytes || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return invalidInput("invalid object path")
	}
	for segment := range strings.SplitSeq(key, "/") {
		if segment == "." || segment == ".." {
			return invalidInput("object paths with . or .. segments are not supported")
		}
	}
	return nil
}

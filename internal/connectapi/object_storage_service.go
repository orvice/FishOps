package connectapi

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/orvice/FishOps/internal/objectstore"
	"github.com/orvice/FishOps/internal/store"
	pb "github.com/orvice/FishOps/pkg/proto/neoline/v1"
)

func (s *Service) ListObjectStorageBuckets(ctx context.Context, req *connect.Request[pb.ListObjectStorageBucketsRequest]) (*connect.Response[pb.ListObjectStorageBucketsResponse], error) {
	mgr, err := s.objectStorageManager()
	if err != nil {
		return nil, err
	}
	buckets, next, err := mgr.ListBuckets(ctx, pageLimit(req.Msg.GetPageSize()), req.Msg.GetPageToken())
	if err != nil {
		return nil, toConnectError(err)
	}
	out := &pb.ListObjectStorageBucketsResponse{NextPageToken: next}
	for _, b := range buckets {
		out.Buckets = append(out.Buckets, objectStorageBucketToProto(b))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) CreateObjectStorageBucket(ctx context.Context, req *connect.Request[pb.CreateObjectStorageBucketRequest]) (*connect.Response[pb.CreateObjectStorageBucketResponse], error) {
	mgr, err := s.objectStorageManager()
	if err != nil {
		return nil, err
	}
	recordAuditMetadata(ctx, "bucket", req.Msg.GetBucket().GetBucket())
	created, err := mgr.CreateBucket(ctx, objectStorageBucketInput(req.Msg.GetBucket(), req.Msg.GetSecretAccessKey()))
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.CreateObjectStorageBucketResponse{Bucket: objectStorageBucketToProto(created)}), nil
}

func (s *Service) UpdateObjectStorageBucket(ctx context.Context, req *connect.Request[pb.UpdateObjectStorageBucketRequest]) (*connect.Response[pb.UpdateObjectStorageBucketResponse], error) {
	mgr, err := s.objectStorageManager()
	if err != nil {
		return nil, err
	}
	recordAuditMetadata(ctx, "bucket", req.Msg.GetBucket().GetBucket())
	if req.Msg.GetSecretAccessKey() != "" {
		recordAuditMetadata(ctx, "credentials_rotated", "true")
	}
	updated, err := mgr.UpdateBucket(ctx, req.Msg.GetObjectStorageBucketId(), objectStorageBucketInput(req.Msg.GetBucket(), req.Msg.GetSecretAccessKey()))
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.UpdateObjectStorageBucketResponse{Bucket: objectStorageBucketToProto(updated)}), nil
}

func (s *Service) DeleteObjectStorageBucket(ctx context.Context, req *connect.Request[pb.DeleteObjectStorageBucketRequest]) (*connect.Response[pb.DeleteObjectStorageBucketResponse], error) {
	mgr, err := s.objectStorageManager()
	if err != nil {
		return nil, err
	}
	if err := mgr.DeleteBucket(ctx, req.Msg.GetObjectStorageBucketId()); err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.DeleteObjectStorageBucketResponse{}), nil
}

func (s *Service) ListStorageObjects(ctx context.Context, req *connect.Request[pb.ListStorageObjectsRequest]) (*connect.Response[pb.ListStorageObjectsResponse], error) {
	recordAuditMetadata(ctx, "prefix", req.Msg.GetPrefix())
	mgr, bucket, err := s.openObjectStorageBucket(ctx, req.Msg.GetObjectStorageBucketId())
	if err != nil {
		return nil, err
	}
	page, err := mgr.List(ctx, bucket, req.Msg.GetPrefix(), req.Msg.GetPageSize(), req.Msg.GetPageToken())
	if err != nil {
		return nil, toConnectError(err)
	}
	out := &pb.ListStorageObjectsResponse{Folders: page.Folders, NextPageToken: page.NextToken, Prefix: page.Prefix}
	for _, o := range page.Objects {
		out.Objects = append(out.Objects, storageObjectToProto(o))
	}
	return connect.NewResponse(out), nil
}

func (s *Service) GetStorageObject(ctx context.Context, req *connect.Request[pb.GetStorageObjectRequest]) (*connect.Response[pb.GetStorageObjectResponse], error) {
	recordAuditMetadata(ctx, "object_key", req.Msg.GetKey())
	mgr, bucket, err := s.openObjectStorageBucket(ctx, req.Msg.GetObjectStorageBucketId())
	if err != nil {
		return nil, err
	}
	details, err := mgr.Object(ctx, bucket, req.Msg.GetKey())
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.GetStorageObjectResponse{
		Object:          storageObjectToProto(details.ObjectInfo.Object),
		ContentType:     details.ContentType,
		ContentEncoding: details.ContentEncoding,
		CacheControl:    details.CacheControl,
		Metadata:        details.Metadata,
		PreviewKind:     previewKindToProto(details.Preview),
	}), nil
}

func (s *Service) PreviewStorageObject(ctx context.Context, req *connect.Request[pb.PreviewStorageObjectRequest]) (*connect.Response[pb.PreviewStorageObjectResponse], error) {
	recordAuditMetadata(ctx, "object_key", req.Msg.GetKey())
	mgr, bucket, err := s.openObjectStorageBucket(ctx, req.Msg.GetObjectStorageBucketId())
	if err != nil {
		return nil, err
	}
	preview, err := mgr.Preview(ctx, bucket, req.Msg.GetKey())
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.PreviewStorageObjectResponse{
		Text:      preview.Text,
		Truncated: preview.Truncated,
		Binary:    preview.Binary,
	}), nil
}

func (s *Service) PresignStorageObject(ctx context.Context, req *connect.Request[pb.PresignStorageObjectRequest]) (*connect.Response[pb.PresignStorageObjectResponse], error) {
	// The URL is a credential, so only what it was issued for is audited.
	recordAuditMetadata(ctx, "object_key", req.Msg.GetKey())
	mgr, bucket, err := s.openObjectStorageBucket(ctx, req.Msg.GetObjectStorageBucketId())
	if err != nil {
		return nil, err
	}
	var presigned objectstore.PresignedURL
	switch req.Msg.GetDisposition() {
	case pb.StorageObjectDisposition_STORAGE_OBJECT_DISPOSITION_ATTACHMENT:
		recordAuditMetadata(ctx, "disposition", "attachment")
		presigned, err = mgr.PresignDownload(ctx, bucket, req.Msg.GetKey())
	case pb.StorageObjectDisposition_STORAGE_OBJECT_DISPOSITION_INLINE:
		recordAuditMetadata(ctx, "disposition", "inline")
		presigned, err = mgr.PresignImage(ctx, bucket, req.Msg.GetKey())
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("disposition is required"))
	}
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&pb.PresignStorageObjectResponse{
		Url:       presigned.URL,
		ExpiresAt: timeToTS(presigned.ExpiresAt),
	}), nil
}

func (s *Service) objectStorageManager() (*objectstore.Manager, error) {
	if s.objectStorage == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("object storage is not configured"))
	}
	return s.objectStorage, nil
}

// openObjectStorageBucket loads the entry a read goes through. The bucket's own name
// goes into the audit row, because the row outlives the entry, which can be pointed at
// another bucket or deleted.
func (s *Service) openObjectStorageBucket(ctx context.Context, id string) (*objectstore.Manager, store.ObjectStorageBucket, error) {
	mgr, err := s.objectStorageManager()
	if err != nil {
		return nil, store.ObjectStorageBucket{}, err
	}
	bucket, err := mgr.Bucket(ctx, id)
	if err != nil {
		return nil, store.ObjectStorageBucket{}, toConnectError(err)
	}
	recordAuditMetadata(ctx, "bucket", bucket.Bucket)
	return mgr, bucket, nil
}

func objectStorageBucketInput(b *pb.ObjectStorageBucket, secret string) objectstore.BucketInput {
	return objectstore.BucketInput{
		Name:            b.GetName(),
		Provider:        b.GetProvider(),
		Region:          b.GetRegion(),
		Bucket:          b.GetBucket(),
		RootPrefix:      b.GetRootPrefix(),
		AccessKeyID:     b.GetAccessKeyId(),
		SecretAccessKey: secret,
		UpdatedAt:       tsToTime(b.GetUpdatedAt()),
	}
}

func objectStorageBucketToProto(b store.ObjectStorageBucket) *pb.ObjectStorageBucket {
	return &pb.ObjectStorageBucket{
		Id:                        b.ID,
		Name:                      b.Name,
		Provider:                  b.Provider,
		Region:                    b.Region,
		Bucket:                    b.Bucket,
		RootPrefix:                b.RootPrefix,
		AccessKeyId:               b.AccessKeyID,
		SecretAccessKeyConfigured: b.SecretAccessKey != "",
		CredentialsVerifiedAt:     timeToTSPtr(b.CredentialsVerifiedAt),
		CreatedAt:                 timeToTS(b.CreatedAt),
		UpdatedAt:                 timeToTS(b.UpdatedAt),
	}
}

func storageObjectToProto(o objectstore.Object) *pb.StorageObject {
	return &pb.StorageObject{
		Key:          o.Key,
		Size:         o.Size,
		LastModified: timeToTS(o.LastModified),
		Etag:         o.ETag,
	}
}

func previewKindToProto(kind objectstore.PreviewKind) pb.StorageObjectPreviewKind {
	switch kind {
	case objectstore.PreviewText:
		return pb.StorageObjectPreviewKind_STORAGE_OBJECT_PREVIEW_KIND_TEXT
	case objectstore.PreviewImage:
		return pb.StorageObjectPreviewKind_STORAGE_OBJECT_PREVIEW_KIND_IMAGE
	default:
		return pb.StorageObjectPreviewKind_STORAGE_OBJECT_PREVIEW_KIND_NONE
	}
}

// objectStorageRemoteCode maps a storage failure onto a Connect code.
//
// A rejected access key is failed_precondition, not unauthenticated: the console
// treats unauthenticated as an expired FishOps session and signs the admin out.
// A missing permission is not permission_denied for the same kind of reason, since
// that code means the FishOps role is insufficient.
func objectStorageRemoteCode(kind objectstore.FailureKind) connect.Code {
	switch kind {
	case objectstore.FailureAuthentication, objectstore.FailurePermission,
		objectstore.FailureBucketNotFound, objectstore.FailureWrongRegion:
		return connect.CodeFailedPrecondition
	case objectstore.FailureObjectNotFound:
		return connect.CodeNotFound
	case objectstore.FailureRateLimited:
		return connect.CodeResourceExhausted
	default:
		return connect.CodeUnavailable
	}
}

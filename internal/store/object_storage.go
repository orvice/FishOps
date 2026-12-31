package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ObjectStorageProviderWasabi is the only storage provider the first version
// supports.
const ObjectStorageProviderWasabi = "wasabi"

// ErrObjectStorageBucketNameTaken is returned when a bucket entry's name collides
// with an existing one.
var ErrObjectStorageBucketNameTaken = errors.New("object storage bucket name already exists")

// ErrObjectStorageBucketChanged is returned when an update is based on an outdated
// version of the bucket entry.
var ErrObjectStorageBucketChanged = errors.New("the bucket settings were changed in the meantime, reload them and try again")

// ObjectStorageBucket is one bucket an admin can browse, with the key pair used to
// read it.
//
// SecretAccessKey is persisted in MongoDB (ADR-0001) but must never appear in API
// responses, audit rows or logs.
type ObjectStorageBucket struct {
	ID       string `bson:"id" json:"id"`
	Name     string `bson:"name" json:"name"`
	Provider string `bson:"provider" json:"provider"`
	Region   string `bson:"region" json:"region"`
	Bucket   string `bson:"bucket" json:"bucket"`
	// RootPrefix confines every read to keys that start with it. It is empty or
	// ends in "/".
	RootPrefix            string     `bson:"root_prefix,omitempty" json:"root_prefix,omitempty"`
	AccessKeyID           string     `bson:"access_key_id" json:"access_key_id"`
	SecretAccessKey       string     `bson:"secret_access_key" json:"-"`
	CredentialsVerifiedAt *time.Time `bson:"credentials_verified_at,omitempty" json:"credentials_verified_at,omitempty"`
	CreatedAt             time.Time  `bson:"created_at" json:"created_at"`
	// UpdatedAt is also the entry's version, see UpdateObjectStorageBucket.
	UpdatedAt time.Time `bson:"updated_at" json:"updated_at"`
}

func (s *MongoStore) objectStorageBuckets() *mongo.Collection {
	return s.database.Collection("object_storage_buckets")
}

// EnsureObjectStorageIndexes creates indexes for the object_storage_buckets
// collection.
func (s *MongoStore) EnsureObjectStorageIndexes(ctx context.Context) error {
	_, err := s.objectStorageBuckets().Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "id", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_id"),
		},
		{
			Keys:    bson.D{{Key: "name", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_name"),
		},
		{
			Keys:    bson.D{{Key: "created_at", Value: -1}},
			Options: options.Index().SetName("created_at_desc"),
		},
	})
	return err
}

func (s *MongoStore) ListObjectStorageBuckets(ctx context.Context, limit int64, pageToken string) ([]ObjectStorageBucket, string, error) {
	return findPage[ObjectStorageBucket](ctx, s.objectStorageBuckets(), bson.M{}, limit, pageToken, bson.D{{Key: "created_at", Value: -1}})
}

func (s *MongoStore) CreateObjectStorageBucket(ctx context.Context, bucket ObjectStorageBucket) (ObjectStorageBucket, error) {
	now := mongoNow()
	if bucket.ID == "" {
		bucket.ID = "osb_" + uuid.NewString()
	}
	bucket.CreatedAt = now
	bucket.UpdatedAt = now
	if _, err := s.objectStorageBuckets().InsertOne(ctx, bucket); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ObjectStorageBucket{}, ErrObjectStorageBucketNameTaken
		}
		return ObjectStorageBucket{}, err
	}
	return bucket, nil
}

func (s *MongoStore) GetObjectStorageBucket(ctx context.Context, id string) (ObjectStorageBucket, error) {
	var bucket ObjectStorageBucket
	err := s.objectStorageBuckets().FindOne(ctx, bson.M{"id": id}).Decode(&bucket)
	return bucket, err
}

// mongoNow is the current time at the precision MongoDB stores, so that a returned
// entry has the same UpdatedAt as the stored one.
func mongoNow() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// UpdateObjectStorageBucket replaces every field except id and created_at.
//
// bucket.UpdatedAt names the version the change is based on. When the stored entry
// has another one, nothing is written and ErrObjectStorageBucketChanged is returned.
func (s *MongoStore) UpdateObjectStorageBucket(ctx context.Context, id string, bucket ObjectStorageBucket) (ObjectStorageBucket, error) {
	existing, err := s.GetObjectStorageBucket(ctx, id)
	if err != nil {
		return ObjectStorageBucket{}, err
	}
	version := bucket.UpdatedAt
	bucket.ID = id
	bucket.CreatedAt = existing.CreatedAt
	bucket.UpdatedAt = mongoNow()
	if !bucket.UpdatedAt.After(version) {
		// Two updates in one millisecond still need different versions.
		bucket.UpdatedAt = version.Add(time.Millisecond)
	}
	res, err := s.objectStorageBuckets().ReplaceOne(ctx, bson.M{"id": id, "updated_at": version}, bucket)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ObjectStorageBucket{}, ErrObjectStorageBucketNameTaken
		}
		return ObjectStorageBucket{}, err
	}
	if res.MatchedCount == 0 {
		return ObjectStorageBucket{}, ErrObjectStorageBucketChanged
	}
	return bucket, nil
}

func (s *MongoStore) DeleteObjectStorageBucket(ctx context.Context, id string) error {
	res, err := s.objectStorageBuckets().DeleteOne(ctx, bson.M{"id": id})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return mongo.ErrNoDocuments
	}
	return nil
}

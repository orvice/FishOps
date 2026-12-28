package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/orvice/FishOps/internal/cloudsigma"
	"github.com/orvice/FishOps/internal/cloudsigma/change"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const (
	csChangeIdxID       = "uniq_id"
	csChangeIdxKey      = "uniq_server_idempotency_key"
	csChangeIdxInFlight = "uniq_inflight_per_instance"
)

var _ change.Store = (*MongoStore)(nil)

// cloudSigmaChanges asks for majority writes whatever the deployment's default is:
// a dispatching mark lost in a failover would let a request already sent go
// unnoticed.
func (s *MongoStore) cloudSigmaChanges() *mongo.Collection {
	return s.database.Collection("cloudsigma_changes", options.Collection().SetWriteConcern(writeconcern.Majority()))
}

// EnsureCloudSigmaChangeIndexes creates the indexes of cloudsigma_changes. The
// partial unique one is what limits an instance to a single in-flight change, even
// when two server ids are bound to it.
func (s *MongoStore) EnsureCloudSigmaChangeIndexes(ctx context.Context) error {
	_, err := s.cloudSigmaChanges().Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "id", Value: 1}}, Options: options.Index().SetUnique(true).SetName(csChangeIdxID)},
		{
			Keys:    bson.D{{Key: "server_id", Value: 1}, {Key: "idempotency_key", Value: 1}},
			Options: options.Index().SetUnique(true).SetName(csChangeIdxKey),
		},
		{
			Keys: bson.D{{Key: "region", Value: 1}, {Key: "instance_uuid", Value: 1}},
			Options: options.Index().SetUnique(true).SetName(csChangeIdxInFlight).
				SetPartialFilterExpression(bson.M{"status": bson.M{"$in": change.InFlightStatuses}}),
		},
		{
			Keys:    bson.D{{Key: "server_id", Value: 1}, {Key: "created_at", Value: -1}},
			Options: options.Index().SetName("server_created_desc"),
		},
		{
			Keys:    bson.D{{Key: "status", Value: 1}, {Key: "next_run_at", Value: 1}},
			Options: options.Index().SetName("due"),
		},
	})
	return err
}

// CreateCloudSigmaChange implements change.Store.
func (s *MongoStore) CreateCloudSigmaChange(ctx context.Context, op change.Operation) error {
	_, err := s.cloudSigmaChanges().InsertOne(ctx, op)
	if !mongo.IsDuplicateKeyError(err) {
		return err
	}
	if strings.Contains(err.Error(), csChangeIdxInFlight) {
		return change.ErrInFlight
	}
	return change.ErrIdempotencyConflict
}

func (s *MongoStore) findCloudSigmaChange(ctx context.Context, filter bson.M) (change.Operation, error) {
	var op change.Operation
	err := s.cloudSigmaChanges().FindOne(ctx, filter).Decode(&op)
	if IsNotFound(err) {
		return change.Operation{}, change.ErrNotFound
	}
	return op, err
}

// GetCloudSigmaChange implements change.Store.
func (s *MongoStore) GetCloudSigmaChange(ctx context.Context, serverID, id string) (change.Operation, error) {
	return s.findCloudSigmaChange(ctx, bson.M{"server_id": serverID, "id": id})
}

// FindCloudSigmaChangeByKey implements change.Store.
func (s *MongoStore) FindCloudSigmaChangeByKey(ctx context.Context, serverID, key string) (change.Operation, error) {
	return s.findCloudSigmaChange(ctx, bson.M{"server_id": serverID, "idempotency_key": key})
}

// FindCloudSigmaChangeInFlight implements change.Store.
func (s *MongoStore) FindCloudSigmaChangeInFlight(ctx context.Context, region cloudsigma.Region, instanceUUID string) (change.Operation, error) {
	return s.findCloudSigmaChange(ctx, bson.M{
		"region": region, "instance_uuid": instanceUUID, "status": bson.M{"$in": change.InFlightStatuses},
	})
}

// HasOpenCloudSigmaChange reports whether any change has not finished.
func (s *MongoStore) HasOpenCloudSigmaChange(ctx context.Context) (bool, error) {
	_, err := s.findCloudSigmaChange(ctx, bson.M{"status": bson.M{"$in": change.InFlightStatuses}})
	if errors.Is(err, change.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ListCloudSigmaChanges implements change.Store.
func (s *MongoStore) ListCloudSigmaChanges(ctx context.Context, serverID string, limit int64, pageToken string) ([]change.Operation, string, error) {
	return findPage[change.Operation](ctx, s.cloudSigmaChanges(), bson.M{"server_id": serverID}, limit, pageToken,
		bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}})
}

// ListDueCloudSigmaChanges implements change.Store.
func (s *MongoStore) ListDueCloudSigmaChanges(ctx context.Context, now time.Time, limit int64) ([]change.Operation, error) {
	cur, err := s.cloudSigmaChanges().Find(ctx,
		bson.M{"status": bson.M{"$in": change.InFlightStatuses}, "next_run_at": bson.M{"$lte": now}},
		options.Find().SetSort(bson.D{{Key: "next_run_at", Value: 1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	var ops []change.Operation
	return ops, cur.All(ctx, &ops)
}

// UpdateCloudSigmaChange implements change.Store.
func (s *MongoStore) UpdateCloudSigmaChange(ctx context.Context, op change.Operation) error {
	expected := op.Version
	op.Version++
	res, err := s.cloudSigmaChanges().ReplaceOne(ctx, bson.M{"id": op.ID, "version": expected}, op)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return change.ErrStale
	}
	return nil
}

package store

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ArchiveCollection is a collection whose rows may be archived and then deleted. Its
// fields are private so that the two below are the only ones: archiving must never
// reach a collection that holds configuration or credentials.
type ArchiveCollection struct {
	name      string
	timeField string
}

var (
	ArchiveMonitorResults = ArchiveCollection{name: "monitor_results", timeField: "started_at"}
	ArchiveAuditLogs      = ArchiveCollection{name: "audit_logs", timeField: "occurred_at"}
)

// Name returns the MongoDB collection name.
func (c ArchiveCollection) Name() string { return c.name }

// ArchivePart records one archived object. A day normally has one; rows that turn up
// after a day was purged go into another.
type ArchivePart struct {
	// ID is "<collection>/<day>/<part>", which makes it unique per part.
	ID         string `bson:"id"`
	Collection string `bson:"collection"`
	// Day is a UTC date, YYYY-MM-DD.
	Day    string `bson:"day"`
	Part   int    `bson:"part"`
	Bucket string `bson:"bucket"`
	Key    string `bson:"key"`
	Rows   int64  `bson:"rows"`
	Bytes  int64  `bson:"bytes"`
	// SHA256 is the hex digest of the object as stored, compressed.
	SHA256     string    `bson:"sha256"`
	ArchivedAt time.Time `bson:"archived_at"`
	// PurgedAt is set once the part's rows have been deleted from MongoDB.
	PurgedAt *time.Time `bson:"purged_at,omitempty"`
}

func (s *MongoStore) archiveParts() *mongo.Collection {
	return s.database.Collection("archive_parts")
}

// EnsureArchiveIndexes creates the indexes archiving needs: the unique part id, and a
// time index on the collection so that reading a day does not scan all of it. The
// latter can take minutes on a large collection, so callers run this in the
// background.
func (s *MongoStore) EnsureArchiveIndexes(ctx context.Context, c ArchiveCollection) error {
	if _, err := s.archiveParts().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "id", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_id"),
	}); err != nil {
		return err
	}
	if c == ArchiveAuditLogs {
		// EnsureAuditIndexes already indexes its time field.
		return nil
	}
	_, err := s.database.Collection(c.name).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: c.timeField, Value: 1}},
		Options: options.Index().SetName("by_" + c.timeField),
	})
	return err
}

// NextArchiveTime returns the time of the earliest row at or after from, and false
// when there is none.
func (s *MongoStore) NextArchiveTime(ctx context.Context, c ArchiveCollection, from time.Time) (time.Time, bool, error) {
	row, err := s.database.Collection(c.name).FindOne(ctx,
		bson.M{c.timeField: bson.M{"$gte": from}},
		options.FindOne().SetSort(bson.D{{Key: c.timeField, Value: 1}}).SetProjection(bson.M{c.timeField: 1}),
	).Raw()
	if IsNotFound(err) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return row.Lookup(c.timeField).Time().UTC(), true, nil
}

// StreamArchiveRows calls fn with every row in [from, to), oldest first. The rows are
// the stored documents, so fields this version does not know are kept.
func (s *MongoStore) StreamArchiveRows(ctx context.Context, c ArchiveCollection, from, to time.Time, fn func(bson.Raw) error) error {
	cursor, err := s.database.Collection(c.name).Find(ctx, c.between(from, to),
		options.Find().SetSort(bson.D{{Key: c.timeField, Value: 1}}))
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		if err := fn(cursor.Current); err != nil {
			return err
		}
	}
	return cursor.Err()
}

// DeleteArchivedRows deletes the rows with the given _id values, and only those that
// also lie in [from, to).
func (s *MongoStore) DeleteArchivedRows(ctx context.Context, c ArchiveCollection, from, to time.Time, ids []any) error {
	filter := c.between(from, to)
	filter["_id"] = bson.M{"$in": ids}
	_, err := s.database.Collection(c.name).DeleteMany(ctx, filter)
	return err
}

func (c ArchiveCollection) between(from, to time.Time) bson.M {
	return bson.M{c.timeField: bson.M{"$gte": from, "$lt": to}}
}

// ListArchiveParts returns a collection's parts, oldest day first.
func (s *MongoStore) ListArchiveParts(ctx context.Context, c ArchiveCollection) ([]ArchivePart, error) {
	cursor, err := s.archiveParts().Find(ctx, bson.M{"collection": c.name},
		options.Find().SetSort(bson.D{{Key: "day", Value: 1}, {Key: "part", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var parts []ArchivePart
	err = cursor.All(ctx, &parts)
	return parts, err
}

// SaveArchivePart records a part. It reports false when another replica recorded the
// same one first.
func (s *MongoStore) SaveArchivePart(ctx context.Context, part ArchivePart) (bool, error) {
	_, err := s.archiveParts().InsertOne(ctx, part)
	if mongo.IsDuplicateKeyError(err) {
		return false, nil
	}
	return err == nil, err
}

// MarkArchivePartPurged records that a part's rows are gone from MongoDB.
func (s *MongoStore) MarkArchivePartPurged(ctx context.Context, id string, at time.Time) error {
	_, err := s.archiveParts().UpdateOne(ctx, bson.M{"id": id}, bson.M{"$set": bson.M{"purged_at": at.UTC()}})
	return err
}

// ForgetArchivePart drops the record of a part whose object turned out to be unusable,
// so that its day is archived again. A purged part is never dropped: its rows exist
// nowhere else.
func (s *MongoStore) ForgetArchivePart(ctx context.Context, id string) error {
	_, err := s.archiveParts().DeleteOne(ctx, bson.M{"id": id, "purged_at": nil})
	return err
}

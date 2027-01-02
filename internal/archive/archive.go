// Package archive copies finished days of check results and audit logs from MongoDB to
// S3, and deletes the copied rows once they are older than their retention.
//
// Nothing is deleted on trust. A day's rows are deleted only after the object holding
// them has been downloaded and matched against the digest and row count recorded when it
// was written, and only the rows found in that object are deleted. Objects are never
// overwritten or deleted, so neither a second replica nor a retry can damage one.
package archive

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/orvice/FishOps/internal/metric"
	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	day = 24 * time.Hour

	// settleTime is how long a day is left alone after it ends. A row is written when
	// its probe or request finishes but is dated when it started.
	settleTime = time.Hour
	// runInterval is how often finished days are looked for.
	runInterval = time.Hour
	// maxDaysPerRun spreads the first run over a long history across several hours
	// instead of loading the database with all of it at once.
	maxDaysPerRun = 31
	// objectTimeout bounds one upload or download.
	objectTimeout = 5 * time.Minute
	// deleteBatch is how many rows one delete removes.
	deleteBatch = 1000
)

// Store is the persistence the archiver needs.
type Store interface {
	EnsureArchiveIndexes(ctx context.Context, c store.ArchiveCollection) error
	NextArchiveTime(ctx context.Context, c store.ArchiveCollection, from time.Time) (time.Time, bool, error)
	StreamArchiveRows(ctx context.Context, c store.ArchiveCollection, from, to time.Time, fn func(bson.Raw) error) error
	DeleteArchivedRows(ctx context.Context, c store.ArchiveCollection, from, to time.Time, ids []any) error
	ListArchiveParts(ctx context.Context, c store.ArchiveCollection) ([]store.ArchivePart, error)
	SaveArchivePart(ctx context.Context, part store.ArchivePart) (bool, error)
	StartArchivePurge(ctx context.Context, part store.ArchivePart, at time.Time) (bool, error)
	MarkArchivePartPurged(ctx context.Context, id string, at time.Time) error
	ForgetArchivePart(ctx context.Context, part store.ArchivePart) error
}

var _ Store = (*store.MongoStore)(nil)

// Objects is the part of the S3 client the archiver uses. It has no delete.
type Objects interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

// Source is one collection to archive.
type Source struct {
	Collection store.ArchiveCollection
	Objects    Objects
	Bucket     string
	// RetentionDays is how many full days stay in MongoDB. 0 keeps everything.
	RetentionDays int
}

// Archiver archives and purges its sources until stopped.
type Archiver struct {
	store   Store
	prefix  string
	sources []Source
	logger  *slog.Logger
	now     func() time.Time
}

// New builds an archiver. prefix is prepended to every object key and may be empty.
func New(st Store, prefix string, sources []Source, logger *slog.Logger) *Archiver {
	return &Archiver{store: st, prefix: prefix, sources: sources, logger: logger.With("component", "archive"), now: time.Now}
}

// Run archives finished days now and then every hour, until ctx is cancelled. A failed
// run is logged and repeated at the next one; it leaves nothing that needs cleaning up.
func (a *Archiver) Run(ctx context.Context) {
	for _, source := range a.sources {
		a.restoreMetrics(ctx, source)
	}
	ticker := time.NewTicker(runInterval)
	defer ticker.Stop()
	for {
		for _, source := range a.sources {
			a.runSource(ctx, source)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// restoreMetrics reports the last known success before the first run, and 0 when there is
// none. Otherwise a restart during an outage would leave no series to alert on.
func (a *Archiver) restoreMetrics(ctx context.Context, source Source) {
	name := source.Collection.Name()
	parts, err := a.store.ListArchiveParts(ctx, source.Collection)
	if err != nil {
		a.logger.Warn("cannot read the last archive time", "collection", name, "error", err.Error())
	}
	last := int64(0)
	for _, part := range parts {
		last = max(last, part.ArchivedAt.Unix())
	}
	metric.ArchiveLastSuccess.WithLabelValues(name).Set(float64(last))
	metric.ArchiveFailures.WithLabelValues(name).Add(0)
}

func (a *Archiver) runSource(ctx context.Context, source Source) {
	name := source.Collection.Name()
	err := a.store.EnsureArchiveIndexes(ctx, source.Collection)
	if err == nil {
		err = a.archive(ctx, source)
	}
	if err == nil && source.RetentionDays > 0 {
		err = a.purge(ctx, source)
	}
	switch {
	case ctx.Err() != nil:
	case err != nil:
		metric.ArchiveFailures.WithLabelValues(name).Inc()
		a.logger.Error("archive run failed; nothing unverified was deleted", "collection", name, "error", err.Error())
	default:
		metric.ArchiveLastSuccess.WithLabelValues(name).Set(float64(a.now().Unix()))
	}
}

// archive writes an object for every finished day that has rows and no current part.
func (a *Archiver) archive(ctx context.Context, source Source) error {
	parts, err := a.store.ListArchiveParts(ctx, source.Collection)
	if err != nil {
		return err
	}
	partsOf, unpurged := map[store.ArchiveDay]int{}, map[store.ArchiveDay]bool{}
	for _, part := range parts {
		partsOf[part.Day]++
		if part.PurgedAt == nil {
			unpurged[part.Day] = true
		}
	}

	finished := startOfDay(a.now().Add(-settleTime))
	from := time.Time{}
	for done := 0; done < maxDaysPerRun; {
		at, ok, err := a.store.NextArchiveTime(ctx, source.Collection, from)
		if err != nil {
			return err
		}
		if !ok || !at.Before(finished) {
			return nil
		}
		start := startOfDay(at)
		from = start.Add(day)
		date := store.ArchiveDayOf(start)
		if unpurged[date] {
			continue
		}
		// Either the day was never archived, or it has rows that its last purge left.
		if err := a.archiveDay(ctx, source, start, partsOf[date]+1); err != nil {
			return fmt.Errorf("archive %s: %w", date, err)
		}
		done++
	}
	return nil
}

func (a *Archiver) archiveDay(ctx context.Context, source Source, start time.Time, number int) error {
	var body bytes.Buffer
	zipped := gzip.NewWriter(&body)
	rows := int64(0)
	err := a.store.StreamArchiveRows(ctx, source.Collection, start, start.Add(day), func(row bson.Raw) error {
		// Extended JSON keeps ids and dates as such, so mongoimport can restore a file.
		line, err := bson.MarshalExtJSON(row, false, false)
		if err != nil {
			return err
		}
		rows++
		_, err = zipped.Write(append(line, '\n'))
		return err
	})
	if err != nil {
		return err
	}
	if err := zipped.Close(); err != nil {
		return err
	}
	if rows == 0 {
		// Another replica purged the day in the meantime.
		return nil
	}

	name, date := source.Collection.Name(), store.ArchiveDayOf(start)
	sum := sha256.Sum256(body.Bytes())
	digest := hex.EncodeToString(sum[:])
	part := store.ArchivePart{
		ID:         fmt.Sprintf("%s/%s/%d", name, date, number),
		Collection: name,
		Day:        date,
		Part:       number,
		Bucket:     source.Bucket,
		// The digest makes the key unique to the content. A second replica that read
		// fewer rows, because the first was already purging them, writes a different
		// object instead of replacing the complete one.
		Key:        path.Join(a.prefix, name, start.Format("2006/01"), string(date)+"-"+digest[:12]+".jsonl.gz"),
		Rows:       rows,
		Bytes:      int64(body.Len()),
		SHA256:     digest,
		ArchivedAt: a.now().UTC(),
	}
	if err := put(ctx, source, part.Key, body.Bytes()); err != nil {
		return err
	}
	if _, err := fetch(ctx, source, part); err != nil {
		return fmt.Errorf("check the uploaded object: %w", err)
	}
	saved, err := a.store.SaveArchivePart(ctx, part)
	if err != nil {
		return err
	}
	if saved {
		a.logger.Info("day archived", "collection", name, "day", date, "part", number, "rows", rows, "bytes", part.Bytes, "key", part.Key)
	}
	return nil
}

// purge deletes the rows of archived days that are past their retention. An object that
// cannot be used keeps its own rows in MongoDB and does not hold up the other days; any
// other failure ends the run, because the next day would meet it too.
func (a *Archiver) purge(ctx context.Context, source Source) error {
	parts, err := a.store.ListArchiveParts(ctx, source.Collection)
	if err != nil {
		return err
	}
	oldestKept := store.ArchiveDayOf(a.now().UTC().AddDate(0, 0, -source.RetentionDays))
	var firstFailure error
	done, failed := 0, 0
	for _, part := range parts {
		if part.PurgedAt != nil || part.Day >= oldestKept {
			continue
		}
		if done == maxDaysPerRun {
			break
		}
		err := a.purgePart(ctx, source, part)
		if err == nil {
			done++
			continue
		}
		err = fmt.Errorf("purge %s: %w", part.Day, err)
		switch {
		case errors.Is(err, errUnusable):
			if err := a.abandon(ctx, part, err); err != nil {
				return err
			}
		case errors.Is(err, errRefused):
		default:
			return err
		}
		failed++
		if firstFailure == nil {
			firstFailure = err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d archived objects could not be used, first: %w", failed, firstFailure)
	}
	return nil
}

// abandon gives up on a part whose object is unusable, so that the rows still in MongoDB
// are archived again at the next run.
func (a *Archiver) abandon(ctx context.Context, part store.ArchivePart, cause error) error {
	logger := a.logger.With("collection", part.Collection, "day", part.Day, "part", part.Part,
		"bucket", part.Bucket, "key", part.Key, "error", cause.Error())
	if part.PurgeStartedAt == nil {
		logger.Error("archived object is unusable; keeping its rows and archiving the day again")
		return a.store.ForgetArchivePart(ctx, part)
	}
	// An earlier purge was interrupted. The record is all that says where the rows it
	// deleted are, so close it instead and let the remaining rows go into another part.
	logger.Error("archived object became unusable while its rows were being deleted; the deleted ones exist only there")
	return a.store.MarkArchivePartPurged(ctx, part.ID, a.now())
}

func (a *Archiver) purgePart(ctx context.Context, source Source, part store.ArchivePart) error {
	body, err := fetch(ctx, source, part)
	if err != nil {
		return err
	}
	start, err := part.Day.Start()
	if err != nil {
		return err
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return err
	}
	if started, err := a.store.StartArchivePurge(ctx, part, a.now()); err != nil || !started {
		// When not started, another replica has replaced the part since it was listed.
		return err
	}
	lines := bufio.NewReader(unzipped)
	ids := make([]any, 0, deleteBatch)
	for finished := false; !finished; {
		line, err := lines.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		finished = err != nil
		if len(line) > 0 {
			var row struct {
				ID any `bson:"_id"`
			}
			if err := bson.UnmarshalExtJSON(line, false, &row); err != nil {
				return err
			}
			ids = append(ids, row.ID)
		}
		if len(ids) == deleteBatch || (finished && len(ids) > 0) {
			if err := a.store.DeleteArchivedRows(ctx, source.Collection, start, start.Add(day), ids); err != nil {
				return err
			}
			ids = ids[:0]
		}
	}
	if err := a.store.MarkArchivePartPurged(ctx, part.ID, a.now()); err != nil {
		return err
	}
	a.logger.Info("archived day purged from mongodb", "collection", part.Collection, "day", part.Day, "part", part.Part, "rows", part.Rows)
	return nil
}

var (
	// errUnusable reports an object that is missing or is not what was written. Any
	// other failure to read one may be temporary.
	errUnusable = errors.New("object is missing or does not match its record")
	// errRefused reports that S3 answered but would not return this object, for example
	// because of its permissions or storage class. Others may still be readable.
	errRefused = errors.New("S3 refused to return the object")
)

// fetch downloads a part's object and checks it against the record.
func fetch(ctx context.Context, source Source, part store.ArchivePart) ([]byte, error) {
	if part.Bucket != source.Bucket {
		return nil, fmt.Errorf("%w: it is in bucket %q, which is no longer configured", errUnusable, part.Bucket)
	}
	ctx, cancel := context.WithTimeout(ctx, objectTimeout)
	defer cancel()
	out, err := source.Objects.GetObject(ctx, &s3.GetObjectInput{Bucket: &part.Bucket, Key: &part.Key}, relaxChecksums)
	var failure smithy.APIError
	if errors.As(err, &failure) && failure.ErrorCode() == "NoSuchKey" {
		return nil, fmt.Errorf("%w: not found", errUnusable)
	}
	var answer *smithyhttp.ResponseError
	if errors.As(err, &answer) && answer.HTTPStatusCode()/100 == 4 {
		return nil, fmt.Errorf("%w: %w", errRefused, err)
	}
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	// One byte more than expected is enough to tell that it is too long.
	body, err := io.ReadAll(io.LimitReader(out.Body, part.Bytes+1))
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != part.SHA256 {
		return nil, fmt.Errorf("%w: digest differs", errUnusable)
	}
	rows, err := countRows(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnusable, err)
	}
	if rows != part.Rows {
		return nil, fmt.Errorf("%w: it holds %d rows, not %d", errUnusable, rows, part.Rows)
	}
	return body, nil
}

// countRows returns how many lines a compressed object holds.
func countRows(body []byte) (int64, error) {
	unzipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	var lines lineCounter
	_, err = io.Copy(&lines, unzipped)
	return int64(lines), err
}

// lineCounter counts the line ends written to it.
type lineCounter int64

func (c *lineCounter) Write(p []byte) (int, error) {
	*c += lineCounter(bytes.Count(p, []byte{'\n'}))
	return len(p), nil
}

func put(ctx context.Context, source Source, key string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, objectTimeout)
	defer cancel()
	_, err := source.Objects.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &source.Bucket,
		Key:    &key,
		Body:   bytes.NewReader(body),
		// Not Content-Encoding, which would make some clients decompress on download.
		ContentType: aws.String("application/gzip"),
	}, relaxChecksums)
	return err
}

// relaxChecksums turns off checksums that AWS supports but other S3 services may reject.
// fetch checks the content itself.
func relaxChecksums(o *s3.Options) {
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
}

func startOfDay(t time.Time) time.Time {
	year, month, date := t.UTC().Date()
	return time.Date(year, month, date, 0, 0, 0, 0, time.UTC)
}

// Package archive copies finished days of check results and audit logs from MongoDB to
// S3, and deletes the copied rows once they are older than their retention.
//
// Nothing is deleted on trust. A day's rows are deleted only after the object holding
// them has been downloaded and matched against the digest recorded when it was
// written, and only the rows found in that object are deleted. Objects are never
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
	"github.com/orvice/FishOps/internal/metric"
	"github.com/orvice/FishOps/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	day        = 24 * time.Hour
	dateLayout = "2006-01-02"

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
	MarkArchivePartPurged(ctx context.Context, id string, at time.Time) error
	ForgetArchivePart(ctx context.Context, id string) error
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
	// count is how many parts a day has; open marks the days with one not purged yet.
	count, open := map[string]int{}, map[string]bool{}
	for _, part := range parts {
		count[part.Day]++
		if part.PurgedAt == nil {
			open[part.Day] = true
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
		date := start.Format(dateLayout)
		if open[date] {
			continue
		}
		// Either the day was never archived, or rows turned up after it was purged.
		if err := a.archiveDay(ctx, source, start, count[date]+1); err != nil {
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

	name, date := source.Collection.Name(), start.Format(dateLayout)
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
		Key:        path.Join(a.prefix, name, start.Format("2006/01"), date+"-"+digest[:12]+".jsonl.gz"),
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

// purge deletes the rows of archived days that are past their retention.
func (a *Archiver) purge(ctx context.Context, source Source) error {
	parts, err := a.store.ListArchiveParts(ctx, source.Collection)
	if err != nil {
		return err
	}
	// Dates in this layout sort as text.
	oldestKept := startOfDay(a.now()).AddDate(0, 0, -source.RetentionDays).Format(dateLayout)
	var unusable error
	done := 0
	for _, part := range parts {
		if part.PurgedAt != nil || part.Day >= oldestKept {
			continue
		}
		if done == maxDaysPerRun {
			break
		}
		done++
		err := a.purgePart(ctx, source, part)
		if errors.Is(err, errUnusable) {
			// The rows are still in MongoDB, so archive the day again next time.
			a.logger.Error("archived object is unusable; keeping its rows and archiving the day again",
				"collection", part.Collection, "day", part.Day, "bucket", part.Bucket, "key", part.Key, "error", err.Error())
			unusable = err
			err = a.store.ForgetArchivePart(ctx, part.ID)
		}
		if err != nil {
			return fmt.Errorf("purge %s: %w", part.Day, err)
		}
	}
	return unusable
}

func (a *Archiver) purgePart(ctx context.Context, source Source, part store.ArchivePart) error {
	body, err := fetch(ctx, source, part)
	if err != nil {
		return err
	}
	start, err := time.Parse(dateLayout, part.Day)
	if err != nil {
		return err
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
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

// errUnusable reports an object that is missing or is not what was written. Any other
// failure to read one may be temporary.
var errUnusable = errors.New("object is missing or does not match its record")

// fetch downloads a part's object and checks it against the record.
func fetch(ctx context.Context, source Source, part store.ArchivePart) ([]byte, error) {
	if part.Bucket != source.Bucket {
		return nil, fmt.Errorf("%w: it is in bucket %q, which is no longer configured", errUnusable, part.Bucket)
	}
	ctx, cancel := context.WithTimeout(ctx, objectTimeout)
	defer cancel()
	out, err := source.Objects.GetObject(ctx, &s3.GetObjectInput{Bucket: &part.Bucket, Key: &part.Key}, compatible)
	var failure smithy.APIError
	if errors.As(err, &failure) && failure.ErrorCode() == "NoSuchKey" {
		return nil, fmt.Errorf("%w: not found", errUnusable)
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
	return body, nil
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
	}, compatible)
	return err
}

// compatible turns off checksums that AWS supports but other S3 services may reject.
// fetch checks the content itself.
func compatible(o *s3.Options) {
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
}

func startOfDay(t time.Time) time.Time {
	year, month, date := t.UTC().Date()
	return time.Date(year, month, date, 0, 0, 0, 0, time.UTC)
}

package bootstrap

import (
	"fmt"
	"log/slog"

	"github.com/orvice/FishOps/internal/archive"
	"github.com/orvice/FishOps/internal/store"
)

// minArchiveRetentionDays guards against a mistyped retention. Uptime reads the last 24
// hours of check results, so anything close to a day would also break it.
const minArchiveRetentionDays = 7

// ArchiveConfig is the archive section of the runtime configuration. The S3 clients it
// names are configured at store.s3.<key>.
type ArchiveConfig struct {
	// ClientKey is the older way to enable archiving check results. It applies when
	// MonitorResults.ClientKey is empty. It never enables audit logs, so an upgrade
	// does not start uploading them.
	ClientKey string `yaml:"client_key"`
	// Prefix is prepended to every object key.
	Prefix         string              `yaml:"prefix"`
	MonitorResults ArchiveSourceConfig `yaml:"monitor_results"`
	AuditLogs      ArchiveSourceConfig `yaml:"audit_logs"`
}

// ArchiveSourceConfig configures one collection.
type ArchiveSourceConfig struct {
	// ClientKey selects the S3 client and bucket. Empty disables archiving.
	ClientKey string `yaml:"client_key"`
	// RetentionDays is how many days stay in MongoDB after they are archived. 0 keeps
	// everything.
	RetentionDays int `yaml:"retention_days"`
}

// InitArchive builds the archiver, or returns nil when nothing is configured. lookup
// resolves a store.s3 key to its client and bucket.
func InitArchive(cfg ArchiveConfig, st archive.Store, lookup func(key string) (archive.Objects, string), logger *slog.Logger) (*archive.Archiver, error) {
	if cfg.MonitorResults.ClientKey == "" {
		cfg.MonitorResults.ClientKey = cfg.ClientKey
	}
	var sources []archive.Source
	for _, entry := range []struct {
		collection store.ArchiveCollection
		cfg        ArchiveSourceConfig
	}{
		{store.ArchiveMonitorResults, cfg.MonitorResults},
		{store.ArchiveAuditLogs, cfg.AuditLogs},
	} {
		name, days := entry.collection.Name(), entry.cfg.RetentionDays
		if days != 0 && days < minArchiveRetentionDays {
			return nil, fmt.Errorf("archive.%s.retention_days must be 0 (keep everything) or at least %d, got %d", name, minArchiveRetentionDays, days)
		}
		if entry.cfg.ClientKey == "" {
			if days != 0 {
				return nil, fmt.Errorf("archive.%s.retention_days needs client_key: rows are deleted only after they are archived", name)
			}
			continue
		}
		objects, bucket := lookup(entry.cfg.ClientKey)
		if objects == nil || bucket == "" {
			return nil, fmt.Errorf("archive.%s.client_key %q is not configured; set store.s3.%s", name, entry.cfg.ClientKey, entry.cfg.ClientKey)
		}
		sources = append(sources, archive.Source{Collection: entry.collection, Objects: objects, Bucket: bucket, RetentionDays: days})
		logger.Info("archiving enabled", "collection", name, "bucket", bucket, "retention_days", days)
	}
	if len(sources) == 0 {
		return nil, nil
	}
	return archive.New(st, cfg.Prefix, sources, logger), nil
}

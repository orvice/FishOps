package bootstrap

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/orvice/FishOps/internal/archive"
)

// TestInitArchive proves which configurations archive, and that none can delete rows
// without archiving them.
func TestInitArchive(t *testing.T) {
	source := func(key string, days int) ArchiveSourceConfig {
		return ArchiveSourceConfig{ClientKey: key, RetentionDays: days}
	}
	cases := map[string]struct {
		cfg     ArchiveConfig
		enabled string
		err     string
	}{
		"nothing configured":        {ArchiveConfig{}, "", ""},
		"old setting":               {ArchiveConfig{ClientKey: "a"}, "monitor_results", ""},
		"old setting and retention": {ArchiveConfig{ClientKey: "a", MonitorResults: source("", 30)}, "monitor_results", ""},
		"both":                      {ArchiveConfig{MonitorResults: source("a", 30), AuditLogs: source("b", 180)}, "monitor_results audit_logs", ""},
		"retention alone":           {ArchiveConfig{AuditLogs: source("", 180)}, "", "needs client_key"},
		"retention too short":       {ArchiveConfig{MonitorResults: source("a", 1)}, "", "at least 7"},
		"negative retention":        {ArchiveConfig{MonitorResults: source("a", -30)}, "", "at least 7"},
		"unknown client":            {ArchiveConfig{MonitorResults: source("typo", 0)}, "", "store.s3.typo"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var logs strings.Builder
			archiver, err := InitArchive(c.cfg, nil, func(key string) (archive.Objects, string) {
				if key == "a" || key == "b" {
					return &s3.Client{}, "bucket-" + key
				}
				return nil, ""
			}, slog.New(slog.NewTextHandler(&logs, nil)))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error = %v, want one about %q", err, c.err)
				}
				return
			}
			if err != nil || (archiver != nil) != (c.enabled != "") {
				t.Fatalf("archiver = %v, %v, want enabled: %q", archiver, err, c.enabled)
			}
			for _, collection := range []string{"monitor_results", "audit_logs"} {
				want := strings.Contains(c.enabled, collection)
				if got := strings.Contains(logs.String(), "collection="+collection); got != want {
					t.Errorf("%s enabled = %t, want %t", collection, got, want)
				}
			}
		})
	}
}

package objectstore

import (
	"bytes"
	"mime"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	// MaxTextPreviewBytes is how much of an object a text preview reads.
	MaxTextPreviewBytes = 256 << 10
	// MaxImagePreviewBytes is the largest image shown inline. Opening a preview
	// downloads the whole image, which counts towards the account's egress.
	MaxImagePreviewBytes = 20 << 20
)

// PreviewKind says how an object can be previewed.
type PreviewKind string

const (
	PreviewNone  PreviewKind = "none"
	PreviewText  PreviewKind = "text"
	PreviewImage PreviewKind = "image"
)

// imageTypes lists the raster formats browsers display. SVG is left out: it is a
// document that can carry script, so it is previewed as text.
var imageTypes = map[string]string{
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".gif":  "image/gif",
	".ico":  "image/x-icon",
	".jpeg": "image/jpeg",
	".jpg":  "image/jpeg",
	".png":  "image/png",
	".webp": "image/webp",
}

var textExtensions = map[string]bool{
	".bash": true, ".cfg": true, ".conf": true, ".css": true, ".csv": true, ".env": true,
	".go": true, ".htm": true, ".html": true, ".ini": true, ".java": true, ".js": true,
	".json": true, ".jsonl": true, ".jsx": true, ".log": true, ".md": true, ".ndjson": true,
	".properties": true, ".proto": true, ".py": true, ".rb": true, ".rs": true, ".sh": true,
	".sql": true, ".svg": true, ".toml": true, ".ts": true, ".tsv": true, ".tsx": true,
	".txt": true, ".xml": true, ".yaml": true, ".yml": true,
}

var textTypes = map[string]bool{
	"application/javascript":    true,
	"application/json":          true,
	"application/sql":           true,
	"application/toml":          true,
	"application/x-ndjson":      true,
	"application/x-sh":          true,
	"application/x-yaml":        true,
	"application/xml":           true,
	"application/yaml":          true,
	"application/vnd.api+json":  true,
	"application/problem+json":  true,
	"application/manifest+json": true,
}

// classifyPreview decides how to preview an object, and returns the content type to
// serve it with when it is an image. Uploads often carry a generic content type, so
// the file extension is used as well.
func classifyPreview(info ObjectInfo) (PreviewKind, string) {
	declared, _, err := mime.ParseMediaType(info.ContentType)
	if err != nil {
		declared = ""
	}
	ext := strings.ToLower(path.Ext(info.Key))

	image := imageTypes[ext]
	for _, known := range imageTypes {
		if declared == known {
			image = known
		}
	}
	switch {
	case image != "":
		if info.Size > MaxImagePreviewBytes {
			return PreviewNone, ""
		}
		return PreviewImage, image
	// Compressed bytes are not readable as text whatever the type says.
	case info.ContentEncoding != "" && info.ContentEncoding != "identity":
		return PreviewNone, ""
	case strings.HasPrefix(declared, "text/"), textTypes[declared], declared == "image/svg+xml", textExtensions[ext]:
		return PreviewText, ""
	default:
		return PreviewNone, ""
	}
}

// decodeText returns data as UTF-8 text, or false when it is something else. A
// character cut in half by the preview limit is dropped.
func decodeText(data []byte, truncated bool) (string, bool) {
	if truncated {
		for i := 1; i < utf8.UTFMax && i <= len(data); i++ {
			if tail := data[len(data)-i:]; utf8.RuneStart(tail[0]) {
				if !utf8.FullRune(tail) {
					data = data[:len(data)-i]
				}
				break
			}
		}
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false
	}
	return string(data), true
}

// attachmentDisposition builds a Content-Disposition value that saves the object
// under its own name.
func attachmentDisposition(key string) string {
	name := path.Base(key)
	if v := mime.FormatMediaType("attachment", map[string]string{"filename": name}); v != "" {
		return v
	}
	return "attachment"
}

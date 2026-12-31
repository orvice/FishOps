package objectstore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var testLocation = Location{Region: "ap-northeast-1", Bucket: "logs", AccessKeyID: "AKID", SecretAccessKey: "top-secret"}

// newTestClient points the real SDK client at handler.
func newTestClient(t *testing.T, handler http.HandlerFunc) *S3Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return newS3Client(func(string) string { return srv.URL })
}

func s3Error(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<?xml version="1.0"?><Error><Code>` + code + `</Code><Message>remote text with top-secret detail</Message></Error>`))
}

func TestWasabiEndpointStaysOnWasabi(t *testing.T) {
	if got := wasabiEndpoint("ap-northeast-1"); got != "https://s3.ap-northeast-1.wasabisys.com" {
		t.Fatalf("endpoint = %q", got)
	}
}

func TestListParsesFoldersObjectsAndPaging(t *testing.T) {
	var query url.Values
	var path string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		query, path = r.URL.Query(), r.URL.Path
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<ListBucketResult>
  <IsTruncated>true</IsTruncated><NextContinuationToken>next-1</NextContinuationToken>
  <Contents><Key>app/报告.txt</Key><Size>12</Size><LastModified>2026-12-01T02:03:04.000Z</LastModified><ETag>"abc"</ETag></Contents>
  <CommonPrefixes><Prefix>app/2026/</Prefix></CommonPrefixes>
</ListBucketResult>`))
	})
	got, err := c.List(context.Background(), testLocation, "app/", 50, "token-0")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/logs" {
		t.Errorf("path = %q, want path-style /logs", path)
	}
	for key, want := range map[string]string{"list-type": "2", "delimiter": "/", "prefix": "app/", "max-keys": "50", "continuation-token": "token-0", "encoding-type": "url"} {
		if query.Get(key) != want {
			t.Errorf("query %s = %q, want %q", key, query.Get(key), want)
		}
	}
	if len(got.Folders) != 1 || got.Folders[0] != "app/2026/" || got.NextToken != "next-1" {
		t.Errorf("listing = %+v", got)
	}
	want := Object{Key: "app/报告.txt", Size: 12, LastModified: time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC), ETag: "abc"}
	if len(got.Objects) != 1 || got.Objects[0] != want {
		t.Errorf("objects = %+v, want %+v", got.Objects, want)
	}
}

func TestListDecodesKeysXMLCannotHold(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<ListBucketResult>
  <EncodingType>url</EncodingType>
  <Contents><Key>app/a%01b.txt</Key></Contents>
  <Contents><Key>app/%E6%8A%A5+1%2B2.txt</Key></Contents>
  <Contents><Key>app/%FF.txt</Key></Contents>
  <CommonPrefixes><Prefix>app/%E6%97%A5%E5%BF%97/</Prefix></CommonPrefixes>
</ListBucketResult>`))
	})
	got, err := c.List(context.Background(), testLocation, "app/", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	// The last one is not UTF-8, which a protobuf string cannot hold.
	want := []string{"app/a\x01b.txt", "app/报 1+2.txt", "app/\uFFFD.txt"}
	for i, o := range got.Objects {
		if o.Key != want[i] {
			t.Errorf("key %d = %q, want %q", i, o.Key, want[i])
		}
	}
	if len(got.Objects) != len(want) || len(got.Folders) != 1 || got.Folders[0] != "app/日志/" {
		t.Errorf("listing = %+v", got)
	}
}

func TestHeadReplacesHeaderBytesThatAreNotUTF8(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Amz-Meta-Owner", "caf\xe9")
		w.Header().Set("Cache-Control", "\xff")
	})
	info, err := c.Head(context.Background(), testLocation, "k")
	if err != nil {
		t.Fatal(err)
	}
	if info.Metadata["owner"] != "caf\uFFFD" || info.CacheControl != "\uFFFD" {
		t.Errorf("info = %+v", info)
	}
}

func TestReadStartIsBounded(t *testing.T) {
	const limit = 8
	tests := []struct {
		name          string
		handler       http.HandlerFunc
		want          string
		wantTruncated bool
	}{
		{"longer than the limit", func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader("0123456789"))
		}, "01234567", true},
		{"exactly the limit", func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader("01234567"))
		}, "01234567", false},
		{"server ignores Range", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", 1<<20)))
		}, "xxxxxxxx", true},
		{"empty object", func(w http.ResponseWriter, _ *http.Request) {
			s3Error(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
		}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, truncated, err := newTestClient(t, tt.handler).ReadStart(context.Background(), testLocation, "k", limit)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.want || truncated != tt.wantTruncated {
				t.Errorf("got %q truncated=%v, want %q truncated=%v", data, truncated, tt.want, tt.wantTruncated)
			}
		})
	}
}

func TestFailuresAreClassifiedWithoutRemoteText(t *testing.T) {
	list := func(c *S3Client) error {
		_, err := c.List(context.Background(), testLocation, "", 1, "")
		return err
	}
	head := func(c *S3Client) error {
		_, err := c.Head(context.Background(), testLocation, "k")
		return err
	}
	respond := func(status int, code string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { s3Error(w, status, code) }
	}
	tests := []struct {
		name    string
		call    func(*S3Client) error
		handler http.HandlerFunc
		want    FailureKind
	}{
		{"unknown key", list, respond(403, "InvalidAccessKeyId"), FailureAuthentication},
		{"wrong secret", list, respond(403, "SignatureDoesNotMatch"), FailureAuthentication},
		{"no permission", list, respond(403, "AccessDenied"), FailurePermission},
		{"clock skew", list, respond(403, "RequestTimeTooSkewed"), FailureUpstream},
		{"no bucket", list, respond(404, "NoSuchBucket"), FailureBucketNotFound},
		{"other region", list, respond(301, "PermanentRedirect"), FailureWrongRegion},
		{"throttled", list, respond(503, "SlowDown"), FailureRateLimited},
		{"server error", list, respond(500, "InternalError"), FailureUpstream},
		{"not xml", list, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html")) }, FailureInvalidResponse},
		{"head forbidden", head, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }, FailurePermission},
		{"head missing", head, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }, FailureObjectNotFound},
		// The server drops the body of a HEAD response, as Wasabi does.
		{"head with an unknown key", head, respond(403, "InvalidAccessKeyId"), FailureAuthentication},
		{"head without permission", head, respond(403, "AccessDenied"), FailurePermission},
		{"head without the bucket", head, respond(404, "NoSuchBucket"), FailureBucketNotFound},
		{"head without the object", head, respond(404, "NoSuchKey"), FailureObjectNotFound},
		{"head in another region", head, respond(400, "AuthorizationHeaderMalformed"), FailureWrongRegion},
		{"head throttled", head, respond(503, "SlowDown"), FailureRateLimited},
		{"head refused but get allowed", head, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(403)
			}
		}, FailurePermission},
		{"head and get fail differently", head, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(404)
				return
			}
			s3Error(w, 503, "SlowDown")
		}, FailureObjectNotFound},
		{"redirect is not followed", head, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				t.Error("followed a redirect")
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(307)
		}, FailureWrongRegion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call(newTestClient(t, tt.handler))
			remote, ok := AsRemote(err)
			if !ok || remote.Kind != tt.want {
				t.Fatalf("err = %#v, want kind %s", err, tt.want)
			}
			if strings.Contains(err.Error(), "top-secret") || strings.Contains(err.Error(), "http") {
				t.Errorf("error text leaks remote detail: %q", err)
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		err := list(newS3Client(func(string) string { return srv.URL }))
		if remote, ok := AsRemote(err); !ok || remote.Kind != FailureNetwork {
			t.Fatalf("err = %#v, want network", err)
		}
	})
}

func TestPresignGetSendsNothingAndCarriesTheOverrides(t *testing.T) {
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("presigning sent a request") })
	raw, err := c.PresignGet(context.Background(), testLocation, "app/报告 1.txt", PresignOptions{
		ContentDisposition: attachmentDisposition("app/报告 1.txt"),
		Expires:            PresignTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/logs/app/报告 1.txt" {
		t.Errorf("path = %q", u.Path)
	}
	if got := u.Query().Get("X-Amz-Expires"); got != "300" {
		t.Errorf("expires = %q, want 300", got)
	}
	if got := u.Query().Get("response-content-disposition"); !strings.HasPrefix(got, "attachment; filename*=utf-8''") {
		t.Errorf("disposition = %q", got)
	}
	if strings.Contains(raw, testLocation.SecretAccessKey) {
		t.Error("URL contains the secret access key")
	}
}

func TestAsRemoteIgnoresOtherErrors(t *testing.T) {
	if _, ok := AsRemote(errors.New("other")); ok {
		t.Fatal("classified an unrelated error")
	}
}

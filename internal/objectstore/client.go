package objectstore

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

const (
	requestTimeout = 15 * time.Second
	// maxAttempts allows one retry. Every request is a read, so repeating it is safe.
	maxAttempts = 2
)

// Location names a bucket and the key pair used to read it.
type Location struct {
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
}

// Object is one entry of a listing.
type Object struct {
	Key          string
	Size         int64
	LastModified time.Time
	ETag         string
}

// Listing is one page of a directory-style listing.
type Listing struct {
	Folders   []string
	Objects   []Object
	NextToken string
}

// ObjectInfo is the result of a HEAD request.
type ObjectInfo struct {
	Object
	ContentType     string
	ContentEncoding string
	CacheControl    string
	Metadata        map[string]string
}

// PresignOptions sets the headers Wasabi sends with a presigned download.
type PresignOptions struct {
	ContentType        string
	ContentDisposition string
	Expires            time.Duration
}

// Client is the read-only slice of the S3 API this package uses.
type Client interface {
	List(ctx context.Context, loc Location, prefix string, limit int32, token string) (Listing, error)
	Head(ctx context.Context, loc Location, key string) (ObjectInfo, error)
	// ReadStart returns at most limit bytes from the start of the object, and
	// whether the object is longer than that.
	ReadStart(ctx context.Context, loc Location, key string, limit int64) (data []byte, truncated bool, err error)
	// PresignGet signs a URL locally; it sends no request.
	PresignGet(ctx context.Context, loc Location, key string, opts PresignOptions) (string, error)
}

// S3Client implements Client with the AWS SDK. It holds no credentials: each call
// builds an SDK client from its Location, so a rotated key takes effect at once.
type S3Client struct {
	httpClient *http.Client
	endpoint   func(region string) string
}

// NewWasabiClient returns a client that only talks to Wasabi's service hosts.
func NewWasabiClient() *S3Client { return newS3Client(wasabiEndpoint) }

func wasabiEndpoint(region string) string {
	return "https://s3." + region + ".wasabisys.com"
}

func newS3Client(endpoint func(region string) string) *S3Client {
	return &S3Client{
		endpoint: endpoint,
		httpClient: &http.Client{
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   5 * time.Second,
				ResponseHeaderTimeout: requestTimeout,
				MaxIdleConnsPerHost:   4,
				IdleConnTimeout:       90 * time.Second,
				ForceAttemptHTTP2:     true,
			},
			// S3 answers a wrong region with a redirect. Surfacing it tells the
			// operator which setting to fix.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *S3Client) sdk(loc Location) *s3.Client {
	return s3.New(s3.Options{
		Region:           loc.Region,
		BaseEndpoint:     aws.String(c.endpoint(loc.Region)),
		Credentials:      credentials.NewStaticCredentialsProvider(loc.AccessKeyID, loc.SecretAccessKey, ""),
		HTTPClient:       c.httpClient,
		RetryMaxAttempts: maxAttempts,
		// Path style keeps bucket names with dots working: they would not match the
		// *.s3.<region>.wasabisys.com certificate as a subdomain.
		UsePathStyle: true,
		// The SDK's newer default checksums are not part of what every
		// S3-compatible provider accepts.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
}

func (c *S3Client) List(ctx context.Context, loc Location, prefix string, limit int32, token string) (Listing, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	in := &s3.ListObjectsV2Input{
		Bucket:    aws.String(loc.Bucket),
		Delimiter: aws.String("/"),
		MaxKeys:   aws.Int32(limit),
		// XML cannot hold every character a key may contain. Without this, one key
		// with a control character makes its whole page unreadable.
		EncodingType: types.EncodingTypeUrl,
	}
	if prefix != "" {
		in.Prefix = aws.String(prefix)
	}
	if token != "" {
		in.ContinuationToken = aws.String(token)
	}
	res, err := c.sdk(loc).ListObjectsV2(ctx, in)
	if err != nil {
		return Listing{}, classify("list_objects", err)
	}
	out := Listing{}
	if aws.ToBool(res.IsTruncated) {
		out.NextToken = aws.ToString(res.NextContinuationToken)
	}
	for _, p := range res.CommonPrefixes {
		folder, err := decodeKey(aws.ToString(p.Prefix), res.EncodingType)
		if err != nil {
			return Listing{}, err
		}
		out.Folders = append(out.Folders, folder)
	}
	for _, o := range res.Contents {
		key, err := decodeKey(aws.ToString(o.Key), res.EncodingType)
		if err != nil {
			return Listing{}, err
		}
		out.Objects = append(out.Objects, Object{
			Key:          key,
			Size:         aws.ToInt64(o.Size),
			LastModified: aws.ToTime(o.LastModified),
			ETag:         trimETag(o.ETag),
		})
	}
	return out, nil
}

// decodeKey undoes the encoding List asks for. A server that does not support it
// sends keys as they are and leaves encoding empty.
func decodeKey(key string, encoding types.EncodingType) (string, error) {
	if encoding == types.EncodingTypeUrl {
		decoded, err := url.QueryUnescape(key)
		if err != nil {
			return "", &RemoteError{Kind: FailureInvalidResponse, Op: "list_objects", HTTPStatus: http.StatusOK}
		}
		key = decoded
	}
	return validText(key), nil
}

// validText replaces bytes that are not UTF-8. Protobuf strings must be UTF-8, so a
// single such key or header would otherwise fail the whole response.
func validText(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

func (c *S3Client) Head(ctx context.Context, loc Location, key string) (ObjectInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	sdk := c.sdk(loc)
	res, err := sdk.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(loc.Bucket), Key: aws.String(key)})
	if err != nil {
		return ObjectInfo{}, explainHead(ctx, sdk, loc, key, err)
	}
	metadata := make(map[string]string, len(res.Metadata))
	for name, value := range res.Metadata {
		metadata[name] = validText(value)
	}
	return ObjectInfo{
		Object: Object{
			Key:          key,
			Size:         aws.ToInt64(res.ContentLength),
			LastModified: aws.ToTime(res.LastModified),
			ETag:         trimETag(res.ETag),
		},
		ContentType:     validText(aws.ToString(res.ContentType)),
		ContentEncoding: validText(aws.ToString(res.ContentEncoding)),
		CacheControl:    validText(aws.ToString(res.CacheControl)),
		Metadata:        metadata,
	}, nil
}

// explainHead classifies a failed HEAD. A HEAD response has no body, so its status
// alone cannot tell a rejected key from a missing permission, a missing bucket from a
// missing object, or throttling from an outage. Asking for the first byte with GET
// returns the provider's error code.
func explainHead(ctx context.Context, sdk *s3.Client, loc Location, key string, err error) error {
	head := classify("head_object", err)
	if head.HTTPStatus < http.StatusBadRequest {
		return head
	}
	res, err := sdk.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(loc.Bucket),
		Key:    aws.String(key),
		Range:  aws.String("bytes=0-0"),
	}, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	if err == nil {
		_ = res.Body.Close()
		return head
	}
	// Another status means GET failed for another reason, so it explains nothing.
	if get := classify("head_object", err); get.HTTPStatus == head.HTTPStatus {
		return get
	}
	return head
}

func (c *S3Client) ReadStart(ctx context.Context, loc Location, key string, limit int64) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	// One byte more than the limit is requested so a longer object is recognised
	// without relying on Content-Range.
	res, err := c.sdk(loc).GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(loc.Bucket),
		Key:    aws.String(key),
		Range:  aws.String("bytes=0-" + strconv.FormatInt(limit, 10)),
	})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidRange" {
			// No range of an empty object is satisfiable.
			return nil, false, nil
		}
		return nil, false, classify("get_object", err)
	}
	defer res.Body.Close()
	// The limit also applies when a server ignores Range and sends everything.
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, false, &RemoteError{Kind: FailureNetwork, Op: "get_object"}
	}
	if int64(len(data)) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

func (c *S3Client) PresignGet(ctx context.Context, loc Location, key string, opts PresignOptions) (string, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(loc.Bucket), Key: aws.String(key)}
	if opts.ContentType != "" {
		in.ResponseContentType = aws.String(opts.ContentType)
	}
	if opts.ContentDisposition != "" {
		in.ResponseContentDisposition = aws.String(opts.ContentDisposition)
	}
	req, err := s3.NewPresignClient(c.sdk(loc)).PresignGetObject(ctx, in, s3.WithPresignExpires(opts.Expires))
	if err != nil {
		return "", classify("presign_object", err)
	}
	return req.URL, nil
}

func trimETag(etag *string) string { return strings.Trim(aws.ToString(etag), `"`) }

// classify turns an SDK error into a RemoteError, dropping the provider's message
// and the request URL.
func classify(op string, err error) *RemoteError {
	out := &RemoteError{Kind: FailureNetwork, Op: op}
	var respErr *awshttp.ResponseError
	// The SDK also uses this type when no response arrived; the status is then 0.
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() != 0 {
		out.HTTPStatus = respErr.HTTPStatusCode()
		out.Kind = FailureInvalidResponse
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		out.Code = apiErr.ErrorCode()
		out.Kind = kindOf(op, out.Code, out.HTTPStatus)
	}
	return out
}

func kindOf(op, code string, status int) FailureKind {
	switch code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken":
		return FailureAuthentication
	case "NoSuchBucket":
		return FailureBucketNotFound
	case "NoSuchKey":
		return FailureObjectNotFound
	case "PermanentRedirect", "TemporaryRedirect", "AuthorizationHeaderMalformed":
		return FailureWrongRegion
	case "SlowDown", "TooManyRequests", "RequestLimitExceeded":
		return FailureRateLimited
	case "RequestTimeTooSkewed":
		// Also a 403, but about this server's clock rather than the key.
		return FailureUpstream
	}
	// Without a known code, the status is all there is.
	switch {
	case status == http.StatusForbidden:
		return FailurePermission
	case status == http.StatusNotFound && op == "list_objects":
		return FailureBucketNotFound
	case status == http.StatusNotFound:
		return FailureObjectNotFound
	case status == http.StatusTooManyRequests:
		return FailureRateLimited
	case status >= 300 && status < 400:
		return FailureWrongRegion
	default:
		return FailureUpstream
	}
}

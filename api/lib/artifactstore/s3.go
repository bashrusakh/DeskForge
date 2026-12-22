package artifactstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// defaultS3Region is used for signing when the operator configured none.
// S3-compatible endpoints accept any region; AWS deployments set their own.
const defaultS3Region = "us-east-1"

// metadataSHA256Key is the user-metadata field carrying the Put digest.
const metadataSHA256Key = "sha256"

// maxDeleteBatch is the S3 DeleteObjects per-request limit.
const maxDeleteBatch = 1000

// MaxSignedURLTTL is the S3 SigV4 presign limit, shared with config validation.
const MaxSignedURLTTL = 7 * 24 * time.Hour

// S3Config configures an S3-compatible backend. AccessKey/SecretKey are
// optional: when both are empty the default AWS credential chain is used.
type S3Config struct {
	Endpoint       string
	Region         string
	Bucket         string
	Prefix         string
	AccessKey      string `json:"-"`
	SecretKey      string `json:"-"`
	Secure         bool
	PathStyle      bool
	PublicEndpoint string
}

// String redacts the credential fields so a logged config cannot leak them.
func (c S3Config) String() string {
	return fmt.Sprintf(
		"{endpoint:%q region:%q bucket:%q prefix:%q access-key:%q secret-key:%q secure:%t path-style:%t public-endpoint:%q}",
		c.Endpoint, c.Region, c.Bucket, c.Prefix, redact(c.AccessKey), redact(c.SecretKey),
		c.Secure, c.PathStyle, c.PublicEndpoint,
	)
}

// GoString keeps %#v from printing the credentials.
func (c S3Config) GoString() string {
	return c.String()
}

func redact(secret string) string {
	if secret == "" {
		return ""
	}
	return "[redacted]"
}

// S3 stores artifacts in an S3-compatible bucket under an optional key prefix.
type S3 struct {
	client    *s3.Client
	presigner *s3.PresignClient
	uploader  *manager.Uploader
	bucket    string
	prefix    string
}

// NewS3 builds the backend from cfg. Presigning uses PublicEndpoint when it is
// set and the SDK endpoint otherwise.
func NewS3(ctx context.Context, cfg S3Config) (*S3, error) {
	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, errors.New("artifactstore: s3 bucket is required")
	}
	endpoint, err := NormalizeEndpoint(cfg.Endpoint, cfg.Secure)
	if err != nil {
		return nil, err
	}
	prefix, err := NormalizeStorePrefix(cfg.Prefix)
	if err != nil {
		return nil, err
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("artifactstore: load AWS configuration: %w", err)
	}
	// An explicit setting wins; otherwise keep the region the SDK chain
	// resolved (for example AWS_REGION) and default only when it is empty.
	if region := strings.TrimSpace(cfg.Region); region != "" {
		awsCfg.Region = region
	}
	if strings.TrimSpace(awsCfg.Region) == "" {
		awsCfg.Region = defaultS3Region
	}
	switch {
	case cfg.AccessKey != "" && cfg.SecretKey != "":
		awsCfg.Credentials = credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, "")
	case cfg.AccessKey != "" || cfg.SecretKey != "":
		return nil, errors.New("artifactstore: s3 access key and secret key must be set together")
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = cfg.PathStyle
	})
	presigner := s3.NewPresignClient(client)
	if public := strings.TrimSpace(cfg.PublicEndpoint); public != "" {
		// A bare public endpoint follows the scheme the internal endpoint
		// actually uses, not the secure flag that may have been overridden
		// by an explicit URL scheme.
		if !strings.Contains(public, "://") {
			scheme := "https"
			if parsed, err := url.Parse(endpoint); err == nil && parsed.Scheme != "" {
				scheme = parsed.Scheme
			}
			public = scheme + "://" + public
		}
		publicEndpoint, err := NormalizeEndpoint(public, cfg.Secure)
		if err != nil {
			return nil, fmt.Errorf("artifactstore: s3 public endpoint: %w", err)
		}
		publicClient := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(publicEndpoint)
			o.UsePathStyle = cfg.PathStyle
		})
		presigner = s3.NewPresignClient(publicClient)
	}
	return &S3{
		client:    client,
		presigner: presigner,
		uploader:  manager.NewUploader(client),
		bucket:    bucket,
		prefix:    prefix,
	}, nil
}

// NormalizeEndpoint accepts host[:port] or a full URL. An explicit scheme
// wins; otherwise secure selects https and its absence http. Config validation
// uses it to reject unusable endpoint syntax at startup.
func NormalizeEndpoint(endpoint string, secure bool) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return "", errors.New("artifactstore: s3 endpoint is required")
	}
	if !strings.Contains(endpoint, "://") {
		scheme := "http"
		if secure {
			scheme = "https"
		}
		endpoint = scheme + "://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("artifactstore: parse s3 endpoint: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("artifactstore: s3 endpoint must be an http(s) URL with a host")
	}
	return strings.TrimRight(endpoint, "/"), nil
}

// NormalizeStorePrefix canonicalizes an optional object-store key prefix. It
// trims surrounding whitespace and slashes, then validates the remaining path
// with the same rules as an object key.
func NormalizeStorePrefix(prefix string) (string, error) {
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	if prefix == "" {
		return "", nil
	}
	if err := validateKey(prefix); err != nil {
		return "", fmt.Errorf("artifactstore: s3 prefix: %w", err)
	}
	return prefix, nil
}

// basePrefix ends with a slash when the store has a prefix, so listing does
// not include sibling keys such as "artifacts-old".
func (s *S3) basePrefix() string {
	if s.prefix == "" {
		return ""
	}
	return s.prefix + "/"
}

func (s *S3) objectKey(key string) string {
	return s.basePrefix() + strings.TrimLeft(key, "/")
}

func (s *S3) List(ctx context.Context, prefix string) ([]Object, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}
	listPrefix := s.basePrefix() + prefix
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(listPrefix),
	})
	var objects []Object
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("artifactstore: list %q: %w", prefix, err)
		}
		for _, object := range page.Contents {
			key := aws.ToString(object.Key)
			if key == "" {
				continue
			}
			name := strings.TrimPrefix(key, s.basePrefix())
			// S3 matches the raw prefix, so drop text siblings such as
			// "a/bc" when listing "a/b".
			if name == "" || !matchesKeyPrefix(name, prefix) {
				continue
			}
			objects = append(objects, Object{Name: name, Size: aws.ToInt64(object.Size)})
		}
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Name < objects[j].Name })
	return objects, nil
}

// Put uploads r and stores its SHA-256 digest as object metadata. S3 metadata
// is sent before the body, so the digest must be known first: a seekable
// source is hashed and rewound, anything else is spooled to a temporary file
// while hashing instead of being buffered in memory.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64) (string, error) {
	if err := validateKey(key); err != nil {
		return "", err
	}
	if r == nil {
		return "", errors.New("artifactstore: nil reader")
	}
	body, length, digest, cleanup, err := prepareUploadBody(ctx, r, size)
	if err != nil {
		return "", err
	}
	defer cleanup()
	input := &s3.PutObjectInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(s.objectKey(key)),
		Body:     body,
		Metadata: map[string]string{metadataSHA256Key: digest},
	}
	if length >= 0 {
		input.ContentLength = aws.Int64(length)
	}
	if _, err := s.uploader.Upload(ctx, input); err != nil {
		return "", fmt.Errorf("artifactstore: upload %q: %w", key, err)
	}
	return digest, nil
}

func prepareUploadBody(ctx context.Context, r io.Reader, size int64) (io.Reader, int64, string, func(), error) {
	if seeker, ok := r.(io.ReadSeeker); ok {
		start, err := seeker.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, 0, "", func() {}, fmt.Errorf("artifactstore: inspect upload source: %w", err)
		}
		hashed := newHashingReader(seeker)
		if _, err := copyContext(ctx, io.Discard, hashed); err != nil {
			return nil, 0, "", func() {}, err
		}
		if size >= 0 && hashed.n != size {
			return nil, 0, "", func() {}, fmt.Errorf("artifactstore: declared size %d, read %d", size, hashed.n)
		}
		if _, err := seeker.Seek(start, io.SeekStart); err != nil {
			return nil, 0, "", func() {}, fmt.Errorf("artifactstore: rewind upload source: %w", err)
		}
		return seeker, hashed.n, hashed.Sum(), func() {}, nil
	}
	tmp, err := os.CreateTemp("", "deskforge-artifact-*")
	if err != nil {
		return nil, 0, "", func() {}, fmt.Errorf("artifactstore: spool upload: %w", err)
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}
	hashed := newHashingReader(r)
	if _, err := copyContext(ctx, tmp, hashed); err != nil {
		cleanup()
		return nil, 0, "", func() {}, fmt.Errorf("artifactstore: spool upload: %w", err)
	}
	if size >= 0 && hashed.n != size {
		cleanup()
		return nil, 0, "", func() {}, fmt.Errorf("artifactstore: declared size %d, read %d", size, hashed.n)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, 0, "", func() {}, fmt.Errorf("artifactstore: rewind upload: %w", err)
	}
	return tmp, hashed.n, hashed.Sum(), cleanup, nil
}

func (s *S3) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := validateKey(key); err != nil {
		return nil, 0, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.objectKey(key)),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("artifactstore: open %q: %w", key, err)
	}
	size := int64(-1)
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	return out.Body, size, nil
}

func (s *S3) DeletePrefix(ctx context.Context, prefix string) error {
	rel, err := normalizeDeletePrefix(prefix)
	if err != nil {
		return err
	}
	base := s.objectKey(rel)
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(base),
	})
	var batch []string
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("artifactstore: list %q for delete: %w", prefix, err)
		}
		for _, object := range page.Contents {
			key := aws.ToString(object.Key)
			// Match the local backend: the prefix names one object or one
			// directory, not sibling keys that merely share its text.
			if key == base || strings.HasPrefix(key, base+"/") {
				batch = append(batch, key)
				if len(batch) == maxDeleteBatch {
					if err := s.deleteBatch(ctx, batch); err != nil {
						return err
					}
					batch = batch[:0]
				}
			}
		}
	}
	if len(batch) > 0 {
		if err := s.deleteBatch(ctx, batch); err != nil {
			return err
		}
	}
	return nil
}

func (s *S3) deleteBatch(ctx context.Context, keys []string) error {
	objects := make([]types.ObjectIdentifier, len(keys))
	for i, key := range keys {
		objects[i] = types.ObjectIdentifier{Key: aws.String(key)}
	}
	out, err := s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(s.bucket),
		Delete: &types.Delete{Objects: objects, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return fmt.Errorf("artifactstore: delete objects: %w", err)
	}
	if len(out.Errors) > 0 {
		first := out.Errors[0]
		if len(out.Errors) == 1 {
			return fmt.Errorf("artifactstore: delete %q: %s",
				aws.ToString(first.Key), aws.ToString(first.Message))
		}
		return fmt.Errorf("artifactstore: delete %q: %s (%d more errors)",
			aws.ToString(first.Key), aws.ToString(first.Message), len(out.Errors)-1)
	}
	return nil
}

func (s *S3) SignedURL(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if err := validateKey(key); err != nil {
		return "", err
	}
	if ttl <= 0 || ttl > MaxSignedURLTTL {
		return "", fmt.Errorf("artifactstore: signed URL ttl must be greater than 0 and at most %s", MaxSignedURLTTL)
	}
	name := path.Base(key)
	request, err := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     aws.String(s.bucket),
		Key:                        aws.String(s.objectKey(key)),
		ResponseContentDisposition: aws.String(ContentDispositionForKey(name)),
		ResponseContentType:        aws.String(ContentTypeForKey(name)),
	}, func(o *s3.PresignOptions) {
		o.Expires = ttl
	})
	if err != nil {
		return "", fmt.Errorf("artifactstore: presign %q: %w", key, err)
	}
	return request.URL, nil
}

package store

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3 stores objects in any S3-compatible bucket: MinIO, Garage, B2, R2, AWS.
type S3 struct {
	client *minio.Client
	bucket string
	prefix string // "" or ends in "/"
}

// NewS3 opens s3://host[:port]/bucket[/prefix], or s3+http:// for a server without TLS.
// Credentials never go in the URL: they come from AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY,
// ~/.aws/credentials, or MINIO_ROOT_USER/MINIO_ROOT_PASSWORD.
func NewS3(rawURL string) (*S3, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "s3" && u.Scheme != "s3+http" || u.User != nil || u.RawQuery != "" {
		return nil, fmt.Errorf("store %q: want s3://host/bucket/prefix, credentials in the environment", u.Redacted())
	}
	bucket, prefix, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
	if u.Host == "" || bucket == "" {
		return nil, fmt.Errorf("store %q: want s3://host/bucket/prefix", rawURL)
	}
	if prefix != "" {
		prefix += "/"
	}
	client, err := minio.New(u.Host, &minio.Options{
		Secure: u.Scheme == "s3",
		Creds: credentials.NewChainCredentials([]credentials.Provider{
			&credentials.EnvAWS{}, &credentials.FileAWSCredentials{}, &credentials.EnvMinio{},
		}),
	})
	if err != nil {
		return nil, err
	}
	return &S3{client, bucket, prefix}, nil
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader) error {
	// Objects are at most one chunk or one log batch, so buffering is fine and lets S3 get the size.
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	_, err = s.client.PutObject(ctx, s.bucket, s.prefix+key, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{})
	return err
}

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, s.prefix+key, minio.GetObjectOptions{})
	if err == nil {
		_, err = obj.Stat() // GetObject is lazy; this surfaces a missing key now
	}
	if err != nil {
		if obj != nil {
			obj.Close()
		}
		if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
			return nil, fmt.Errorf("%s: %w", key, fs.ErrNotExist)
		}
		return nil, err
	}
	return obj, nil
}

func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	// S3 lists in UTF-8 byte order, which is the sorted order Store promises.
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: s.prefix + prefix, Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		keys = append(keys, strings.TrimPrefix(obj.Key, s.prefix))
	}
	return keys, nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	return s.client.RemoveObject(ctx, s.bucket, s.prefix+key, minio.RemoveObjectOptions{})
}

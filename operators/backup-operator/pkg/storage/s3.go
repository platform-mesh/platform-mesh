/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config is the connection to one bucket.
type S3Config struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	ForcePathStyle  bool
}

// PartSize is the size of one part of a multipart upload. minio buffers one part in memory, without
// it a stream of unknown size uses parts of about 537 MiB. The memory limit of the chart must be above it.
const PartSize = 32 << 20

type s3Store struct {
	client *minio.Client
	bucket string
}

// NewS3 returns a Store for an S3 compatible bucket. An empty endpoint means AWS S3.
func NewS3(cfg S3Config) (Store, error) {
	host, secure := "s3.amazonaws.com", true
	if cfg.Endpoint != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid endpoint %q", cfg.Endpoint)
		}
		host, secure = u.Host, u.Scheme != "http"
	}
	lookup := minio.BucketLookupAuto
	if cfg.ForcePathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure:       secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}
	return &s3Store{client: client, bucket: cfg.Bucket}, nil
}

func (s *s3Store) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{PartSize: PartSize})
	return err
}

// PutIfAbsent is a multipart upload that is completed with If-None-Match: *, so S3 checks the key
// when it creates the object. PutObject of minio-go drops that header when it completes a multipart
// upload, its conditional options have no effect on a stream. So the Core API is used.
func (s *s3Store) PutIfAbsent(ctx context.Context, key string, r io.Reader) error {
	core := minio.Core{Client: s.client}
	id, err := core.NewMultipartUpload(ctx, s.bucket, key, minio.PutObjectOptions{})
	if err != nil {
		return err
	}
	if err := s.uploadIfAbsent(ctx, core, key, id, r); err != nil {
		// remove the parts, also when ctx is cancelled
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_ = core.AbortMultipartUpload(abortCtx, s.bucket, key, id)
		return err
	}
	return nil
}

func (s *s3Store) uploadIfAbsent(ctx context.Context, core minio.Core, key, id string, r io.Reader) error {
	var parts []minio.CompletePart
	buf := make([]byte, PartSize)
	for {
		n, readErr := readPart(r, buf)
		// not errors.Is: an error that wraps io.EOF is a failed source, not its end
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		// an upload needs at least one part, it can be empty
		if n > 0 || len(parts) == 0 {
			num := len(parts) + 1
			part, err := core.PutObjectPart(ctx, s.bucket, key, id, num, bytes.NewReader(buf[:n]), int64(n), minio.PutObjectPartOptions{})
			if err != nil {
				return err
			}
			parts = append(parts, minio.CompletePart{PartNumber: num, ETag: part.ETag})
		}
		if readErr == io.EOF {
			break
		}
	}
	opts := minio.PutObjectOptions{}
	opts.SetMatchETagExcept("*")
	_, err := core.CompleteMultipartUpload(ctx, s.bucket, key, id, parts, opts)
	if minio.ToErrorResponse(err).Code == minio.PreconditionFailed {
		return fmt.Errorf("%s: %w", key, ErrExists)
	}
	return err
}

// readPart fills buf from r and returns the error of r. io.ReadFull returns io.ErrUnexpectedEOF for
// a short last part, which is the same error as for a source that was cut off.
func readPart(r io.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func (s *s3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if _, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{}); err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
		}
		return nil, err
	}
	return s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
}

func (s *s3Store) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	for o := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, Object{Key: o.Key, Size: o.Size, LastModified: o.LastModified})
	}
	return out, nil
}

func (s *s3Store) Delete(ctx context.Context, key string) error {
	return s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

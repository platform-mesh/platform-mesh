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

package testfixtures

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/backup-operator/pkg/storage"
)

// FakeS3 is a local HTTP server with the part of the S3 API that a Store needs, for one bucket in
// path style. Like S3 it checks If-None-Match only on the request that creates the object, which is
// PutObject or CompleteMultipartUpload.
type FakeS3 struct {
	// Store is a storage.NewS3 store of the server.
	Store storage.Store
	// BeforeComplete runs before a multipart upload is completed.
	BeforeComplete func()
	// CompleteStatus and CompleteCode are the answer of CompleteMultipartUpload when the status is set.
	CompleteStatus int
	CompleteCode   string

	mu         sync.Mutex
	objects    map[string][]byte
	uploads    map[string]map[int][]byte
	nextUpload int
	conditions []string
}

func NewFakeS3(t *testing.T) *FakeS3 {
	t.Helper()
	s := &FakeS3{objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	store, err := storage.NewS3(storage.S3Config{
		Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket",
		AccessKeyID: "a", SecretAccessKey: "b", ForcePathStyle: true,
	})
	require.NoError(t, err)
	s.Store = store
	return s
}

// Conditions is the If-None-Match header of each CompleteMultipartUpload.
func (s *FakeS3) Conditions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.conditions)
}

// OpenUploads is the number of multipart uploads that are not completed or aborted.
func (s *FakeS3) OpenUploads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}

func (s *FakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	q := r.URL.Query()
	var body io.Reader = r.Body
	// over plain HTTP the client signs the body in chunks
	if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		body = httputil.NewChunkedReader(r.Body)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		s3Error(w, http.StatusBadRequest, "IncompleteBody")
		return
	}
	complete := r.Method == http.MethodPost && q.Has("uploadId")
	if complete && s.BeforeComplete != nil {
		s.BeforeComplete()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		obj, ok := s.objects[key]
		if !ok {
			s3Error(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		http.ServeContent(w, r, "", time.Now(), bytes.NewReader(obj))
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.nextUpload++
		id := strconv.Itoa(s.nextUpload)
		s.uploads[id] = map[int][]byte{}
		_, _ = fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == http.MethodPut && q.Has("partNumber"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		s.uploads[q.Get("uploadId")][n] = data
		w.Header().Set("ETag", strconv.Quote(q.Get("partNumber")))
	case complete:
		s.conditions = append(s.conditions, r.Header.Get("If-None-Match"))
		if s.CompleteStatus != 0 {
			s3Error(w, s.CompleteStatus, s.CompleteCode)
			return
		}
		parts := s.uploads[q.Get("uploadId")]
		var obj []byte
		for n := 1; n <= len(parts); n++ {
			obj = append(obj, parts[n]...)
		}
		if !s.put(w, r, key, obj) {
			return
		}
		delete(s.uploads, q.Get("uploadId"))
		_, _ = fmt.Fprint(w, "<CompleteMultipartUploadResult><Bucket>bucket</Bucket></CompleteMultipartUploadResult>")
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		delete(s.uploads, q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		s.put(w, r, key, data)
	default:
		s3Error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

// put creates or replaces an object, unless the request is for a new object and there is one.
func (s *FakeS3) put(w http.ResponseWriter, r *http.Request, key string, data []byte) bool {
	if _, ok := s.objects[key]; ok && r.Header.Get("If-None-Match") == "*" {
		s3Error(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return false
	}
	s.objects[key] = data
	return true
}

func s3Error(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}

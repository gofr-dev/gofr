package gcs

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/datasource/file"
	"google.golang.org/api/option"
)

var errNotMultipartUpload = errors.New("not a multipart/related upload")

// TestFileSystem_OpenFileAppend_KeepsStoredContent covers gofr-dev/gofr#4619: the GCS writer
// uploads a new object, so an O_APPEND open must fail instead of replacing what is stored.
func TestFileSystem_OpenFileAppend_KeepsStoredContent(t *testing.T) {
	fs := newInMemoryGCSFileSystem(t)

	f, err := fs.Create("log.txt")
	require.NoError(t, err)

	_, err = f.Write([]byte("pre|"))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	tests := []struct {
		name string
		flag int
	}{
		{name: "write only", flag: os.O_WRONLY | os.O_APPEND},
		{name: "read write", flag: os.O_RDWR | os.O_APPEND},
		{name: "create write only", flag: os.O_CREATE | os.O_WRONLY | os.O_APPEND},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			appended, openErr := fs.OpenFile("log.txt", tc.flag, 0o644)
			if openErr == nil {
				// Append through the file as a caller would, so a file that replaces the
				// object shows up as lost content below.
				_, _ = appended.Write([]byte("post"))
				_ = appended.Close()
			}

			require.ErrorContains(t, openErr, "appending to a stored file is not supported")
			assert.Nil(t, appended)
		})
	}

	stored, err := fs.Open("log.txt")
	require.NoError(t, err)

	content, err := io.ReadAll(stored)
	require.NoError(t, err)
	require.NoError(t, stored.Close())

	assert.Equal(t, "pre|", string(content))
}

// newInMemoryGCSFileSystem returns a GCS file system whose client talks to an in-memory
// fake that stores uploaded bytes and serves them back.
func newInMemoryGCSFileSystem(t *testing.T) *fileSystem {
	t.Helper()

	srv := httptest.NewServer(&inMemoryGCS{bucket: "bucket", objects: map[string][]byte{}})
	t.Cleanup(srv.Close)

	client, err := storage.NewClient(t.Context(), option.WithEndpoint(srv.URL), option.WithoutAuthentication())
	require.NoError(t, err)

	t.Cleanup(func() { _ = client.Close() })

	adapter := &storageAdapter{cfg: &Config{BucketName: "bucket"}, client: client, bucket: client.Bucket("bucket")}

	return &fileSystem{
		CommonFileSystem: &file.CommonFileSystem{Provider: adapter, Location: "bucket", ProviderName: "GCS"},
		adapter:          adapter,
	}
}

// inMemoryGCS serves the GCS requests the client makes to write, stat and read objects in one bucket.
type inMemoryGCS struct {
	bucket string

	mu      sync.Mutex
	objects map[string][]byte
}

func (g *inMemoryGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	jsonObjects := "/b/" + g.bucket + "/o/"
	xmlObjects := "/" + g.bucket + "/"

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/upload/storage/v1/b/"+g.bucket+"/o":
		g.upload(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, jsonObjects) && r.URL.Query().Get("alt") == "media":
		g.serveMedia(w, r, strings.TrimPrefix(r.URL.Path, jsonObjects))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, jsonObjects):
		g.serveAttrs(w, r, strings.TrimPrefix(r.URL.Path, jsonObjects))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, xmlObjects):
		// The client reads object bytes through the XML API unless told to use JSON reads.
		g.serveMedia(w, r, strings.TrimPrefix(r.URL.Path, xmlObjects))
	default:
		http.Error(w, "unexpected request "+r.Method+" "+r.URL.Path, http.StatusNotImplemented)
	}
}

func (g *inMemoryGCS) upload(w http.ResponseWriter, r *http.Request) {
	name, data, err := readMultipartUpload(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	g.mu.Lock()
	g.objects[name] = data
	g.mu.Unlock()

	g.serveAttrs(w, r, name)
}

// readMultipartUpload reads a single-request upload: a JSON part with the object's
// metadata followed by a part with its bytes.
func readMultipartUpload(r *http.Request) (name string, data []byte, err error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return "", nil, err
	}

	if mediaType != "multipart/related" {
		return "", nil, errNotMultipartUpload
	}

	parts := multipart.NewReader(r.Body, params["boundary"])

	metadata, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}

	var attrs struct {
		Name string `json:"name"`
	}

	err = json.NewDecoder(metadata).Decode(&attrs)
	if err != nil {
		return "", nil, err
	}

	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}

	data, err = io.ReadAll(media)

	return attrs.Name, data, err
}

func (g *inMemoryGCS) object(name string) ([]byte, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	data, ok := g.objects[name]

	return data, ok
}

func (g *inMemoryGCS) serveAttrs(w http.ResponseWriter, r *http.Request, name string) {
	data, ok := g.object(name)
	if !ok {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	_ = json.NewEncoder(w).Encode(map[string]string{
		"bucket":      g.bucket,
		"name":        name,
		"size":        strconv.Itoa(len(data)),
		"contentType": "text/plain",
		"updated":     "2020-01-01T00:00:00.000Z",
	})
}

func (g *inMemoryGCS) serveMedia(w http.ResponseWriter, r *http.Request, name string) {
	data, ok := g.object(name)
	if !ok {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

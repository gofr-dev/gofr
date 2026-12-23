package azure

import (
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/datasource/file"
)

// TestAzureFileSystem_OpenFile_AppendKeepsStoredContent covers gofr-dev/gofr#4619. The Azure writer
// creates the file again before it writes, which empties a stored file, so OpenFile has to refuse
// O_APPEND instead of returning a writer that drops the content already stored.
func TestAzureFileSystem_OpenFile_AppendKeepsStoredContent(t *testing.T) {
	store := &fakeFileShare{t: t, files: map[string][]byte{}}

	srv := setupAzureTestServer(t, store.ServeHTTP)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	ctrl := gomock.NewController(t)

	logger := file.NewMockLogger(ctrl)
	logger.EXPECT().Debug(gomock.Any()).AnyTimes()

	metrics := file.NewMockMetrics(ctrl)
	metrics.EXPECT().RecordHistogram(gomock.Any(), file.AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

	fs := &azureFileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider:     &storageAdapter{cfg: &Config{ShareName: "testshare"}, shareClient: shareClient},
		Location:     "testshare",
		Logger:       logger,
		Metrics:      metrics,
		ProviderName: providerName,
	}}

	created, err := fs.Create("log.txt")
	require.NoError(t, err)

	_, err = created.Write([]byte("pre|"))
	require.NoError(t, err)
	require.NoError(t, created.Close())

	tests := []struct {
		name string
		flag int
	}{
		{name: "write only", flag: os.O_WRONLY | os.O_APPEND},
		{name: "read write", flag: os.O_RDWR | os.O_APPEND},
		{name: "create write only", flag: os.O_CREATE | os.O_WRONLY | os.O_APPEND},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			appended, openErr := fs.OpenFile("log.txt", tt.flag, 0o644)
			if openErr == nil {
				// Append through the file as a caller would, so a file that replaces the
				// stored one shows up as lost content below.
				_, _ = appended.Write([]byte("post"))
				_ = appended.Close()
			}

			require.ErrorContains(t, openErr, "appending to a stored file is not supported")
			assert.Nil(t, appended)
		})
	}

	stored, err := fs.Open("log.txt")
	require.NoError(t, err)

	data, err := io.ReadAll(stored)
	require.NoError(t, err)
	require.NoError(t, stored.Close())

	assert.Equal(t, "pre|", string(data))
}

// fakeFileShare is an in-memory Azure Files share for the requests storageAdapter sends. It keeps
// each file's bytes, so a test can read back what a sequence of SDK calls left stored.
type fakeFileShare struct {
	t     *testing.T
	mu    sync.Mutex
	files map[string][]byte // keyed by URL path, such as /testshare/log.txt
}

func (s *fakeFileShare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch r.Method {
	case http.MethodPut:
		s.put(w, r)
	case http.MethodHead:
		if data, ok := s.lookup(w, r); ok {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
		}
	case http.MethodGet:
		// The test reads whole files, so a ranged download is not handled.
		if r.Header.Get("X-Ms-Range") != "" || r.Header.Get("Range") != "" {
			s.unexpected(w, r)
			return
		}

		if data, ok := s.lookup(w, r); ok {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		}
	default:
		s.unexpected(w, r)
	}
}

func (s *fakeFileShare) put(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("comp") {
	case "":
		// Create File makes a zero-filled file of the given size, replacing any file already there.
		size, err := strconv.Atoi(r.Header.Get("X-Ms-Content-Length"))
		if err != nil || r.Header.Get("X-Ms-Type") != "file" {
			s.unexpected(w, r)
			return
		}

		s.files[r.URL.Path] = make([]byte, size)

		w.WriteHeader(http.StatusCreated)
	case "properties":
		data, ok := s.lookup(w, r)
		if !ok {
			return
		}

		// Resize sends the new length; a properties update without one keeps the content.
		if size, err := strconv.Atoi(r.Header.Get("X-Ms-Content-Length")); err == nil {
			resized := make([]byte, size)
			copy(resized, data)
			s.files[r.URL.Path] = resized
		}

		w.WriteHeader(http.StatusOK)
	case "range":
		s.putRange(w, r)
	default:
		s.unexpected(w, r)
	}
}

// putRange writes the body at the x-ms-range offset. Like Azure, it rejects a range past the end
// of the file, so the writer has to size the file before it uploads.
func (s *fakeFileShare) putRange(w http.ResponseWriter, r *http.Request) {
	data, ok := s.lookup(w, r)
	if !ok {
		return
	}

	body, err := io.ReadAll(r.Body)
	start, end, parsed := parseByteRange(r.Header.Get("X-Ms-Range"))

	if err != nil || !parsed || end >= len(data) || end-start+1 != len(body) {
		w.Header().Set("X-Ms-Error-Code", "InvalidRange")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)

		return
	}

	copy(data[start:], body)
	w.WriteHeader(http.StatusCreated)
}

// lookup returns the stored bytes for the request's path, answering 404 as Azure does when there are none.
func (s *fakeFileShare) lookup(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	data, ok := s.files[r.URL.Path]
	if !ok {
		w.Header().Set("X-Ms-Error-Code", "ResourceNotFound")
		w.WriteHeader(http.StatusNotFound)
	}

	return data, ok
}

// unexpected fails the test on a request the fake does not model, so a change in what the SDK sends
// shows up as that request instead of as a content mismatch.
func (s *fakeFileShare) unexpected(w http.ResponseWriter, r *http.Request) {
	s.t.Errorf("fake Azure share got an unexpected request: %s %s", r.Method, r.URL)
	w.WriteHeader(http.StatusNotImplemented)
}

// parseByteRange reads an upload range such as "bytes=0-3".
func parseByteRange(value string) (start, end int, ok bool) {
	first, last, found := strings.Cut(strings.TrimPrefix(value, "bytes="), "-")
	if !found {
		return 0, 0, false
	}

	start, err := strconv.Atoi(first)
	if err != nil || start < 0 {
		return 0, 0, false
	}

	end, err = strconv.Atoi(last)
	if err != nil || end < start {
		return 0, 0, false
	}

	return start, end, true
}

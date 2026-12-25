package azure

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/datasource/file"
)

const (
	// fourMiB is the most bytes Azure File Storage accepts in one Put Range request.
	fourMiB = 4 * 1024 * 1024
	// fakeSharePrefix is the URL path prefix of the share served by fakeShare.
	fakeSharePrefix = "/testshare/"
)

// fakeShare is an in-memory Azure file share. Like the real service it answers 413 to a Put Range
// request of more than 4 MiB. It keeps the files, the sizes of the ranges it received and the deleted paths.
type fakeShare struct {
	mu          sync.Mutex
	files       map[string][]byte
	rangeSizes  []int
	resizes     int
	deleted     []string
	rangeCalls  int
	failRangeAt int  // 1-based number of the Put Range request to answer 403 to; 0 means none
	failRanges  bool // answer 403 to every Put Range request
	failCreates int  // answer 403 to this many file Create requests
	failProps   bool // answer 403 to Set Properties requests that only set headers
	failDelete  bool // answer 403 to Delete requests
	cutGetAfter int  // when positive, a download declares the full length but closes after this many bytes
}

func newFakeShareWithState(t *testing.T, files map[string][]byte) (*storageAdapter, *fakeShare) {
	t.Helper()

	fake := &fakeShare{files: map[string][]byte{}}
	for name, data := range files {
		fake.files[name] = data
	}

	srv := setupAzureTestServer(t, fake.handle)
	t.Cleanup(srv.Close)

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	return &storageAdapter{cfg: &Config{ShareName: "testshare"}, shareClient: shareClient}, fake
}

func (f *fakeShare) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		// A download is streamed while the client uploads, so it must not hold the lock.
		f.serveGet(w, strings.TrimPrefix(r.URL.Path, fakeSharePrefix))

		return
	}

	query := r.URL.Query()

	if query.Get("restype") == "directory" {
		w.WriteHeader(http.StatusCreated)

		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	name := strings.TrimPrefix(r.URL.Path, fakeSharePrefix)
	_, exists := f.files[name]

	switch {
	case r.Method == http.MethodPut:
		f.put(w, r, name, exists)
	case !exists:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodHead:
		f.head(w, name)
	case r.Method == http.MethodDelete:
		f.remove(w, name)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *fakeShare) put(w http.ResponseWriter, r *http.Request, name string, exists bool) {
	switch r.URL.Query().Get("comp") {
	case "range":
		f.putRange(w, r, name, exists)
	case "properties":
		f.putProperties(w, r, name, exists)
	default:
		f.create(w, r, name)
	}
}

func (f *fakeShare) head(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(f.files[name])))
	w.WriteHeader(http.StatusOK)
}

func (f *fakeShare) create(w http.ResponseWriter, r *http.Request, name string) {
	if f.failCreates > 0 {
		f.failCreates--

		w.WriteHeader(http.StatusForbidden)

		return
	}

	size, _ := strconv.Atoi(r.Header.Get("X-Ms-Content-Length"))
	f.files[name] = make([]byte, size)

	w.WriteHeader(http.StatusCreated)
}

func (f *fakeShare) remove(w http.ResponseWriter, name string) {
	f.deleted = append(f.deleted, name)

	if f.failDelete {
		w.WriteHeader(http.StatusForbidden)

		return
	}

	delete(f.files, name)
	w.WriteHeader(http.StatusAccepted)
}

func (f *fakeShare) serveGet(w http.ResponseWriter, name string) {
	data, exists := f.file(name)
	if !exists {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)

	if f.cutGetAfter > 0 && f.cutGetAfter < len(data) {
		// Returning with fewer bytes than declared makes the server close the connection.
		_, _ = w.Write(data[:f.cutGetAfter])

		return
	}

	_, _ = w.Write(data)
}

func (f *fakeShare) putProperties(w http.ResponseWriter, r *http.Request, name string, exists bool) {
	if !exists {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	if sizeHeader := r.Header.Get("X-Ms-Content-Length"); sizeHeader != "" {
		size, _ := strconv.Atoi(sizeHeader)
		resized := make([]byte, size)
		copy(resized, f.files[name])
		f.files[name] = resized
		f.resizes++

		w.WriteHeader(http.StatusOK)

		return
	}

	if f.failProps {
		w.WriteHeader(http.StatusForbidden)

		return
	}

	w.WriteHeader(http.StatusOK)
}

func (f *fakeShare) putRange(w http.ResponseWriter, r *http.Request, name string, exists bool) {
	body, _ := io.ReadAll(r.Body)
	f.rangeCalls++

	switch {
	case !exists:
		w.WriteHeader(http.StatusNotFound)
	case len(body) > fourMiB:
		w.Header().Set("X-Ms-Error-Code", "RequestBodyTooLarge")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	case f.failRanges || f.rangeCalls == f.failRangeAt:
		w.WriteHeader(http.StatusForbidden)
	default:
		// The range header looks like "bytes=0-4194303".
		start, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("X-Ms-Range"), "bytes="), "-")
		offset, _ := strconv.Atoi(start)

		if offset+len(body) > len(f.files[name]) {
			w.WriteHeader(http.StatusBadRequest)

			return
		}

		copy(f.files[name][offset:], body)
		f.rangeSizes = append(f.rangeSizes, len(body))

		w.WriteHeader(http.StatusCreated)
	}
}

func (f *fakeShare) file(name string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	data, ok := f.files[name]

	return data, ok
}

func (f *fakeShare) ranges() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]int(nil), f.rangeSizes...)
}

func (f *fakeShare) deletedPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.deleted...)
}

func (f *fakeShare) resizeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.resizes
}

// payload returns n bytes that differ across range boundaries, so a misplaced range fails the comparison.
func payload(n int) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(i % 251)
	}

	return data
}

func assertRangesWithinLimit(t *testing.T, fake *fakeShare, total int) {
	t.Helper()

	sum := 0

	for _, size := range fake.ranges() {
		assert.LessOrEqual(t, size, fourMiB)

		sum += size
	}

	assert.Equal(t, total, sum, "all bytes must arrive in ranges")
}

func TestAzureWriter_Close_OverFourMiB_UploadsInRanges(t *testing.T) {
	for _, size := range []int{fourMiB + 1, 9 * 1024 * 1024} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			adapter, fake := newFakeShareWithState(t, nil)
			data := payload(size)

			writer := adapter.NewWriter(context.Background(), "big.bin")
			n, err := writer.Write(data)
			require.NoError(t, err)
			require.Equal(t, size, n)

			require.NoError(t, writer.Close())

			stored, ok := fake.file("big.bin")
			require.True(t, ok)
			assert.True(t, bytes.Equal(data, stored), "stored bytes differ from the payload")
			assertRangesWithinLimit(t, fake, size)
			assert.Empty(t, fake.deletedPaths())
		})
	}
}

func TestAzureWriter_Close_OverFourMiB_ExistingFile(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"big.bin": []byte("old content")})
	data := payload(9 * 1024 * 1024)

	writer := adapter.NewWriter(context.Background(), "big.bin")
	_, err := writer.Write(data)
	require.NoError(t, err)

	require.NoError(t, writer.Close())

	stored, ok := fake.file("big.bin")
	require.True(t, ok)
	assert.True(t, bytes.Equal(data, stored), "stored bytes differ from the payload")
	assert.Equal(t, 1, fake.resizeCount())
	assertRangesWithinLimit(t, fake, len(data))
}

func TestAzureWriter_Close_UploadFails_RemovesFile(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, nil)
	fake.failRanges = true

	writer := adapter.NewWriter(context.Background(), "big.bin")
	_, err := writer.Write(payload(1024))
	require.NoError(t, err)

	require.Error(t, writer.Close())

	assert.Equal(t, []string{"big.bin"}, fake.deletedPaths())

	_, ok := fake.file("big.bin")
	assert.False(t, ok, "the zero-filled file must not be left behind")
}

func TestAzureWriter_Close_UploadFails_NewFileFromClose_RemovesFile(t *testing.T) {
	// NewWriter's Create fails and the file does not exist, so Close creates it and owns it.
	adapter, fake := newFakeShareWithState(t, nil)
	fake.failCreates = 1
	fake.failRanges = true

	writer := adapter.NewWriter(context.Background(), "new.bin")
	_, err := writer.Write(payload(1024))
	require.NoError(t, err)

	require.Error(t, writer.Close())

	assert.Equal(t, []string{"new.bin"}, fake.deletedPaths())
}

func TestAzureWriter_Close_UploadFails_DoesNotRemoveFileItDidNotEmpty(t *testing.T) {
	// NewWriter's Create fails, so the old file is intact. A failed upload must not delete it.
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"keep.bin": []byte("old content")})
	fake.failCreates = 1
	fake.failRanges = true

	writer := adapter.NewWriter(context.Background(), "keep.bin")
	_, err := writer.Write(payload(1024))
	require.NoError(t, err)

	require.Error(t, writer.Close())

	assert.Empty(t, fake.deletedPaths())

	_, ok := fake.file("keep.bin")
	assert.True(t, ok, "the original file must survive")
}

func TestAzureWriter_Close_UploadAndDeleteFail_ReportsBoth(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, nil)
	fake.failRanges = true
	fake.failDelete = true

	writer := adapter.NewWriter(context.Background(), "big.bin")
	_, err := writer.Write(payload(1024))
	require.NoError(t, err)

	err = writer.Close()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to remove")
	assert.Equal(t, []string{"big.bin"}, fake.deletedPaths())
}

func TestStorageAdapter_CopyObject_OverFourMiB(t *testing.T) {
	data := payload(9*1024*1024 + 5)
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"src.bin": data})

	require.NoError(t, adapter.CopyObject(context.Background(), "src.bin", "dst.bin"))

	stored, ok := fake.file("dst.bin")
	require.True(t, ok)
	assert.True(t, bytes.Equal(data, stored), "copied bytes differ from the source")
	assertRangesWithinLimit(t, fake, len(data))
}

func TestStorageAdapter_CopyObject_UploadFails_RemovesDestination(t *testing.T) {
	data := payload(9 * 1024 * 1024)
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"src.bin": data})
	fake.failRangeAt = 2

	err := adapter.CopyObject(context.Background(), "src.bin", "dst.bin")

	require.ErrorIs(t, err, errFailedToCopyObject)
	assert.Equal(t, []string{"dst.bin"}, fake.deletedPaths())

	_, ok := fake.file("dst.bin")
	assert.False(t, ok, "the partly written destination must be removed")

	_, ok = fake.file("src.bin")
	assert.True(t, ok, "the source must be kept")
}

func TestStorageAdapter_CopyObject_UploadAndDeleteFail_ReportsBoth(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"src.bin": payload(1024)})
	fake.failRanges = true
	fake.failDelete = true

	err := adapter.CopyObject(context.Background(), "src.bin", "dst.bin")

	require.ErrorIs(t, err, errFailedToCopyObject)
	assert.Contains(t, err.Error(), "failed to remove")
}

func TestStorageAdapter_CopyObject_SetContentTypeFails_RemovesDestination(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"src.bin": payload(1024)})
	fake.failProps = true

	err := adapter.CopyObject(context.Background(), "src.bin", "dst.bin")

	require.ErrorIs(t, err, errFailedToCopyObject)
	assert.Equal(t, []string{"dst.bin"}, fake.deletedPaths())
}

func TestStorageAdapter_CopyObject_EmptySource(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"empty.txt": {}})

	require.NoError(t, adapter.CopyObject(context.Background(), "empty.txt", "copy.txt"))

	stored, ok := fake.file("copy.txt")
	require.True(t, ok)
	assert.Empty(t, stored)
	assert.Empty(t, fake.ranges())
}

func TestFileSystem_Rename_OverFourMiB(t *testing.T) {
	data := payload(9 * 1024 * 1024)
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"old.bin": data})

	fs := &azureFileSystem{
		CommonFileSystem: &file.CommonFileSystem{Provider: adapter, Location: "testshare", ProviderName: "Azure"},
	}

	require.NoError(t, fs.Rename("old.bin", "new.bin"))

	stored, ok := fake.file("new.bin")
	require.True(t, ok)
	assert.True(t, bytes.Equal(data, stored), "renamed bytes differ from the source")

	_, ok = fake.file("old.bin")
	assert.False(t, ok, "the source must be deleted after a successful rename")
}

func TestFileSystem_Rename_CopyFails_KeepsSource(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"old.bin": payload(1024)})
	fake.failRanges = true

	fs := &azureFileSystem{
		CommonFileSystem: &file.CommonFileSystem{Provider: adapter, Location: "testshare", ProviderName: "Azure"},
	}

	require.ErrorIs(t, fs.Rename("old.bin", "new.bin"), errFailedToCopyObject)

	_, ok := fake.file("old.bin")
	assert.True(t, ok, "the original must be kept when the copy fails")

	_, ok = fake.file("new.bin")
	assert.False(t, ok)
}

func TestStorageAdapter_CopyObject_SourceCutShort_FailsAndRemovesDestination(t *testing.T) {
	data := payload(9 * 1024 * 1024)
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"src.bin": data})
	fake.cutGetAfter = 5 * 1024 * 1024

	err := adapter.CopyObject(context.Background(), "src.bin", "dst.bin")

	require.ErrorIs(t, err, errFailedToCopyObject)
	assert.Equal(t, []string{"dst.bin"}, fake.deletedPaths())

	_, ok := fake.file("dst.bin")
	assert.False(t, ok, "a destination with a zero-filled tail must be removed")
}

func TestFileSystem_Rename_SourceCutShort_KeepsSource(t *testing.T) {
	adapter, fake := newFakeShareWithState(t, map[string][]byte{"old.bin": payload(9 * 1024 * 1024)})
	fake.cutGetAfter = 5 * 1024 * 1024

	fs := &azureFileSystem{
		CommonFileSystem: &file.CommonFileSystem{Provider: adapter, Location: "testshare", ProviderName: "Azure"},
	}

	require.ErrorIs(t, fs.Rename("old.bin", "new.bin"), errFailedToCopyObject)

	_, ok := fake.file("old.bin")
	assert.True(t, ok, "the original must be kept when the download is cut short")

	_, ok = fake.file("new.bin")
	assert.False(t, ok, "no partial copy may be left behind")
}

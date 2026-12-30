package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/datasource/file"
)

// testLogger is a datasource.Logger that records the format of every error line.
type testLogger struct {
	mu     sync.Mutex
	errors []string
}

func (l *testLogger) recordError(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.errors = append(l.errors, msg)
}

func (*testLogger) Debug(...any)          {}
func (*testLogger) Debugf(string, ...any) {}
func (*testLogger) Info(...any)           {}
func (*testLogger) Infof(string, ...any)  {}
func (*testLogger) Warn(...any)           {}
func (*testLogger) Warnf(string, ...any)  {}
func (l *testLogger) Error(...any)        { l.recordError("error") }
func (l *testLogger) Errorf(f string, _ ...any) {
	l.recordError(f)
}

func (l *testLogger) errorLines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.errors...)
}

// testMetrics records histogram creation and every recorded sample's labels.
type testMetrics struct {
	mu         sync.Mutex
	histograms []string
	samples    [][]string
}

func (m *testMetrics) NewHistogram(name, _ string, _ ...float64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.histograms = append(m.histograms, name)
}

func (m *testMetrics) RecordHistogram(_ context.Context, name string, _ float64, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.samples = append(m.samples, append([]string{name}, labels...))
}

func (m *testMetrics) registered() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]string(nil), m.histograms...)
}

func (m *testMetrics) hasSample(labels ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, s := range m.samples {
		if containsAll(s, labels) {
			return true
		}
	}

	return false
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		found := false

		for _, h := range have {
			if h == w {
				found = true
				break
			}
		}

		if !found {
			return false
		}
	}

	return true
}

// memS3 is a minimal in-memory S3 (path-style), enough for end-to-end tests.
type memS3 struct {
	mu   sync.Mutex
	objs map[string][]byte
	puts map[string]http.Header // headers of the last PUT per key
	deny string                 // HTTP method refused with AccessDenied on every object
}

func newMemS3(t *testing.T) (*memS3, *fakeS3) {
	t.Helper()

	m := &memS3{objs: map[string][]byte{}, puts: map[string]http.Header{}}

	return m, newFakeS3(t, m.handle)
}

func (m *memS3) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	keys := make([]string, 0, len(m.objs))
	for k := range m.objs {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	return keys
}

func (m *memS3) put(key, body string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.objs[key] = []byte(body)
}

// refuse makes the server answer method on an object with 403 AccessDenied.
func (m *memS3) refuse(method string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.deny = method
}

func (m *memS3) body(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return string(m.objs[key])
}

type listContent struct {
	Key  string `xml:"Key"`
	Size int    `xml:"Size"`
}

type listPrefix struct {
	Prefix string `xml:"Prefix"`
}

type listResult struct {
	XMLName  xml.Name      `xml:"ListBucketResult"`
	Contents []listContent `xml:"Contents"`
	Prefixes []listPrefix  `xml:"CommonPrefixes"`
}

func (m *memS3) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"+testBucket), "/")

	if key != "" && r.Method == m.deny {
		writeS3Error(w, http.StatusForbidden, "AccessDenied")
		return
	}

	m.serve(w, r, key)
}

// serve answers one request. The caller holds mu.
func (m *memS3) serve(w http.ResponseWriter, r *http.Request, key string) {
	switch {
	case key == "" && r.Method == http.MethodHead:
		w.WriteHeader(http.StatusOK)
	case key == "" && r.Method == http.MethodGet:
		m.list(w, r)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		src := strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), testBucket+"/")
		body, ok := m.objs[src]

		if !ok {
			writeS3Error(w, http.StatusNotFound, "NoSuchKey")
			return
		}

		m.objs[key] = body
		_, _ = io.WriteString(w, `<CopyObjectResult><ETag>"x"</ETag></CopyObjectResult>`)
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		m.objs[key] = body
		m.puts[key] = r.Header.Clone()
	case r.Method == http.MethodDelete:
		delete(m.objs, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		m.object(w, r, key)
	}
}

func (m *memS3) object(w http.ResponseWriter, r *http.Request, key string) {
	body, ok := m.objs[key]
	if !ok {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		writeS3Error(w, http.StatusNotFound, "NoSuchKey")

		return
	}

	w.Header().Set("Last-Modified", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Format(http.TimeFormat))

	rng := r.Header.Get("Range")
	if rng == "" || r.Method != http.MethodGet {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))

		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}

		return
	}

	parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
	start, _ := strconv.Atoi(parts[0])
	end, _ := strconv.Atoi(parts[1])

	if start >= len(body) {
		writeS3Error(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
		return
	}

	if end >= len(body) {
		end = len(body) - 1
	}

	w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(end)+"/"+strconv.Itoa(len(body)))
	w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(body[start : end+1])
}

func (m *memS3) list(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	delimiter := r.URL.Query().Get("delimiter")

	var res listResult

	seen := map[string]bool{}

	keys := make([]string, 0, len(m.objs))
	for k := range m.objs {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}

		rest := strings.TrimPrefix(k, prefix)

		if i := strings.Index(rest, delimiter); delimiter != "" && i >= 0 {
			p := prefix + rest[:i+1]
			if !seen[p] {
				seen[p] = true

				res.Prefixes = append(res.Prefixes, listPrefix{Prefix: p})
			}

			continue
		}

		res.Contents = append(res.Contents, listContent{Key: k, Size: len(m.objs[k])})
	}

	w.Header().Set("Content-Type", "application/xml")

	out, _ := xml.Marshal(res)
	_, _ = w.Write(out)
}

func testConfig(endpoint string) *Config {
	return &Config{
		EndPoint: endpoint, BucketName: testBucket, Region: "us-east-1",
		AccessKeyID: "AKID", SecretAccessKey: "secret", Flavor: FlavorMinIO,
	}
}

// newConnectedFS returns a connected S3 file system backed by an in-memory fake.
func newConnectedFS(t *testing.T) (*fileSystem, *memS3, *testMetrics) {
	t.Helper()

	mem, srv := newMemS3(t)
	metrics := &testMetrics{}

	fs := New(testConfig(srv.URL)).(*fileSystem)
	fs.UseLogger(&testLogger{})
	fs.UseMetrics(metrics)
	fs.Connect()

	require.True(t, fs.IsConnected(), "fake S3 must accept the connection")

	return fs, mem, metrics
}

func TestNew(t *testing.T) {
	tests := []struct {
		name       string
		config     *Config
		wantBucket string
	}{
		{name: "nil config is safe", config: nil, wantBucket: ""},
		{name: "bucket becomes the location", config: &Config{BucketName: "my-bucket"}, wantBucket: "my-bucket"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := New(tt.config)

			require.NotNil(t, fs)

			impl, ok := fs.(*fileSystem)
			require.True(t, ok)
			assert.Equal(t, tt.wantBucket, impl.Location)
			assert.Equal(t, "S3", impl.ProviderName)
			assert.NotNil(t, impl.adapter)
		})
	}
}

func TestFileSystem_UseLogger(t *testing.T) {
	tests := []struct {
		name       string
		logger     any
		wantLogger bool
	}{
		{name: "valid logger reaches fs and adapter", logger: &testLogger{}, wantLogger: true},
		{name: "wrong type is ignored", logger: "not a logger", wantLogger: false},
		{name: "nil is ignored", logger: nil, wantLogger: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := New(&Config{}).(*fileSystem)

			fs.UseLogger(tt.logger)

			assert.Equal(t, tt.wantLogger, fs.Logger != nil)
			assert.Equal(t, tt.wantLogger, fs.adapter.logger != nil)
		})
	}
}

func TestFileSystem_UseMetrics(t *testing.T) {
	tests := []struct {
		name        string
		metrics     any
		wantMetrics bool
	}{
		{name: "valid metrics", metrics: &testMetrics{}, wantMetrics: true},
		{name: "wrong type is ignored", metrics: 42, wantMetrics: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := New(&Config{}).(*fileSystem)

			fs.UseMetrics(tt.metrics)

			assert.Equal(t, tt.wantMetrics, fs.Metrics != nil)
		})
	}
}

func TestFileSystem_Connect(t *testing.T) {
	tests := []struct {
		name          string
		status        int
		wantConnected bool
		wantRetryLog  bool
	}{
		{name: "reachable bucket connects", status: http.StatusOK, wantConnected: true},
		{name: "failure starts the background retry", status: http.StatusNotFound, wantRetryLog: true},
		{name: "forbidden bucket still connects", status: http.StatusForbidden, wantConnected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tt.status) })
			logger, metrics := &testLogger{}, &testMetrics{}

			fs := New(testConfig(srv.URL)).(*fileSystem)
			fs.UseLogger(logger)
			fs.UseMetrics(metrics)

			// Stops the retry goroutine at its first tick so it does not outlive the test.
			defer fs.SetDisableRetry(true)

			fs.Connect()

			assert.Equal(t, tt.wantConnected, fs.IsConnected())
			assert.Equal(t, []string{file.AppFileStats}, metrics.registered(), "histogram registered once")
			assert.True(t, metrics.hasSample(file.AppFileStats, "S3"))

			lines := logger.errorLines()

			if tt.wantRetryLog {
				require.NotEmpty(t, lines)
				assert.Contains(t, lines[0], "starting background retry")
			} else {
				assert.Empty(t, lines)
			}
		})
	}
}

func TestFileSystem_Connect_Idempotent(t *testing.T) {
	fs, _, _ := newConnectedFS(t)

	fs.Connect()

	assert.True(t, fs.IsConnected())
}

func TestFileSystem_Read(t *testing.T) {
	tests := []struct {
		name    string
		content string
		bufLen  int
		wantN   int
	}{
		{name: "buffer larger than object reports n and EOF", content: "hello", bufLen: 10, wantN: 5},
		{name: "buffer smaller than object", content: "hello", bufLen: 3, wantN: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)
			mem.put("dir/a.txt", tt.content)

			f, err := fs.Open("dir/a.txt")
			require.NoError(t, err)

			t.Cleanup(func() { _ = f.Close() })

			buf := make([]byte, tt.bufLen)
			n, err := f.Read(buf)

			assert.Equal(t, tt.wantN, n)
			assert.Equal(t, tt.content[:tt.wantN], string(buf[:n]))

			if err != nil {
				require.ErrorIs(t, err, io.EOF)
			}

			rest, err := io.ReadAll(f)
			require.NoError(t, err)
			assert.Equal(t, tt.content[tt.wantN:], string(rest))
		})
	}
}

// A handle from Open keeps the v0.5.0 write semantics: each Write puts the object at once.
func TestFileSystem_OpenedFile_Write(t *testing.T) {
	tests := []struct {
		name     string
		prepare  func(t *testing.T, f file.File)
		write    string
		wantBody string
		wantSize int64
		wantRead string // what a Read after the write returns
	}{
		{name: "offset 0 replaces the object", write: "XY", wantBody: "XY", wantSize: 2, wantRead: ""},
		{
			name: "after a read it overwrites from the offset",
			prepare: func(t *testing.T, f file.File) {
				t.Helper()

				_, err := io.ReadFull(f, make([]byte, 5))
				require.NoError(t, err)
			},
			write: "HE", wantBody: "helloHEorld", wantSize: 11, wantRead: "orld",
		},
		{
			name: "after a seek it keeps the bytes before and after",
			prepare: func(t *testing.T, f file.File) {
				t.Helper()

				_, err := f.Seek(6, io.SeekStart)
				require.NoError(t, err)
			},
			write: "W", wantBody: "hello World", wantSize: 11, wantRead: "orld",
		},
		{
			name: "a write past the end extends the object",
			prepare: func(t *testing.T, f file.File) {
				t.Helper()

				_, err := f.Seek(0, io.SeekEnd)
				require.NoError(t, err)
			},
			write: "!!", wantBody: "hello world!!", wantSize: 13, wantRead: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)
			mem.put("a.txt", "hello world")

			f, err := fs.Open("a.txt")
			require.NoError(t, err)

			t.Cleanup(func() { _ = f.Close() })

			if tt.prepare != nil {
				tt.prepare(t, f)
			}

			n, err := f.Write([]byte(tt.write))
			require.NoError(t, err)
			assert.Equal(t, len(tt.write), n)

			assert.Equal(t, tt.wantBody, mem.body("a.txt"), "the object is replaced at once, before Close")
			assert.Equal(t, tt.wantSize, f.Size())

			rest, err := io.ReadAll(f)
			require.NoError(t, err)
			assert.Equal(t, tt.wantRead, string(rest))

			info, err := fs.Stat("a.txt")
			require.NoError(t, err)
			assert.Equal(t, tt.wantSize, info.Size())
		})
	}
}

func TestFileSystem_OpenedFile_WriteTwiceAppends(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	_, err = f.Write([]byte("ab"))
	require.NoError(t, err)

	_, err = f.Write([]byte("cd"))
	require.NoError(t, err)

	assert.Equal(t, "abcd", mem.body("a.txt"))
	assert.EqualValues(t, 4, f.Size())
	require.NoError(t, f.Close())
}

func TestFileSystem_OpenedFile_WriteAt(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	n, err := f.WriteAt([]byte("W"), 6)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, "hello World", mem.body("a.txt"))

	// The offset does not move, so a Read starts at the beginning and sees the new bytes.
	all, err := io.ReadAll(f)
	require.NoError(t, err)
	assert.Equal(t, "hello World", string(all))

	buf := make([]byte, 5)
	_, err = f.ReadAt(buf, 6)
	require.NoError(t, err)
	assert.Equal(t, "World", string(buf))

	_, err = f.WriteAt([]byte("x"), 99)
	require.ErrorIs(t, err, file.ErrOutOfRange)
	assert.Equal(t, "hello World", mem.body("a.txt"))

	_, err = f.WriteAt([]byte("x"), -1)
	require.ErrorIs(t, err, file.ErrOutOfRange)
}

// As on development, a Write on an Open handle puts the object with the Content-Type of its
// extension and Content-Disposition "attachment".
func TestFileSystem_OpenedFile_WriteHeaders(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	_, err = f.Write([]byte("x"))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	h := mem.puts["a.txt"]
	assert.Equal(t, "text/plain; charset=utf-8", h.Get("Content-Type"))
	assert.Equal(t, "attachment", h.Get("Content-Disposition"))
}

// Another client may shrink the object after this handle moved its offset.
func TestFileSystem_OpenedFile_ObjectShrinks(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	_, err = f.Seek(11, io.SeekStart)
	require.NoError(t, err)

	mem.put("a.txt", "hi")

	_, err = f.Write([]byte("x"))
	require.ErrorIs(t, err, file.ErrOutOfRange, "the offset is past the shrunken object")

	n, err := f.WriteAt([]byte("X"), 0)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, "Xi", mem.body("a.txt"))

	rest, err := io.ReadAll(f)
	require.NoError(t, err)
	assert.Empty(t, rest, "the offset is clamped to the end of the object")
}

// OpenFile ignored its flags on development, so an existing object stayed readable and
// writable whatever the flags; only a truncating open streams now.
func TestFileSystem_OpenFile_Flags(t *testing.T) {
	tests := []struct {
		name       string
		flag       int
		exists     bool
		wantErr    error
		wantOpened bool // readable and writable Open-style handle
	}{
		{name: "O_RDWR existing", flag: os.O_RDWR, exists: true, wantOpened: true},
		{name: "O_WRONLY existing", flag: os.O_WRONLY, exists: true, wantOpened: true},
		{name: "O_APPEND existing", flag: os.O_WRONLY | os.O_APPEND, exists: true, wantOpened: true},
		{name: "O_CREATE existing", flag: os.O_RDWR | os.O_CREATE, exists: true, wantOpened: true},
		{name: "O_TRUNC existing streams", flag: os.O_RDWR | os.O_TRUNC, exists: true},
		{name: "O_CREATE missing streams", flag: os.O_WRONLY | os.O_CREATE},
		{name: "O_APPEND missing streams", flag: os.O_WRONLY | os.O_APPEND},
		{name: "O_TRUNC missing streams", flag: os.O_WRONLY | os.O_TRUNC},
		{name: "O_CREATE alone missing", flag: os.O_CREATE, wantErr: file.ErrFileNotFound},
		{name: "O_APPEND alone missing", flag: os.O_APPEND, wantErr: file.ErrFileNotFound},
		{name: "O_RDWR missing", flag: os.O_RDWR, wantErr: file.ErrFileNotFound},
		{name: "O_RDONLY missing", flag: os.O_RDONLY, wantErr: file.ErrFileNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)

			if tt.exists {
				mem.put("a.txt", "hello world")
			}

			f, err := fs.OpenFile("a.txt", tt.flag, 0o644)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, f)

				return
			}

			require.NoError(t, err)
			assert.IsType(t, &S3File{}, f)

			t.Cleanup(func() { _ = f.Close() })

			buf := make([]byte, 5)
			_, readErr := f.Read(buf)

			if !tt.wantOpened {
				require.Error(t, readErr, "a streaming handle cannot be read")
				return
			}

			require.NoError(t, readErr)
			assert.Equal(t, "hello", string(buf))

			_, err = f.Write([]byte("J"))
			require.NoError(t, err)
			assert.Equal(t, "helloJworld", mem.body("a.txt"))
		})
	}
}

func TestFileSystem_OpenedFile_WriteErrors(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	_, err = io.ReadFull(f, make([]byte, 5))
	require.NoError(t, err)

	// The object disappears: a write that must keep its old bytes cannot read them.
	require.NoError(t, fs.Remove("a.txt"))

	_, err = f.Write([]byte("x"))
	require.ErrorIs(t, err, os.ErrNotExist)

	_, err = f.WriteAt([]byte("x"), 0)
	require.ErrorIs(t, err, os.ErrNotExist)

	assert.Empty(t, mem.keys(), "a failed write stores nothing")
}

func TestFileSystem_OpenedFile_RefusedRequests(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	mem.refuse(http.MethodPut)

	_, err = f.Write([]byte("x"))
	require.ErrorContains(t, err, "AccessDenied")

	_, err = f.WriteAt([]byte("x"), 0)
	require.ErrorContains(t, err, "AccessDenied")

	assert.Equal(t, "hello world", mem.body("a.txt"), "a refused write changes nothing")

	mem.refuse(http.MethodGet)

	_, err = f.Seek(1, io.SeekStart)
	require.ErrorContains(t, err, "AccessDenied")
}

func TestFileSystem_OpenedFile_WritePastShrunkObject(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	_, err = io.ReadFull(f, make([]byte, 5))
	require.NoError(t, err)

	mem.put("a.txt", "hi")

	_, err = f.Write([]byte("x"))
	require.ErrorIs(t, err, file.ErrOutOfRange)
	assert.Equal(t, "hi", mem.body("a.txt"))
}

func TestFileSystem_OpenErrors(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello")
	mem.refuse(http.MethodGet)

	// The object exists, so a refused read must not look like a missing file.
	for _, flag := range []int{os.O_RDONLY, os.O_RDWR} {
		f, err := fs.OpenFile("a.txt", flag, 0)

		require.ErrorContains(t, err, "AccessDenied")
		require.NotErrorIs(t, err, file.ErrFileNotFound)
		assert.Nil(t, f)
	}

	// A write that cannot start returns the error and a file that is safe to use.
	created, err := fs.Create("")
	require.ErrorIs(t, err, errEmptyObjectName)
	require.ErrorIs(t, created.Close(), errEmptyObjectName)

	withOptions, err := fs.CreateWithOptions(t.Context(), "", nil)
	require.ErrorIs(t, err, errEmptyObjectName)
	require.ErrorIs(t, withOptions.Close(), errEmptyObjectName)
}

func TestFileSystem_OpenedFile_Seek(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "hello world")

	f, err := fs.Open("a.txt")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	read := func(n int) string {
		buf := make([]byte, n)
		got, _ := io.ReadFull(f, buf)

		return string(buf[:got])
	}

	pos, err := f.Seek(6, io.SeekStart)
	require.NoError(t, err)
	assert.EqualValues(t, 6, pos)
	assert.Equal(t, "wor", read(3))

	pos, err = f.Seek(1, io.SeekCurrent)
	require.NoError(t, err)
	assert.EqualValues(t, 10, pos)
	assert.Equal(t, "d", read(5))

	pos, err = f.Seek(-5, io.SeekEnd)
	require.NoError(t, err)
	assert.EqualValues(t, 6, pos)
	assert.Equal(t, "world", read(5))

	_, err = f.Seek(12, io.SeekStart)
	require.ErrorIs(t, err, file.ErrOutOfRange)

	_, err = f.Seek(-1, io.SeekStart)
	require.ErrorIs(t, err, file.ErrOutOfRange)

	_, err = f.Seek(0, 7)
	require.ErrorIs(t, err, os.ErrInvalid)
}

// Open, OpenFile, Create and CreateWithOptions all return *S3File, as the released package did.
func TestFileSystem_ReturnsS3File(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("a.txt", "x")
	mem.put("dir/a.txt", "x")

	opened, err := fs.Open("dir/a.txt")
	require.NoError(t, err)
	assert.IsType(t, &S3File{}, opened)
	assert.Equal(t, "a.txt", opened.Name())

	openFile, err := fs.OpenFile("a.txt", os.O_RDONLY, 0)
	require.NoError(t, err)
	assert.IsType(t, &S3File{}, openFile)

	created, err := fs.Create("b.txt")
	require.NoError(t, err)
	assert.IsType(t, &S3File{}, created)

	withOpts, err := fs.CreateWithOptions(context.Background(), "c.txt", nil)
	require.NoError(t, err)
	assert.IsType(t, &S3File{}, withOpts)

	// A Create handle streams: the object appears on Close, and Seek stays unsupported.
	_, err = created.Write([]byte("data"))
	require.NoError(t, err)
	assert.NotContains(t, mem.keys(), "b.txt")
	require.NoError(t, created.Close())
	assert.Equal(t, "data", mem.body("b.txt"))

	// A failed open returns a nil interface, not a typed nil *S3File.
	missing, err := fs.Open("missing.txt")
	require.ErrorIs(t, err, file.ErrFileNotFound)
	assert.Nil(t, missing)
}

func TestFileSystem_Create(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		content string
	}{
		{name: "fresh prefix needs no parent (3805 regression)", key: "fresh/prefix/a.txt", content: "payload"},
		{name: "top level key", key: "top.json", content: `{"a":1}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)

			f, err := fs.Create(tt.key)
			require.NoError(t, err)

			_, err = f.Write([]byte(tt.content))
			require.NoError(t, err)
			require.NoError(t, f.Close())

			assert.Equal(t, []string{tt.key}, mem.keys())
			assert.Equal(t, tt.content, mem.body(tt.key))
		})
	}
}

func TestFileSystem_CreateWithOptions(t *testing.T) {
	tests := []struct {
		name string
		opts *file.FileOptions
	}{
		{name: "nil options (3805 regression)", opts: nil},
		{name: "with metadata", opts: &file.FileOptions{ContentType: "text/csv", Metadata: map[string]string{"k": "v"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)

			f, err := fs.CreateWithOptions(context.Background(), "out/a.csv", tt.opts)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			assert.Equal(t, []string{"out/a.csv"}, mem.keys())
		})
	}
}

func TestFileSystem_Stat(t *testing.T) {
	tests := []struct {
		name      string
		target    string
		wantName  string
		wantDir   bool
		wantSize  int64
		wantErr   error
		wantLabel string
	}{
		{name: "file", target: "dir/a.txt", wantName: "a.txt", wantSize: 5},
		{name: "extensionless folder with keys under it", target: "dir", wantName: "dir", wantDir: true},
		{name: "folder holding only subfolders", target: "top", wantName: "top", wantDir: true},
		{name: "nested folder with a trailing slash", target: "top/sub/", wantName: "sub", wantDir: true},
		{name: "missing object is NOT_FOUND", target: "nope.txt", wantErr: file.ErrFileNotFound, wantLabel: "NOT_FOUND"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, metrics := newConnectedFS(t)
			mem.put("dir/a.txt", "hello")
			mem.put("top/sub/b.txt", "x")

			info, err := fs.Stat(tt.target)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.True(t, metrics.hasSample(file.AppFileStats, tt.wantLabel))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantName, info.Name())
			assert.Equal(t, tt.wantDir, info.IsDir())
			assert.Equal(t, tt.wantSize, info.Size())
		})
	}
}

func TestFileSystem_ReadDir(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("d/", "")
	mem.put("d/a.txt", "1")
	mem.put("d/sub/b.txt", "2")
	mem.put("d.txt", "3")

	inside := map[string]bool{"a.txt": false, "sub": true}
	root := map[string]bool{"d": true, "d.txt": false}

	for dir, want := range map[string]map[string]bool{"d": inside, "d/": inside, ".": root, "": root, "nope": {}} {
		t.Run(fmt.Sprintf("%q", dir), func(t *testing.T) {
			entries, err := fs.ReadDir(dir)
			require.NoError(t, err)

			got := map[string]bool{}
			for _, e := range entries {
				got[e.Name()] = e.IsDir()
			}

			assert.Equal(t, want, got)
		})
	}
}

func TestFileSystem_RemoveAll(t *testing.T) {
	all := []string{"logs", "logs-archive/c.txt", "logs.txt", "logs/", "logs/a.txt", "logs/sub/b.txt", "logsfoo"}
	siblings := []string{"logs-archive/c.txt", "logs.txt", "logsfoo"}

	tests := []struct {
		dir     string
		wantErr error
		want    []string
	}{
		{dir: "logs", want: siblings},
		{dir: "logs/", want: siblings},
		{dir: "logs/sub", want: []string{"logs", "logs-archive/c.txt", "logs.txt", "logs/", "logs/a.txt", "logsfoo"}},
		{dir: "logs.txt", want: []string{"logs", "logs-archive/c.txt", "logs/", "logs/a.txt", "logs/sub/b.txt", "logsfoo"}},
		{dir: "nope", want: all},
		{dir: "", wantErr: errRemoveBucketRoot, want: all},
		{dir: ".", wantErr: errRemoveBucketRoot, want: all},
		{dir: "/", wantErr: errRemoveBucketRoot, want: all},
		{dir: "//", wantErr: errRemoveBucketRoot, want: all},
		{dir: "logs/..", wantErr: errRemoveBucketRoot, want: all},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.dir), func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)

			for _, key := range all {
				mem.put(key, "x")
			}

			require.ErrorIs(t, fs.RemoveAll(tt.dir), tt.wantErr)
			assert.Equal(t, tt.want, mem.keys())
		})
	}
}

func TestFileSystem_RemoveAll_Errors(t *testing.T) {
	fs, mem, metrics := newConnectedFS(t)
	mem.put("logs/a.txt", "x")
	mem.refuse(http.MethodDelete)

	require.ErrorContains(t, fs.RemoveAll("logs"), "AccessDenied")
	assert.Equal(t, []string{"logs/a.txt"}, mem.keys())
	assert.True(t, metrics.hasSample(file.AppFileStats, file.StatusError))

	require.Error(t, New(&Config{}).RemoveAll("logs"), "a store that is not connected")
}

func TestFileSystem_Rename(t *testing.T) {
	tests := []struct {
		name     string
		from, to string
		wantKeys []string
	}{
		{name: "same folder", from: "d/a.txt", to: "d/b.txt", wantKeys: []string{"d/b.txt"}},
		{name: "across folders and extensions", from: "d/a.txt", to: "e/f/a.csv", wantKeys: []string{"e/f/a.csv"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, mem, _ := newConnectedFS(t)
			mem.put("d/a.txt", "1")

			require.NoError(t, fs.Rename(tt.from, tt.to))
			assert.Equal(t, tt.wantKeys, mem.keys())
		})
	}
}

func TestFileSystem_Remove(t *testing.T) {
	fs, mem, _ := newConnectedFS(t)
	mem.put("d/a.txt", "1")

	require.NoError(t, fs.Remove("d/a.txt"))
	assert.Empty(t, mem.keys())
}

func TestFileSystem_Getwd(t *testing.T) {
	fs, _, _ := newConnectedFS(t)

	wd, err := fs.Getwd()

	require.NoError(t, err)
	assert.Equal(t, testBucket, wd)
}

func TestFileSystem_GenerateSignedURL(t *testing.T) {
	fs, _, _ := newConnectedFS(t)

	got, err := fs.GenerateSignedURL(context.Background(), "d/a.txt", time.Hour, nil)

	require.NoError(t, err)
	assert.Contains(t, got, "/"+testBucket+"/d/a.txt")
	assert.Contains(t, got, "X-Amz-Signature=")
}

// TestFileSystem_ReadAt_Parallel reads one open file from 32 goroutines at once; run with -race.
func TestFileSystem_ReadAt_Parallel(t *testing.T) {
	const workers = 32

	fs, mem, _ := newConnectedFS(t)

	var content strings.Builder

	for i := range workers {
		content.WriteString(strings.Repeat(string(rune('a'+i%26)), 8))
	}

	mem.put("big.bin", content.String())

	f, err := fs.Open("big.bin")
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	var wg sync.WaitGroup

	errs := make(chan error, workers)

	for i := range workers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			buf := make([]byte, 8)
			want := strings.Repeat(string(rune('a'+i%26)), 8)

			n, err := f.ReadAt(buf, int64(i*8))
			if err != nil && !errors.Is(err, io.EOF) {
				errs <- err
				return
			}

			if n != 8 || string(buf) != want {
				errs <- fmt.Errorf("%w at offset %d: %q", errWrongBytes, i*8, buf[:n])
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Error(err)
	}
}

var errWrongBytes = errors.New("wrong bytes")

const (
	testRetryInterval = 5 * time.Millisecond
	testRetryWait     = 5 * time.Second
)

var errRetryConnect = errors.New("bucket unreachable")

// newRetryFS returns a file system over a mock provider whose retry ticks every testRetryInterval.
func newRetryFS(ctrl *gomock.Controller) (*fileSystem, *file.MockLogger, *file.MockStorageProvider) {
	logger := file.NewMockLogger(ctrl)
	provider := file.NewMockStorageProvider(ctrl)

	// ObserveOperation reports every connect attempt at debug level.
	logger.EXPECT().Debug(gomock.Any()).AnyTimes()
	logger.EXPECT().Infof("connected to %s", "test-bucket").AnyTimes()

	return &fileSystem{
		CommonFileSystem: &file.CommonFileSystem{Provider: provider, Location: "test-bucket", Logger: logger},
		retryInterval:    testRetryInterval,
	}, logger, provider
}

// runRetry starts startRetryConnect and returns a channel closed once it returns.
func runRetry(fs *fileSystem) <-chan struct{} {
	done := make(chan struct{})

	go func() {
		fs.startRetryConnect()
		close(done)
	}()

	return done
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(testRetryWait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestFileSystem_startRetryConnect_Restored(t *testing.T) {
	tests := []struct {
		name         string
		failedTicks  int
		wantRetryLog int
	}{
		{name: "first retry succeeds", failedTicks: 0, wantRetryLog: 0},
		{name: "retry fails and is logged before a later one succeeds", failedTicks: 2, wantRetryLog: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, logger, provider := newRetryFS(gomock.NewController(t))

			attempts := 0

			provider.EXPECT().Connect(gomock.Any()).DoAndReturn(func(any) error {
				attempts++

				if attempts <= tt.failedTicks {
					return errRetryConnect
				}

				return nil
			}).Times(tt.failedTicks + 1)

			logger.EXPECT().Debugf("S3 retry failed, will try again: %v", errRetryConnect).Times(tt.wantRetryLog)
			logger.EXPECT().Infof("S3 connection restored to bucket %s", "test-bucket")

			waitClosed(t, runRetry(fs), "the retry loop to restore the connection")

			assert.True(t, fs.IsConnected())
		})
	}
}

func TestFileSystem_startRetryConnect_StopsAtTick(t *testing.T) {
	tests := []struct {
		name string
		// stop runs inside the first failed connect attempt, so the loop sees it at the next tick.
		stop func(fs *fileSystem)
	}{
		{name: "retry disabled", stop: func(fs *fileSystem) { fs.SetDisableRetry(true) }},
		{name: "connected elsewhere", stop: func(fs *fileSystem) { fs.SetConnected(true) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, logger, provider := newRetryFS(gomock.NewController(t))

			// Exactly one attempt: the second tick must return before connecting.
			provider.EXPECT().Connect(gomock.Any()).DoAndReturn(func(any) error {
				tt.stop(fs)

				return errRetryConnect
			}).Times(1)

			logger.EXPECT().Debugf("S3 retry failed, will try again: %v", errRetryConnect).Times(1)

			waitClosed(t, runRetry(fs), "the retry loop to stop")
		})
	}
}

func TestNew_DefaultRetryInterval(t *testing.T) {
	fs, ok := New(&Config{}).(*fileSystem)

	require.True(t, ok)
	assert.Equal(t, defaultRetryInterval, fs.retryInterval)
	assert.Equal(t, time.Minute, defaultRetryInterval)
}

// The deprecated shims keep code written against earlier releases compiling and working.
func TestDeprecatedFileLog_PrettyPrint(t *testing.T) {
	msg, status := "  File   created  ", "SUCCESS"
	fl := FileLog{Operation: "  Create   file ", Duration: 1234, Status: &status, Message: &msg}

	var buf strings.Builder

	fl.PrettyPrint(&buf)

	assert.Contains(t, buf.String(), "Create file")
	assert.Contains(t, buf.String(), "File created")
	assert.Contains(t, buf.String(), "SUCCESS")
	assert.Contains(t, buf.String(), "AWS_S3")
}

func TestDeprecatedMocks(t *testing.T) {
	ctrl := gomock.NewController(t)

	var (
		_ Logger  = NewMockLogger(ctrl)
		_ Metrics = NewMockMetrics(ctrl)
	)

	client, presigner := NewMocks3Client(ctrl), NewMocks3Presigner(ctrl)
	client.EXPECT().DeleteObject(gomock.Any(), gomock.Any()).Return(nil, nil)

	_, err := client.DeleteObject(context.Background(), nil)
	require.NoError(t, err)

	presigner.EXPECT().PresignGetObject(gomock.Any(), gomock.Any()).Return(nil, nil)

	_, err = presigner.PresignGetObject(context.Background(), nil)
	require.NoError(t, err)

	logger := NewMockLogger(ctrl)
	logger.EXPECT().Warnf("x")
	logger.Warnf("x")

	metrics := NewMockMetrics(ctrl)
	metrics.EXPECT().NewHistogram("h", "d")
	metrics.NewHistogram("h", "d")
}

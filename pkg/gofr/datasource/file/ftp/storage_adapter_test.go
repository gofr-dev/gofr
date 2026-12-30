package ftp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	filedriver "github.com/goftp/file-driver"
	ftpserver "github.com/goftp/server"
	"github.com/jlaffaye/ftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/datasource/file"
)

var (
	errTest550      = &textproto.Error{Code: ftp.StatusFileUnavailable, Msg: "file not found"}
	errTest551      = &textproto.Error{Code: ftp.StatusPageTypeUnknown, Msg: "File not available"}
	errTestNotFound = &textproto.Error{Code: ftp.StatusFileActionIgnored, Msg: "requested file not found"}
	errTestTimeout  = errors.New("connection timeout")
	errTestGeneric  = errors.New("test error")
	errTestDial550  = errors.New(`failed to dial FTP server "127.0.0.1:5501": connection refused`)
)

// Test helpers

func setupTestFTPServer(t *testing.T) (server *ftpserver.Server, tmpDir string, cleanup func()) {
	t.Helper()

	tmpDir = t.TempDir()

	factory := &filedriver.FileDriverFactory{
		RootPath: tmpDir,
		Perm:     ftpserver.NewSimplePerm("test", "test"),
	}

	opts := &ftpserver.ServerOpts{
		Factory:  factory,
		Port:     0,
		Hostname: "127.0.0.1",
		// Empty, so the OS picks a free port for each data connection. A fixed range can collide
		// with a port another process holds on 127.0.0.1 (an ssh or kubectl forward). goftp binds
		// the passive listener on the wildcard address, which macOS allows next to such a
		// listener, so the client's data dial reaches the other process and RETR never gets data.
		PassivePorts: "",
		Auth:         &ftpserver.SimpleAuth{Name: "test", Password: "test"},
	}

	server = ftpserver.NewServer(opts)

	go func() {
		_ = server.ListenAndServe()
	}()

	time.Sleep(100 * time.Millisecond)

	cleanup = func() {
		_ = server.Shutdown()
	}

	return server, tmpDir, cleanup
}

func getTestConfig(port int) *Config {
	return &Config{
		Host:      "127.0.0.1",
		Port:      port,
		User:      "test",
		Password:  "test",
		RemoteDir: "",
	}
}

func createTestFile(t *testing.T, dir, name string, content []byte) string {
	t.Helper()

	filePath := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(filePath, content, 0600))

	return filePath
}

// Connect Tests

func TestStorageAdapter_Connect_NilConfig(t *testing.T) {
	adapter := &storageAdapter{}

	err := adapter.Connect(context.Background())

	require.Error(t, err)
	require.ErrorIs(t, err, errFTPConfigNil)
}

func TestStorageAdapter_Connect_AlreadyConnected(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	err := adapter.Connect(context.Background())

	require.NoError(t, err)
}

func TestStorageAdapter_Connect_Success(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}

	err := adapter.Connect(context.Background())

	require.NoError(t, err)
	assert.NotNil(t, adapter.conn)
}

// NewReader Tests

func TestStorageAdapter_NewReader_EmptyName(t *testing.T) {
	adapter := &storageAdapter{}

	reader, err := adapter.NewReader(context.Background(), "")

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errEmptyObjectName)
}

func TestStorageAdapter_NewReader_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	reader, err := adapter.NewReader(context.Background(), "test.txt")

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_NewReader_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	testData := []byte("hello world")
	createTestFile(t, tmpDir, "test.txt", testData)

	reader, err := adapter.NewReader(context.Background(), "test.txt")

	require.NoError(t, err)
	require.NotNil(t, reader)

	defer reader.Close()

	data, readErr := io.ReadAll(reader)
	require.NoError(t, readErr)
	assert.Equal(t, testData, data)
}

func TestStorageAdapter_NewReader_NotFound(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	reader, err := adapter.NewReader(context.Background(), "missing.txt")

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errObjectNotFound)
}

// NewRangeReader Tests

func TestStorageAdapter_NewRangeReader_EmptyName(t *testing.T) {
	adapter := &storageAdapter{}

	reader, err := adapter.NewRangeReader(context.Background(), "", 0, 10)

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errEmptyObjectName)
}

func TestStorageAdapter_NewRangeReader_NegativeOffset(t *testing.T) {
	adapter := &storageAdapter{}

	reader, err := adapter.NewRangeReader(context.Background(), "test.txt", -1, 10)

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errInvalidOffset)
}

func TestStorageAdapter_NewRangeReader_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	reader, err := adapter.NewRangeReader(context.Background(), "test.txt", 0, 10)

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_NewRangeReader_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	testData := []byte("hello world")
	createTestFile(t, tmpDir, "range.txt", testData)

	reader, err := adapter.NewRangeReader(context.Background(), "range.txt", 6, 5)

	require.NoError(t, err)
	require.NotNil(t, reader)

	defer reader.Close()

	data, readErr := io.ReadAll(reader)
	require.NoError(t, readErr)
	assert.Equal(t, "world", string(data))
}

func TestStorageAdapter_NewRangeReader_NotFound(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	reader, err := adapter.NewRangeReader(context.Background(), "missing.txt", 0, 10)

	require.Error(t, err)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, errObjectNotFound)
}

// NewWriter Tests

func TestStorageAdapter_NewWriter_EmptyName(t *testing.T) {
	adapter := &storageAdapter{}

	writer := adapter.NewWriter(context.Background(), "")

	n, err := writer.Write([]byte("test"))

	assert.Equal(t, 0, n)
	require.ErrorIs(t, err, errEmptyObjectName)
}

func TestStorageAdapter_NewWriter_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	writer := adapter.NewWriter(context.Background(), "test.txt")

	n, err := writer.Write([]byte("test"))

	assert.Equal(t, 0, n)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_NewWriter_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	testData := []byte("hello world")
	writer := adapter.NewWriter(context.Background(), "test.txt")

	n, err := writer.Write(testData)
	require.NoError(t, err)
	assert.Equal(t, len(testData), n)
	require.NoError(t, writer.Close())

	filePath := filepath.Join(tmpDir, "test.txt")
	assert.FileExists(t, filePath)

	data, readErr := os.ReadFile(filePath)
	require.NoError(t, readErr)
	assert.Equal(t, testData, data)
}

// FTPWriter Tests

func TestFTPWriter_Write_Success(t *testing.T) {
	writer := &ftpWriter{buffer: &bytes.Buffer{}}

	data := []byte("test data")
	n, err := writer.Write(data)

	require.NoError(t, err)
	assert.Equal(t, len(data), n)
	assert.Equal(t, data, writer.buffer.Bytes())
}

func TestFTPWriter_Write_AfterClose(t *testing.T) {
	writer := &ftpWriter{buffer: &bytes.Buffer{}}
	writer.closed.Store(true)

	n, err := writer.Write([]byte("test"))

	assert.Equal(t, 0, n)
	require.ErrorIs(t, err, errWriterAlreadyClosed)
}

func TestFTPWriter_Close_AlreadyClosed(t *testing.T) {
	writer := &ftpWriter{buffer: &bytes.Buffer{}}
	writer.closed.Store(true)

	err := writer.Close()

	require.NoError(t, err)
}

// FailWriter Tests

func TestFailWriter_Write(t *testing.T) {
	fw := &failWriter{err: errTestGeneric}

	n, err := fw.Write([]byte("test"))

	assert.Equal(t, 0, n)
	require.ErrorIs(t, err, errTestGeneric)
}

func TestFailWriter_Close(t *testing.T) {
	fw := &failWriter{err: errTestGeneric}

	err := fw.Close()

	require.ErrorIs(t, err, errTestGeneric)
}

// A write that cannot start is reported by Create itself, not only by the returned file's
// Write and Close (#3146).
func TestCreate_WriterStartErrorReturnsError(t *testing.T) {
	fs := &file.CommonFileSystem{Provider: &storageAdapter{}}

	f, err := fs.Create("")
	require.ErrorIs(t, err, errEmptyObjectName)
	require.NotNil(t, f)
	require.ErrorIs(t, f.Close(), errEmptyObjectName)
}

// DeleteObject Tests

func TestStorageAdapter_DeleteObject_EmptyName(t *testing.T) {
	adapter := &storageAdapter{}

	err := adapter.DeleteObject(context.Background(), "")

	require.Error(t, err)
	require.ErrorIs(t, err, errEmptyObjectName)
}

func TestStorageAdapter_DeleteObject_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	err := adapter.DeleteObject(context.Background(), "test.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_DeleteObject_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	testFile := createTestFile(t, tmpDir, "delete-me.txt", []byte("test"))

	err := adapter.DeleteObject(context.Background(), "delete-me.txt")

	require.NoError(t, err)
	assert.NoFileExists(t, testFile)
}

func TestStorageAdapter_DeleteObject_NotFound(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	err := adapter.DeleteObject(context.Background(), "missing.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, errObjectNotFound)
}

// CopyObject Tests

func TestStorageAdapter_CopyObject_EmptySource(t *testing.T) {
	adapter := &storageAdapter{}

	err := adapter.CopyObject(context.Background(), "", "dest.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, errEmptySourceOrDest)
}

func TestStorageAdapter_CopyObject_EmptyDestination(t *testing.T) {
	adapter := &storageAdapter{}

	err := adapter.CopyObject(context.Background(), "source.txt", "")

	require.Error(t, err)
	require.ErrorIs(t, err, errEmptySourceOrDest)
}

func TestStorageAdapter_CopyObject_SameSourceAndDest(t *testing.T) {
	adapter := &storageAdapter{}

	err := adapter.CopyObject(context.Background(), "file.txt", "file.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, errSameSourceAndDest)
}

func TestStorageAdapter_CopyObject_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	err := adapter.CopyObject(context.Background(), "source.txt", "dest.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_CopyObject_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	sourceData := []byte("copy me")
	createTestFile(t, tmpDir, "source.txt", sourceData)

	err := adapter.CopyObject(context.Background(), "source.txt", "dest.txt")

	require.NoError(t, err)

	destFile := filepath.Join(tmpDir, "dest.txt")
	assert.FileExists(t, destFile)

	data, readErr := os.ReadFile(destFile)
	require.NoError(t, readErr)
	assert.Equal(t, sourceData, data)
}

func TestStorageAdapter_CopyObject_SourceNotFound(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	err := adapter.CopyObject(context.Background(), "missing.txt", "dest.txt")

	require.Error(t, err)
	require.ErrorIs(t, err, errObjectNotFound)
}

// StatObject Tests

func TestStorageAdapter_StatObject_EmptyName(t *testing.T) {
	adapter := &storageAdapter{}

	info, err := adapter.StatObject(context.Background(), "")

	require.Error(t, err)
	assert.Nil(t, info)
	require.ErrorIs(t, err, errEmptyObjectName)
}

func TestStorageAdapter_StatObject_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	info, err := adapter.StatObject(context.Background(), "test.txt")

	require.Error(t, err)
	assert.Nil(t, info)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_StatObject_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	testData := []byte("test content")
	createTestFile(t, tmpDir, "stat-test.txt", testData)

	info, err := adapter.StatObject(context.Background(), "stat-test.txt")

	require.NoError(t, err)
	assert.Equal(t, "stat-test.txt", info.Name)
	assert.Equal(t, int64(len(testData)), info.Size)
	assert.False(t, info.IsDir)
}

func TestStorageAdapter_StatObject_NotFound(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	info, err := adapter.StatObject(context.Background(), "missing.txt")

	require.Error(t, err)
	assert.Nil(t, info)
	require.ErrorIs(t, err, errObjectNotFound)
	require.ErrorIs(t, err, os.ErrNotExist)
}

// ListObjects Tests

func TestStorageAdapter_ListObjects_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	objects, err := adapter.ListObjects(context.Background(), "prefix/")

	require.Error(t, err)
	assert.Nil(t, objects)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_ListObjects_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	createTestFile(t, tmpDir, "file1.txt", []byte("1"))
	createTestFile(t, tmpDir, "file2.txt", []byte("2"))

	objects, err := adapter.ListObjects(context.Background(), "")

	require.NoError(t, err)
	assert.Len(t, objects, 2)
	assert.Contains(t, objects, "file1.txt")
	assert.Contains(t, objects, "file2.txt")
}

func TestStorageAdapter_ListObjects_EmptyDirectory(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	objects, err := adapter.ListObjects(context.Background(), "")

	require.NoError(t, err)
	assert.Empty(t, objects)
}

// ListDir Tests

func TestStorageAdapter_ListDir_NilClient(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{}}

	files, dirs, err := adapter.ListDir(context.Background(), "prefix/")

	require.Error(t, err)
	assert.Nil(t, files)
	assert.Nil(t, dirs)
	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

func TestStorageAdapter_ListDir_Success(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	createTestFile(t, tmpDir, "file.txt", []byte("test"))

	files, dirs, err := adapter.ListDir(context.Background(), "")

	require.NoError(t, err)
	assert.Len(t, files, 1)
	assert.Equal(t, "file.txt", files[0].Name)
	assert.Empty(t, dirs)
}

// Helper Function Tests - Table Driven

func TestBuildPath(t *testing.T) {
	tests := []struct {
		name      string
		remoteDir string
		path      string
		expected  string
	}{
		{
			name:      "with_remote_dir",
			remoteDir: "/uploads",
			path:      "file.txt",
			expected:  "/uploads/file.txt",
		},
		{
			name:      "root_remote_dir",
			remoteDir: "/",
			path:      "file.txt",
			expected:  "file.txt",
		},
		{
			name:      "empty_remote_dir",
			remoteDir: "",
			path:      "file.txt",
			expected:  "file.txt",
		},
		{
			name:      "nested_path",
			remoteDir: "/base",
			path:      "subdir/file.txt",
			expected:  "/base/subdir/file.txt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := &storageAdapter{cfg: &Config{RemoteDir: tt.remoteDir}}

			result := adapter.buildPath(tt.path)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestResolveDirPath(t *testing.T) {
	tests := []struct {
		name      string
		remoteDir string
		prefix    string
		expected  string
	}{
		{
			name:      "empty_prefix",
			remoteDir: "/uploads",
			prefix:    "",
			expected:  "/uploads",
		},
		{
			name:      "dot_prefix",
			remoteDir: "/uploads",
			prefix:    ".",
			expected:  "/uploads",
		},
		{
			name:      "with_prefix",
			remoteDir: "/uploads",
			prefix:    "subdir",
			expected:  "/uploads/subdir",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := &storageAdapter{cfg: &Config{RemoteDir: tt.remoteDir}}

			result := adapter.resolveDirPath(tt.prefix)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildDirPrefix(t *testing.T) {
	tests := []struct {
		name     string
		dirName  string
		prefix   string
		expected string
	}{
		{
			name:     "with_prefix",
			dirName:  "subdir",
			prefix:   "parent",
			expected: "parent/subdir/",
		},
		{
			name:     "empty_prefix",
			dirName:  "subdir",
			prefix:   "",
			expected: "subdir/",
		},
		{
			name:     "dot_prefix",
			dirName:  "subdir",
			prefix:   ".",
			expected: "subdir/",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := &storageAdapter{}

			result := adapter.buildDirPrefix(tt.dirName, tt.prefix)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestProcessEntries(t *testing.T) {
	adapter := &storageAdapter{}

	tests := []struct {
		name          string
		entries       []*ftp.Entry
		prefix        string
		expectedFiles int
		expectedDirs  int
	}{
		{
			name: "mixed_content",
			entries: []*ftp.Entry{
				{Name: "file.txt", Type: ftp.EntryTypeFile, Size: 1024},
				{Name: "subdir", Type: ftp.EntryTypeFolder},
			},
			prefix:        "",
			expectedFiles: 1,
			expectedDirs:  1,
		},
		{
			name:          "empty",
			entries:       []*ftp.Entry{},
			prefix:        "",
			expectedFiles: 0,
			expectedDirs:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, dirs, err := adapter.processEntries(tt.entries, tt.prefix)

			require.NoError(t, err)
			assert.Len(t, files, tt.expectedFiles)
			assert.Len(t, dirs, tt.expectedDirs)
		})
	}
}

func TestHandleListError(t *testing.T) {
	adapter := &storageAdapter{}

	tests := []struct {
		name           string
		err            error
		expectNoError  bool
		expectEmptyRes bool
	}{
		{
			name:           "not_found_error",
			err:            errTest550,
			expectNoError:  true,
			expectEmptyRes: true,
		},
		{
			name:           "other_error",
			err:            errTestTimeout,
			expectNoError:  false,
			expectEmptyRes: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, dirs, err := adapter.handleListError(tt.err, "prefix")

			if tt.expectNoError {
				require.NoError(t, err)
				assert.Empty(t, files)
				assert.Empty(t, dirs)
			} else {
				require.Error(t, err)
				assert.Nil(t, files)
				assert.Nil(t, dirs)
			}
		})
	}
}

func TestIsFTPNotFoundError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "550_error",
			err:      errTest550,
			expected: true,
		},
		{
			name:     "551_error",
			err:      errTest551,
			expected: true,
		},
		{
			name:     "not_found_text",
			err:      errTestNotFound,
			expected: true,
		},
		{
			name:     "wrapped_550_reply",
			err:      fmt.Errorf("retr: %w", errTest550),
			expected: true,
		},
		{
			name:     "other_error",
			err:      errTestTimeout,
			expected: false,
		},
		{
			name:     "550_in_text_but_not_a_reply",
			err:      errTestDial550,
			expected: false,
		},
		{
			name:     "network_error_with_550_in_local_port",
			err:      &net.OpError{Op: "write", Net: "tcp", Err: net.ErrClosed, Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 55088}},
			expected: false,
		},
		{
			name:     "login_rejected_reply",
			err:      &textproto.Error{Code: ftp.StatusNotLoggedIn, Msg: "Login incorrect."},
			expected: false,
		},
		{
			name:     "nil_error",
			err:      nil,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isFTPNotFoundError(tt.err)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSafeUint64ToInt64(t *testing.T) {
	const maxInt64 = 1<<63 - 1

	tests := []struct {
		name     string
		input    uint64
		expected int64
	}{
		{
			name:     "valid_value",
			input:    1000,
			expected: 1000,
		},
		{
			name:     "max_int64",
			input:    uint64(maxInt64),
			expected: maxInt64,
		},
		{
			name:     "overflow",
			input:    uint64(maxInt64) + 1,
			expected: maxInt64,
		},
		{
			name:     "zero",
			input:    0,
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := safeUint64ToInt64(tt.input)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGetContentType(t *testing.T) {
	tests := []struct {
		name        string
		entry       *ftp.Entry
		contentType string
	}{
		{
			name:        "folder",
			entry:       &ftp.Entry{Name: "folder", Type: ftp.EntryTypeFolder},
			contentType: "application/x-directory",
		},
		{
			name:        "json",
			entry:       &ftp.Entry{Name: "data.json", Type: ftp.EntryTypeFile},
			contentType: "application/json",
		},
		{
			name:        "xml",
			entry:       &ftp.Entry{Name: "config.xml", Type: ftp.EntryTypeFile},
			contentType: "application/xml",
		},
		{
			name:        "text",
			entry:       &ftp.Entry{Name: "readme.txt", Type: ftp.EntryTypeFile},
			contentType: "text/plain; charset=utf-8",
		},
		{
			name:        "csv",
			entry:       &ftp.Entry{Name: "data.csv", Type: ftp.EntryTypeFile},
			contentType: "text/csv",
		},
		{
			name:        "html",
			entry:       &ftp.Entry{Name: "index.html", Type: ftp.EntryTypeFile},
			contentType: "text/html",
		},
		{
			name:        "htm",
			entry:       &ftp.Entry{Name: "page.htm", Type: ftp.EntryTypeFile},
			contentType: "text/html",
		},
		{
			name:        "pdf",
			entry:       &ftp.Entry{Name: "document.pdf", Type: ftp.EntryTypeFile},
			contentType: "application/pdf",
		},
		{
			name:        "zip",
			entry:       &ftp.Entry{Name: "archive.zip", Type: ftp.EntryTypeFile},
			contentType: "application/zip",
		},
		{
			name:        "jpeg",
			entry:       &ftp.Entry{Name: "photo.jpeg", Type: ftp.EntryTypeFile},
			contentType: "image/jpeg",
		},
		{
			name:        "jpg",
			entry:       &ftp.Entry{Name: "photo.jpg", Type: ftp.EntryTypeFile},
			contentType: "image/jpeg",
		},
		{
			name:        "png",
			entry:       &ftp.Entry{Name: "image.png", Type: ftp.EntryTypeFile},
			contentType: "image/png",
		},
		{
			name:        "gif",
			entry:       &ftp.Entry{Name: "animation.gif", Type: ftp.EntryTypeFile},
			contentType: "image/gif",
		},
		{
			name:        "unknown",
			entry:       &ftp.Entry{Name: "file.unknown", Type: ftp.EntryTypeFile},
			contentType: "application/octet-stream",
		},
		{
			name:        "no_extension",
			entry:       &ftp.Entry{Name: "README", Type: ftp.EntryTypeFile},
			contentType: "application/octet-stream",
		},
		{
			name:        "case_insensitive",
			entry:       &ftp.Entry{Name: "FILE.TXT", Type: ftp.EntryTypeFile},
			contentType: "text/plain; charset=utf-8",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getContentType(tt.entry)

			assert.Equal(t, tt.contentType, result)
		})
	}
}

// LimitedReadCloser Tests

func TestLimitedReadCloser_Read(t *testing.T) {
	data := []byte("hello world")
	reader := strings.NewReader(string(data))
	limited := &limitedReadCloser{
		Reader: io.LimitReader(reader, 5),
		Closer: io.NopCloser(reader),
	}

	buf := make([]byte, 10)
	n, err := limited.Read(buf)

	require.NoError(t, err)
	assert.Equal(t, 5, n)
	assert.Equal(t, "hello", string(buf[:n]))
}

func TestLimitedReadCloser_Close(t *testing.T) {
	reader := io.NopCloser(strings.NewReader("test"))
	limited := &limitedReadCloser{
		Reader: reader,
		Closer: reader,
	}

	err := limited.Close()

	require.NoError(t, err)
}

func TestStorageAdapter_Connect_Errors(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	wrongPassword := getTestConfig(server.Port)
	wrongPassword.Password = "wrong"

	tests := []struct {
		desc   string
		cfg    *Config
		expMsg string
	}{
		{desc: "empty host", cfg: &Config{Port: 21}, expMsg: errFTPConfigInvalid.Error()},
		{desc: "invalid port", cfg: &Config{Host: "127.0.0.1", Port: 0}, expMsg: errFTPConfigInvalid.Error()},
		{desc: "login failure", cfg: wrongPassword, expMsg: `FTP login failed for user "test"`},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			adapter := &storageAdapter{cfg: tc.cfg}

			err := adapter.Connect(t.Context())

			require.ErrorContains(t, err, tc.expMsg)
			assert.Nil(t, adapter.conn)
		})
	}
}

func TestStorageAdapter_ClosedConnection(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, tmpDir, "file.txt", []byte("data"))

	tests := []struct {
		desc   string
		call   func(s *storageAdapter) error
		expMsg string
	}{
		{
			desc:   "DeleteObject",
			call:   func(s *storageAdapter) error { return s.DeleteObject(t.Context(), "file.txt") },
			expMsg: `failed to delete object "file.txt"`,
		},
		{
			desc:   "CopyObject",
			call:   func(s *storageAdapter) error { return s.CopyObject(t.Context(), "file.txt", "copy.txt") },
			expMsg: `failed to read source object "file.txt"`,
		},
		{
			desc: "StatObject",
			call: func(s *storageAdapter) error {
				_, err := s.StatObject(t.Context(), "file.txt")
				return err
			},
			expMsg: `failed to get object attrs for "file.txt"`,
		},
		{
			desc: "ListObjects",
			call: func(s *storageAdapter) error {
				_, err := s.ListObjects(t.Context(), "dir")
				return err
			},
			expMsg: `failed to list objects with prefix "dir"`,
		},
		{
			desc: "ListDir",
			call: func(s *storageAdapter) error {
				_, _, err := s.ListDir(t.Context(), "dir")
				return err
			},
			expMsg: `failed to list directory "dir"`,
		},
		{
			desc: "writer Close",
			call: func(s *storageAdapter) error {
				w := s.NewWriter(t.Context(), "new.txt")

				_, _ = w.Write([]byte("data"))

				return w.Close()
			},
			expMsg: `failed to create writer for "new.txt"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
			require.NoError(t, adapter.Connect(t.Context()))
			require.NoError(t, adapter.conn.Quit())

			err := tc.call(adapter)

			require.ErrorContains(t, err, tc.expMsg)
		})
	}
}

func TestStorageAdapter_StatObject_EmptyDirectory(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	require.NoError(t, os.Mkdir(filepath.Join(tmpDir, "empty"), 0o700))

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "empty")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, "empty", info.Name)
}

func TestStorageAdapter_ListWithPrefix(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	require.NoError(t, os.Mkdir(filepath.Join(tmpDir, "sub"), 0o700))
	createTestFile(t, tmpDir, "sub/a.txt", []byte("abc"))

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(t.Context()))

	objects, err := adapter.ListObjects(t.Context(), "sub")
	require.NoError(t, err)
	assert.Equal(t, []string{"sub/a.txt"}, objects)

	infos, dirs, err := adapter.ListDir(t.Context(), "sub")
	require.NoError(t, err)
	assert.Empty(t, dirs)
	require.Len(t, infos, 1)
	assert.Equal(t, "sub/a.txt", infos[0].Name)
	assert.Equal(t, int64(3), infos[0].Size)
}

func TestStorageAdapter_NewRangeReader_NoLength(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, tmpDir, "range.txt", []byte("0123456789"))

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(t.Context()))

	reader, err := adapter.NewRangeReader(t.Context(), "range.txt", 7, 0)
	require.NoError(t, err)

	defer reader.Close()

	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "789", string(data))
}

func TestStorageAdapter_CopyObject_DestinationWriteFails(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, tmpDir, "src.txt", []byte("data"))

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(t.Context()))

	err := adapter.CopyObject(t.Context(), "src.txt", "missing/dir/copy.txt")

	require.ErrorContains(t, err, `failed to write destination object "missing/dir/copy.txt"`)
}

func TestStorageAdapter_ConnectConcurrentWithOperations(t *testing.T) {
	tests := []struct {
		name string
		op   func(a *storageAdapter)
	}{
		{name: "NewReader", op: func(a *storageAdapter) { _, _ = a.NewReader(t.Context(), "missing.txt") }},
		{name: "StatObject", op: func(a *storageAdapter) { _, _ = a.StatObject(t.Context(), "missing.txt") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, _, cleanup := setupTestFTPServer(t)
			defer cleanup()

			a := &storageAdapter{cfg: getTestConfig(server.Port)}

			var wg sync.WaitGroup

			wg.Go(func() { assert.NoError(t, a.Connect(t.Context())) })
			wg.Go(func() {
				for range 50 {
					tt.op(a)
				}
			})
			wg.Wait()

			_, err := a.StatObject(t.Context(), "missing.txt")
			require.NotErrorIs(t, err, errFTPClientNotInitialized)
		})
	}
}

func TestStorageAdapter_PublishConn_KeepsExisting(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	a := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, a.Connect(t.Context()))

	other := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, other.Connect(t.Context()))

	first, second := a.conn, other.conn

	a.publishConn(second)

	assert.Same(t, first, a.conn)
	require.Error(t, second.NoOp(), "redundant connection should be closed")
}

func TestStorageAdapter_ReaderDialFails(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, tmpDir, "file.txt", []byte("data"))

	tests := []struct {
		desc   string
		call   func(s *storageAdapter) error
		expMsg string
	}{
		{
			desc: "NewReader",
			call: func(s *storageAdapter) error {
				_, err := s.NewReader(t.Context(), "file.txt")
				return err
			},
			expMsg: `failed to create reader for "file.txt": FTP login failed`,
		},
		{
			desc: "NewRangeReader",
			call: func(s *storageAdapter) error {
				_, err := s.NewRangeReader(t.Context(), "file.txt", 1, 2)
				return err
			},
			expMsg: `failed to create reader for "file.txt" at offset 1: FTP login failed`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
			require.NoError(t, adapter.Connect(t.Context()))

			// Readers dial their own connection, so make that login fail.
			adapter.cfg.Password = "wrong"

			err := tc.call(adapter)

			require.ErrorContains(t, err, tc.expMsg)
		})
	}
}

// startFakeFTPServer serves FTP control connections that greet the client and answer each
// command with the reply listed for its verb (502 otherwise), so a test can make a login or a
// RETR fail with a reply of its choosing.
func startFakeFTPServer(t *testing.T, replies map[string]string) int {
	t.Helper()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go serveFakeFTP(conn, replies)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)

	return addr.Port
}

func serveFakeFTP(conn net.Conn, replies map[string]string) {
	defer conn.Close()

	_, _ = io.WriteString(conn, "220 ready\r\n")

	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		verb, _, _ := strings.Cut(lines.Text(), " ")
		if verb == "QUIT" {
			_, _ = io.WriteString(conn, "221 bye\r\n")

			return
		}

		reply, ok := replies[verb]
		if !ok {
			reply = "502 not implemented"
		}

		_, _ = io.WriteString(conn, reply+"\r\n")
	}
}

// A reader's own connection failing to log in says nothing about the object, so it must be
// reported as a reader failure, never as errObjectNotFound, whatever the user name or the
// server's reply text contains. The same holds for a RETR that fails for another reason.
func TestStorageAdapter_ReaderFailureIsNotObjectNotFound(t *testing.T) {
	server, tmpDir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, tmpDir, "file.txt", []byte("data"))

	failures := []struct {
		desc      string
		configure func(t *testing.T, cfg *Config)
		expMsg    string
	}{
		{desc: "user name contains 550", configure: func(_ *testing.T, cfg *Config) {
			cfg.User = "user550"
			cfg.Password = "wrong"
		}, expMsg: `FTP login failed for user "user550"`},
		{desc: "login rejected with a not-found reply", configure: func(t *testing.T, cfg *Config) {
			t.Helper()

			cfg.Port = startFakeFTPServer(t, map[string]string{"USER": "331 password required", "PASS": "530 User not found"})
		}, expMsg: "User not found"},
		{desc: "RETR fails for another reason", configure: func(t *testing.T, cfg *Config) {
			t.Helper()

			cfg.Port = startFakeFTPServer(t, map[string]string{
				"USER": "331 password required", "PASS": "230 logged in", "TYPE": "200 ok",
				"EPSV": "425 Can't open data connection", "PASV": "425 Can't open data connection",
			})
		}, expMsg: "Can't open data connection"},
	}

	readers := []struct {
		desc string
		open func(ctx context.Context, s *storageAdapter) error
	}{
		{desc: "NewReader", open: func(ctx context.Context, s *storageAdapter) error {
			_, err := s.NewReader(ctx, "file.txt")
			return err
		}},
		{desc: "NewRangeReader", open: func(ctx context.Context, s *storageAdapter) error {
			_, err := s.NewRangeReader(ctx, "file.txt", 1, 2)
			return err
		}},
	}

	for _, f := range failures {
		for _, r := range readers {
			t.Run(f.desc+"/"+r.desc, func(t *testing.T) {
				adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
				require.NoError(t, adapter.Connect(t.Context()))

				// Only the reader's dedicated connection sees the changed config.
				f.configure(t, adapter.cfg)

				err := r.open(t.Context(), adapter)

				require.ErrorIs(t, err, errFailedToCreateReader)
				require.NotErrorIs(t, err, errObjectNotFound)
				require.ErrorContains(t, err, f.expMsg)
			})
		}
	}
}

// goroutineT collects the assertions made on finishWithin's helper goroutine. testing only allows
// FailNow on the test goroutine, so FailNow here ends just the helper goroutine and finishWithin
// reports the collected failures on the test goroutine.
type goroutineT struct {
	mu   sync.Mutex
	errs []string
}

func (g *goroutineT) Errorf(format string, args ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.errs = append(g.errs, fmt.Sprintf(format, args...))
}

func (*goroutineT) FailNow() { runtime.Goexit() }

// failureReporter is the part of *testing.T that finishWithin reports through.
type failureReporter interface {
	Helper()
	Error(args ...any)
	Fatalf(format string, args ...any)
}

// finishWithin fails the test if fn does not return within d. A desynced FTP connection
// blocks forever, so tests of overlapping operations must not rely on the go test timeout.
// fn runs on its own goroutine, so it asserts through the require.TestingT it is given and
// never through the test's *testing.T.
func finishWithin(t failureReporter, d time.Duration, fn func(gt require.TestingT)) {
	t.Helper()

	gt := &goroutineT{}
	done := make(chan struct{})

	go func() {
		defer close(done)

		fn(gt)
	}()

	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("operation did not finish within %v", d)
	}

	gt.mu.Lock()
	defer gt.mu.Unlock()

	for _, msg := range gt.errs {
		t.Error(msg)
	}
}

// recordingReporter records what finishWithin reports, so its own behavior can be tested.
type recordingReporter struct {
	errs   []string
	fatals []string
}

func (*recordingReporter) Helper() {}

func (r *recordingReporter) Error(args ...any) { r.errs = append(r.errs, fmt.Sprint(args...)) }

func (r *recordingReporter) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
}

func TestFinishWithin(t *testing.T) {
	t.Run("reports failures from the helper goroutine", func(t *testing.T) {
		rec := &recordingReporter{}

		finishWithin(rec, time.Second, func(gt require.TestingT) {
			assert.Fail(gt, "first failure")
			require.Fail(gt, "second failure")
			assert.Fail(gt, "never reached: require stops the helper goroutine")
		})

		require.Len(t, rec.errs, 2)
		assert.Contains(t, rec.errs[0], "first failure")
		assert.Contains(t, rec.errs[1], "second failure")
		assert.Empty(t, rec.fatals)
	})

	t.Run("fails when fn does not return in time", func(t *testing.T) {
		rec := &recordingReporter{}
		release := make(chan struct{})

		finishWithin(rec, 50*time.Millisecond, func(require.TestingT) { <-release })
		close(release)

		assert.Equal(t, []string{"operation did not finish within 50ms"}, rec.fatals)
	})
}

func TestStorageAdapter_OperationsWhileReaderOpen(t *testing.T) {
	tests := []struct {
		desc  string
		check func(ctx context.Context, gt require.TestingT, a *storageAdapter)
	}{
		{desc: "StatObject", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			info, err := a.StatObject(ctx, "b.txt")
			require.NoError(gt, err)
			assert.Equal(gt, int64(8), info.Size)
		}},
		{desc: "ListObjects", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			objects, err := a.ListObjects(ctx, "")
			require.NoError(gt, err)
			assert.ElementsMatch(gt, []string{"a.txt", "b.txt"}, objects)
		}},
		{desc: "ListDir", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			objects, _, err := a.ListDir(ctx, "")
			require.NoError(gt, err)
			assert.Len(gt, objects, 2)
		}},
		{desc: "NewReader", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			r, err := a.NewReader(ctx, "b.txt")
			require.NoError(gt, err)

			data, err := io.ReadAll(r)
			require.NoError(gt, err)
			require.NoError(gt, r.Close())
			assert.Equal(gt, "BBBBBBBB", string(data))
		}},
		{desc: "NewRangeReader", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			r, err := a.NewRangeReader(ctx, "b.txt", 2, 3)
			require.NoError(gt, err)

			data, err := io.ReadAll(r)
			require.NoError(gt, err)
			assert.Equal(gt, "BBB", string(data))

			_ = r.Close()
		}},
		{desc: "CopyObject", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			require.NoError(gt, a.CopyObject(ctx, "b.txt", "c.txt"))
		}},
		{desc: "DeleteObject", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			require.NoError(gt, a.DeleteObject(ctx, "b.txt"))
		}},
		{desc: "NewWriter", check: func(ctx context.Context, gt require.TestingT, a *storageAdapter) {
			w := a.NewWriter(ctx, "d.txt")
			_, err := w.Write([]byte("DD"))
			require.NoError(gt, err)
			require.NoError(gt, w.Close())
		}},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			server, dir, cleanup := setupTestFTPServer(t)
			defer cleanup()

			createTestFile(t, dir, "a.txt", []byte("AAAA"))
			createTestFile(t, dir, "b.txt", []byte("BBBBBBBB"))

			a := &storageAdapter{cfg: getTestConfig(server.Port)}
			require.NoError(t, a.Connect(t.Context()))

			finishWithin(t, 5*time.Second, func(gt require.TestingT) {
				reader, err := a.NewReader(t.Context(), "a.txt")
				require.NoError(gt, err)

				// A failed check ends this goroutine early; the reader must still be closed.
				defer func() { _ = reader.Close() }()

				tc.check(t.Context(), gt, a)

				data, err := io.ReadAll(reader)
				require.NoError(gt, err)
				require.NoError(gt, reader.Close())
				assert.Equal(gt, "AAAA", string(data))

				_, err = a.StatObject(t.Context(), "a.txt")
				require.NoError(gt, err, "shared connection must still work")
			})
		})
	}
}

func TestStorageAdapter_UnclosedReaderDoesNotBlock(t *testing.T) {
	server, dir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, dir, "a.txt", []byte("AAAA"))

	a := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, a.Connect(t.Context()))

	finishWithin(t, 5*time.Second, func(gt require.TestingT) {
		leaked, err := a.NewReader(t.Context(), "a.txt")
		require.NoError(gt, err)

		t.Cleanup(func() { _ = leaked.Close() })

		for range 5 {
			_, err := a.StatObject(t.Context(), "a.txt")
			require.NoError(gt, err)
		}
	})
}

func TestConnReader_CloseTwice(t *testing.T) {
	server, dir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, dir, "a.txt", []byte("AAAA"))

	a := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, a.Connect(t.Context()))

	r, err := a.NewReader(t.Context(), "a.txt")
	require.NoError(t, err)

	_, err = io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	require.NoError(t, r.Close(), "second Close must do nothing")

	cr, ok := r.(*connReader)
	require.True(t, ok)

	_, err = cr.resp.Read(make([]byte, 1))
	require.ErrorIs(t, err, net.ErrClosed, "data connection must be closed")
	require.Error(t, cr.conn.NoOp(), "dedicated control connection must be closed")
}

func TestStorageAdapter_ConcurrentSharedConnOperations(t *testing.T) {
	tests := []struct {
		desc string
		op   func(ctx context.Context, a *storageAdapter, i int) error
	}{
		{desc: "StatObject", op: func(ctx context.Context, a *storageAdapter, _ int) error {
			_, err := a.StatObject(ctx, "a.txt")
			return err
		}},
		{desc: "ListObjects", op: func(ctx context.Context, a *storageAdapter, _ int) error {
			_, err := a.ListObjects(ctx, "")
			return err
		}},
		{desc: "ListDir", op: func(ctx context.Context, a *storageAdapter, _ int) error {
			_, _, err := a.ListDir(ctx, "")
			return err
		}},
		{desc: "CopyObject", op: func(ctx context.Context, a *storageAdapter, i int) error {
			return a.CopyObject(ctx, "a.txt", fmt.Sprintf("copy%02d.txt", i))
		}},
		{desc: "DeleteObject", op: func(ctx context.Context, a *storageAdapter, i int) error {
			return a.DeleteObject(ctx, fmt.Sprintf("del%02d.txt", i))
		}},
		{desc: "NewWriter", op: func(ctx context.Context, a *storageAdapter, i int) error {
			w := a.NewWriter(ctx, fmt.Sprintf("w%02d.txt", i))
			_, err := w.Write([]byte("data"))

			return errors.Join(err, w.Close())
		}},
	}

	const workers = 10

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			server, dir, cleanup := setupTestFTPServer(t)
			defer cleanup()

			createTestFile(t, dir, "a.txt", []byte("AAAA"))

			for i := range workers {
				createTestFile(t, dir, fmt.Sprintf("del%02d.txt", i), []byte("x"))
			}

			a := &storageAdapter{cfg: getTestConfig(server.Port)}
			require.NoError(t, a.Connect(t.Context()))

			opErrs := make([]error, workers)
			statErrs := make([]error, workers)

			finishWithin(t, 10*time.Second, func(require.TestingT) {
				var wg sync.WaitGroup

				for i := range workers {
					wg.Go(func() { opErrs[i] = tc.op(t.Context(), a, i) })
					wg.Go(func() {
						_, statErrs[i] = a.StatObject(t.Context(), "a.txt")
					})
				}

				wg.Wait()
			})

			for i := range workers {
				require.NoError(t, opErrs[i], "%s #%d", tc.desc, i)
				require.NoError(t, statErrs[i], "StatObject #%d", i)
			}
		})
	}
}

const (
	fakeFeatMLST   = "211-Features:\r\n MLST type*;size*;modify*;\r\n211 End"
	fakeMLSTLogs   = "250-Listing\r\n Type=dir;Size=4096;Modify=20240102030405; logs\r\n250 End"
	fakeMLSTAppLog = "250-Listing\r\n Type=file;Size=12;Modify=20240102030405; app.log\r\n250 End"
)

func TestStorageAdapter_StatObject_Root(t *testing.T) {
	fs, _ := newDirTestFS(t, "")

	adapter, ok := fs.Provider.(*storageAdapter)
	require.True(t, ok)

	for _, name := range []string{".", "/"} {
		info, err := adapter.StatObject(t.Context(), name)

		require.NoError(t, err, name)
		assert.True(t, info.IsDir, name)
	}
}

func TestStorageAdapter_StatObject_UsesMLST(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		"MLST": fakeMLSTLogs,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, "logs", info.Name)
	assert.Equal(t, int64(4096), info.Size)
	assert.False(t, info.LastModified.IsZero())
}

func TestStorageAdapter_StatObject_MLSTFile(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		"MLST": fakeMLSTAppLog,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.False(t, info.IsDir)
	assert.Equal(t, int64(12), info.Size)
}

func TestStorageAdapter_StatObject_MLSTNotFound(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		"MLST": "550 No such file or directory",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "nope")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Nil(t, info)
}

func TestStorageAdapter_MakeDir_MLSTServer(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		"MKD":  "550 exists",
		"MLST": fakeMLSTLogs,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	// MKD is refused, but MLST shows a directory by that name, so the call succeeds.
	require.NoError(t, adapter.makeDir(t.Context(), "logs"))
}

func TestStorageAdapter_MakeDir_Failure(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		"MKD":  "550 permission denied",
		"MLST": "550 No such file or directory",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	err := adapter.makeDir(t.Context(), "logs")

	require.ErrorIs(t, err, errFailedToMakeDir)
}

func TestStorageAdapter_MakeDir_NameIsFile(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		"MKD":  "550 exists",
		"MLST": fakeMLSTAppLog,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	require.ErrorIs(t, adapter.makeDir(t.Context(), "app.log"), errNotADirectory)
}

// fakeFTPSpec describes the server startFakeFTP runs. It has no MLST and answers LIST over a
// passive data connection. lists maps the LIST argument ("" for the working directory) to the
// listing; a path not in lists gets a 550 reply.
type fakeFTPSpec struct {
	lists map[string]string
	// sizes maps a path to the size of that file, and to its MDTM; any other path, a directory
	// included, gets a 550 reply. With sizes nil the server does not advertise SIZE or MDTM.
	sizes map[string]string
	// dirs are the paths CWD enters; any other path gets a 550 reply.
	dirs []string
	// refusePWD makes PWD answer 502, as a server that cannot say where it is.
	refusePWD bool
	// dirMDTM makes MDTM answer for the paths in dirs too.
	dirMDTM bool
	// noSize makes SIZE answer 502, so that sizes only sets what MDTM answers.
	noSize bool
	// home is the working directory PWD reports; fakeHome when empty.
	home string
	// refuseReturn makes CWD back to the login directory (fakeHome) answer 550.
	refuseReturn bool
}

// fakeHome is the working directory the fake server reports for PWD.
const fakeHome = "/home"

func (s fakeFTPSpec) homeDir() string {
	if s.home == "" {
		return fakeHome
	}

	return s.home
}

// fakeLog records the SIZE, MDTM, PWD, CWD and LIST commands a fake server received.
type fakeLog struct {
	mu   sync.Mutex
	cmds []string
}

func (l *fakeLog) add(cmd string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.cmds = append(l.cmds, cmd)
}

// take returns the commands received since the last call.
func (l *fakeLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	cmds := l.cmds
	l.cmds = nil

	return cmds
}

// startFakeListFTPServer starts a fake server that only has the given listings.
func startFakeListFTPServer(t *testing.T, lists map[string]string) int {
	t.Helper()

	port, _ := startFakeFTP(t, fakeFTPSpec{lists: lists})

	return port
}

// startFakeSizeFTPServer is startFakeListFTPServer for a server that also answers SIZE and
// MDTM, like vsftpd.
func startFakeSizeFTPServer(t *testing.T, lists, sizes map[string]string) (port int, log *fakeLog) {
	t.Helper()

	return startFakeFTP(t, fakeFTPSpec{lists: lists, sizes: sizes})
}

func startFakeFTP(tb testing.TB, spec fakeFTPSpec) (port int, log *fakeLog) {
	tb.Helper()

	log = &fakeLog{}

	ln, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	require.NoError(tb, err)

	tb.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go serveFakeListFTP(tb, conn, spec, log)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(tb, ok)

	return addr.Port, log
}

func serveFakeListFTP(tb testing.TB, conn net.Conn, spec fakeFTPSpec, log *fakeLog) {
	tb.Helper()

	defer conn.Close()

	_, _ = io.WriteString(conn, "220 ready\r\n")

	var data net.Listener

	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		verb, arg, _ := strings.Cut(lines.Text(), " ")

		if serveFakeCommand(conn, spec, log, verb, arg) {
			continue
		}

		switch verb {
		case "QUIT":
			_, _ = io.WriteString(conn, "221 bye\r\n")

			return
		case "EPSV":
			data = openFakeDataListener(tb, conn)
		case "LIST":
			log.add(strings.TrimSpace(verb + " " + arg))
			serveFakeList(conn, data, spec.lists, arg)

			data = nil
		default:
			_, _ = io.WriteString(conn, "502 not implemented\r\n")
		}
	}
}

// serveFakeCommand answers the commands that need no data connection, and reports whether verb
// was one of them. SIZE, MDTM, PWD and CWD are recorded in log.
func serveFakeCommand(conn net.Conn, spec fakeFTPSpec, log *fakeLog, verb, arg string) bool {
	switch verb {
	case "USER":
		_, _ = io.WriteString(conn, "230 logged in\r\n")
	case "TYPE":
		_, _ = io.WriteString(conn, "200 binary\r\n")
	case "FEAT":
		serveFakeFeat(conn, spec.sizes)
	case "SIZE":
		log.add("SIZE " + arg)
		serveFakeSize(conn, spec, arg)
	case "MDTM":
		log.add("MDTM " + arg)
		serveFakeMDTM(conn, spec, arg)
	case "PWD":
		log.add("PWD")
		serveFakePWD(conn, spec)
	case "CWD":
		log.add("CWD " + arg)
		serveFakeCWD(conn, spec, arg)
	default:
		return false
	}

	return true
}

func serveFakePWD(conn net.Conn, spec fakeFTPSpec) {
	if spec.refusePWD {
		_, _ = io.WriteString(conn, "502 not implemented\r\n")

		return
	}

	// A quote inside the name is doubled, as RFC 959 says.
	quoted := strings.ReplaceAll(spec.homeDir(), `"`, `""`)

	_, _ = fmt.Fprintf(conn, "257 \"%s\" is the current directory\r\n", quoted)
}

func serveFakeCWD(conn net.Conn, spec fakeFTPSpec, arg string) {
	enter := slices.Contains(spec.dirs, arg) || (arg == spec.homeDir() && !spec.refuseReturn)
	if !enter {
		_, _ = io.WriteString(conn, "550 Failed to change directory.\r\n")

		return
	}

	_, _ = io.WriteString(conn, "250 Directory successfully changed.\r\n")
}

func serveFakeFeat(conn net.Conn, sizes map[string]string) {
	if sizes == nil {
		_, _ = io.WriteString(conn, "502 not implemented\r\n")

		return
	}

	_, _ = io.WriteString(conn, "211-Features:\r\n SIZE\r\n MDTM\r\n211 End\r\n")
}

func serveFakeSize(conn net.Conn, spec fakeFTPSpec, arg string) {
	if spec.sizes == nil || spec.noSize {
		_, _ = io.WriteString(conn, "502 not implemented\r\n")

		return
	}

	size, ok := spec.sizes[arg]
	if !ok {
		_, _ = io.WriteString(conn, "550 Could not get file size.\r\n")

		return
	}

	_, _ = fmt.Fprintf(conn, "213 %s\r\n", size)
}

func serveFakeMDTM(conn net.Conn, spec fakeFTPSpec, arg string) {
	if spec.dirMDTM && slices.Contains(spec.dirs, arg) {
		_, _ = io.WriteString(conn, "213 20240102030405\r\n")

		return
	}

	if _, ok := spec.sizes[arg]; !ok {
		_, _ = io.WriteString(conn, "550 Could not get file modification time.\r\n")

		return
	}

	_, _ = io.WriteString(conn, "213 20240102030405\r\n")
}

func openFakeDataListener(tb testing.TB, conn net.Conn) net.Listener {
	tb.Helper()

	l, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return nil
	}

	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		_ = l.Close()
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return nil
	}

	_, _ = fmt.Fprintf(conn, "229 Entering Extended Passive Mode (|||%d|)\r\n", addr.Port)

	return l
}

func serveFakeList(conn net.Conn, data net.Listener, lists map[string]string, arg string) {
	if data == nil {
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return
	}

	defer data.Close()

	dc, err := data.Accept()
	if err != nil {
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return
	}

	listing, ok := lists[arg]
	if !ok {
		_ = dc.Close()
		_, _ = io.WriteString(conn, "550 No such file or directory\r\n")

		return
	}

	_, _ = io.WriteString(conn, "150 listing\r\n")
	_, _ = io.WriteString(dc, listing)
	_ = dc.Close()
	_, _ = io.WriteString(conn, "226 done\r\n")
}

// vsftpd, which has no MLST, hides dot-entries from a directory LIST by default but answers a
// LIST naming the file, so Stat of a dotfile must not report it missing.
func TestStorageAdapter_StatObject_DotfileHiddenFromParentList(t *testing.T) {
	port := startFakeListFTPServer(t, map[string]string{
		"":     "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
		".env": "-rw-r--r--   1 u g   34 Jan  2 03:04 .env\r\n",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), ".env")

	require.NoError(t, err)
	assert.False(t, info.IsDir)
	assert.Equal(t, ".env", info.Name)
	assert.Equal(t, int64(34), info.Size)
}

// A hidden dot-directory lists its children, which are not the directory. CWD enters it, so
// it is found even when empty.
func TestStorageAdapter_StatObject_HiddenDotDirFoundWithCWD(t *testing.T) {
	port, _ := startFakeFTP(t, fakeFTPSpec{
		lists: map[string]string{
			"":       "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
			".cache": "-rw-r--r--   1 u g    5 Jan  2 03:04 blob\r\n",
			".none":  "",
		},
		dirs: []string{".cache", ".none"},
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	for _, name := range []string{".cache", ".none"} {
		info, err := adapter.StatObject(t.Context(), name)

		require.NoError(t, err, name)
		assert.True(t, info.IsDir, name)
		assert.Equal(t, name, info.Name)
		assert.Zero(t, info.Size, name)
	}

	info, err := adapter.StatObject(t.Context(), ".missing")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Nil(t, info)
}

// "/" is listed with LIST /, the path development sends, and not with a bare LIST.
func TestStorageAdapter_StatObject_RootSlashListsSlash(t *testing.T) {
	port, log := startFakeSizeFTPServer(t, map[string]string{
		"/": "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
	}, nil)

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "/")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, []string{"LIST /"}, log.take())
}

// Stat of "." and "/" list the path development lists, buildPath(name), with or without a
// RemoteDir, and report the time of the first entry of that listing. An empty root has no time.
func TestStorageAdapter_StatObject_RootTimeIsFirstEntryTime(t *testing.T) {
	const (
		first  = "-rw-r--r--   1 u g   12 Jan  2  2024 a.log\r\n"
		second = "-rw-r--r--   1 u g   12 Mar  5  2023 b.log\r\n"
	)

	port, log := startFakeSizeFTPServer(t, map[string]string{
		".": first + second, "/": first + second, "./": first + second, "/base": first + second, "/empty": "",
	}, nil)

	cases := []struct {
		remoteDir string
		name      string
		listed    string
	}{
		{"", ".", "."}, {"", "/", "/"}, {"", "./", "./"},
		{"/", ".", "."}, {"/", "/", "/"}, {"/", "./", "./"},
		{"/base", ".", "/base"}, {"/base", "/", "/base"}, {"/base", "./", "/base"},
	}

	for _, tc := range cases {
		cfg := getTestConfig(port)
		cfg.RemoteDir = tc.remoteDir

		adapter := &storageAdapter{cfg: cfg}
		require.NoError(t, adapter.Connect(t.Context()))

		conn, err := adapter.serverConn()
		require.NoError(t, err)

		entries, err := conn.List(tc.listed)
		require.NoError(t, err)
		require.Len(t, entries, 2)

		log.take()

		info, err := adapter.StatObject(t.Context(), tc.name)

		require.NoError(t, err, tc)
		assert.True(t, info.IsDir, tc)
		assert.True(t, entries[0].Time.Equal(info.LastModified), "%v: %v", tc, info.LastModified)
		assert.False(t, info.LastModified.IsZero(), tc)
		assert.Equal(t, []string{strings.TrimSpace("LIST " + tc.listed)}, log.take(), tc)
	}

	cfg := getTestConfig(port)
	cfg.RemoteDir = "/empty"

	adapter := &storageAdapter{cfg: cfg}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), ".")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.True(t, info.LastModified.IsZero())
}

func TestStorageAdapter_StatObject_TrailingSlashAndBaseName(t *testing.T) {
	port := startFakeFTPServer(t, map[string]string{
		"USER": "230 logged in",
		"FEAT": fakeFeatMLST,
		"TYPE": "200 binary",
		// Some servers report the full path as the entry name.
		"MLST": "250-Listing\r\n Type=dir;Size=4096;Modify=20240102030405; /srv/data/sub/logs\r\n250 End",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	for _, name := range []string{"sub/logs", "sub/logs/"} {
		info, err := adapter.StatObject(t.Context(), name)

		require.NoError(t, err, name)
		assert.Equal(t, "logs", info.Name, name)
		assert.True(t, info.IsDir, name)
	}
}

// A hidden name that answers with a folder, or with several entries, is a directory listing
// and not the file.
func TestStorageAdapter_StatObject_HiddenNameListingIsNotAFile(t *testing.T) {
	port := startFakeListFTPServer(t, map[string]string{
		"":      "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
		".dir":  "drwxr-xr-x   2 u g 4096 Jan  2 03:04 .dir\r\n",
		".many": "-rw-r--r--   1 u g   34 Jan  2 03:04 .many\r\n-rw-r--r--   1 u g    5 Jan  2 03:04 other\r\n",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	for _, name := range []string{".dir", ".many"} {
		info, err := adapter.StatObject(t.Context(), name)

		require.ErrorIs(t, err, errObjectNotFound, name)
		assert.Nil(t, info, name)
	}
}

// makeDir and StatObject share one control connection, which is not safe for concurrent use.
// Run under -race, this fails when either of them stops serializing on cmdMu.
func TestStorageAdapter_MakeDirAndStatObject_Concurrent(t *testing.T) {
	const (
		workers    = 4
		iterations = 10
	)

	fs, root := newDirTestFS(t, "/base")

	adapter, ok := fs.Provider.(*storageAdapter)
	require.True(t, ok)

	require.NoError(t, os.Mkdir(filepath.Join(root, "seed"), 0o700))

	errs := make(chan error, 2*workers*iterations)

	var wg sync.WaitGroup

	for w := range workers {
		wg.Add(2)

		go func() {
			defer wg.Done()

			for i := range iterations {
				errs <- adapter.makeDir(t.Context(), fmt.Sprintf("made-%d-%d", w, i))
			}
		}()

		go func() {
			defer wg.Done()

			for range iterations {
				info, err := adapter.StatObject(t.Context(), "seed")
				if err == nil && !info.IsDir {
					err = errNotADirectory
				}

				errs <- err
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	for w := range workers {
		for i := range iterations {
			requireDir(t, filepath.Join(root, fmt.Sprintf("made-%d-%d", w, i)))
		}
	}
}

// Without MLST, a file is stat'ed with SIZE and MDTM, so its parent is not listed. A dotfile in
// a subdirectory, which vsftpd leaves out of every listing, is found the same way.
func TestStorageAdapter_StatObject_SizeBeforeParentList(t *testing.T) {
	port, log := startFakeSizeFTPServer(t,
		map[string]string{},
		map[string]string{"app.log": "12", "dir/.env": "34"})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.False(t, info.IsDir)
	assert.Equal(t, "app.log", info.Name)
	assert.Equal(t, int64(12), info.Size)
	assert.Equal(t, time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC), info.LastModified)

	info, err = adapter.StatObject(t.Context(), "dir/.env")

	require.NoError(t, err)
	assert.Equal(t, ".env", info.Name)
	assert.Equal(t, int64(34), info.Size)
	assert.Equal(t, []string{"SIZE app.log", "SIZE .", "MDTM app.log", "SIZE dir/.env", "MDTM dir/.env"}, log.take())
}

// Some servers answer SIZE for a directory too. There SIZE cannot tell a file from a directory, so
// a folder is found with CWD and a file by listing the file itself. A path SIZE refuses is missing,
// without a listing of the parent. Only a file whose own listing is empty needs the parent.
func TestStorageAdapter_StatObject_SizeAnsweredForDirectories(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		lists: map[string]string{
			"": "drwxr-xr-x   2 u g 4096 Jan  2 03:04 logs\r\n" +
				"-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n" +
				"-rw-r--r--   1 u g   34 Jan  2 03:04 quiet.log\r\n",
			"app.log":   "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
			"quiet.log": "",
			"gone":      "",
		},
		sizes: map[string]string{".": "4096", "logs": "4096", "app.log": "12", "quiet.log": "34"},
		dirs:  []string{"logs"},
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, []string{"SIZE logs", "SIZE .", "PWD", "CWD logs", "CWD /home", "MDTM logs"}, log.take())

	info, err = adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.False(t, info.IsDir)
	assert.Equal(t, int64(12), info.Size)
	assert.Equal(t, []string{"SIZE app.log", "PWD", "CWD app.log", "LIST app.log"}, log.take())

	info, err = adapter.StatObject(t.Context(), "quiet.log")

	require.NoError(t, err)
	assert.False(t, info.IsDir)
	assert.Equal(t, int64(34), info.Size)
	assert.Equal(t, []string{"SIZE quiet.log", "PWD", "CWD quiet.log", "LIST quiet.log", "LIST"}, log.take())

	// The listing of a missing path is a 550 for the first name and empty for the second.
	for _, name := range []string{"missing", "gone"} {
		info, err = adapter.StatObject(t.Context(), name)

		require.ErrorIs(t, err, errObjectNotFound, name)
		assert.Nil(t, info, name)
		assert.Equal(t, []string{"SIZE " + name, "PWD", "CWD " + name, "LIST " + name}, log.take())
	}
}

// SIZE is refused for a directory and for a missing path alike. A folder is then found with CWD
// (and back), a missing path by listing the path itself, and neither lists the parent.
func TestStorageAdapter_StatObject_FolderAndMissingPathDoNotListParent(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		lists: map[string]string{"": "drwxr-xr-x   2 u g 4096 Jan  2 03:04 logs\r\n", "gone": ""},
		sizes: map[string]string{},
		dirs:  []string{"logs"},
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, "logs", info.Name)
	assert.Equal(t, []string{"SIZE logs", "PWD", "CWD logs", "CWD /home", "MDTM logs"}, log.take())

	// A 550 for the listing of the path itself.
	info, err = adapter.StatObject(t.Context(), "missing")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Nil(t, info)
	assert.Equal(t, []string{"SIZE missing", "PWD", "CWD missing", "LIST missing"}, log.take())

	// An empty answer for the listing of the path itself.
	info, err = adapter.StatObject(t.Context(), "gone")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Nil(t, info)
	assert.Equal(t, []string{"SIZE gone", "PWD", "CWD gone", "LIST gone"}, log.take())
}

// A folder gets its time from MDTM when the server answers MDTM for it.
func TestStorageAdapter_StatObject_FolderTimeFromMDTM(t *testing.T) {
	port, _ := startFakeFTP(t, fakeFTPSpec{
		sizes:   map[string]string{},
		dirs:    []string{"logs"},
		dirMDTM: true,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC), info.LastModified)
}

// A server that cannot say where the connection is gets no CWD, which could not be undone, and
// no empty listing is taken for a missing path: the parent listing decides.
func TestStorageAdapter_StatObject_NoPWDListsParent(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		lists:     map[string]string{"": "drwxr-xr-x   2 u g 4096 Jan  2 03:04 logs\r\n"},
		sizes:     map[string]string{},
		refusePWD: true,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, []string{"SIZE logs", "PWD", "LIST"}, log.take())

	info, err = adapter.StatObject(t.Context(), "missing")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Nil(t, info)
	assert.Equal(t, []string{"SIZE missing", "PWD", "LIST"}, log.take())
}

// A server without SIZE answers 502, which proves nothing about the path, so an empty listing of
// the path is not taken for a missing path either: the parent listing decides.
func TestStorageAdapter_StatObject_NoSizeListsParent(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		lists: map[string]string{"": "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n", "app.log": ""},
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.False(t, info.IsDir)
	assert.Equal(t, []string{"SIZE app.log", "PWD", "CWD app.log", "LIST app.log", "LIST"}, log.take())
}

// Without SIZE, a missing path is proven by a 550 for its own listing or, when that listing is
// empty, by a 550 for MDTM. A file with an empty listing answers MDTM, so the parent is listed.
func TestStorageAdapter_StatObject_NoSizeMissingPath(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		lists: map[string]string{
			"":        "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
			"app.log": "",
			"gone":    "",
		},
		sizes:  map[string]string{"app.log": "12"},
		noSize: true,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	_, err := adapter.StatObject(t.Context(), "missing")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Equal(t, []string{"SIZE missing", "PWD", "CWD missing", "LIST missing"}, log.take())

	_, err = adapter.StatObject(t.Context(), "gone")

	require.ErrorIs(t, err, errObjectNotFound)
	assert.Equal(t, []string{"SIZE gone", "PWD", "CWD gone", "LIST gone", "MDTM gone"}, log.take())

	info, err := adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.Equal(t, int64(12), info.Size)
	assert.Equal(t, []string{"SIZE app.log", "PWD", "CWD app.log", "LIST app.log", "MDTM app.log", "LIST"}, log.take())
}

// BenchmarkStatObject measures Stat of a folder and of a missing path inside a directory of 10k
// files, on servers without MLST: one that refuses SIZE for a folder, as vsftpd does, one that
// answers it, and one without SIZE. The listing of a missing path is empty, as on vsftpd.
func BenchmarkStatObject(b *testing.B) {
	const files = 10000

	var big strings.Builder

	big.WriteString("drwxr-xr-x   2 u g 4096 Jan  2  2024 folder\r\n")

	for i := range files {
		fmt.Fprintf(&big, "-rw-r--r--   1 u g   12 Jan  2  2024 file-%05d.txt\r\n", i)
	}

	lists := map[string]string{"big": big.String(), "big/missing": ""}
	dirs := []string{"big/folder"}

	servers := []struct {
		name string
		spec fakeFTPSpec
	}{
		{"SizeRefusedForFolders", fakeFTPSpec{lists: lists, dirs: dirs, sizes: map[string]string{}}},
		{"SizeAnsweredForFolders", fakeFTPSpec{lists: lists, dirs: dirs,
			sizes: map[string]string{".": "4096", "big/folder": "4096"}}},
		{"NoSize", fakeFTPSpec{lists: lists, dirs: dirs, sizes: map[string]string{}, noSize: true}},
	}

	for _, server := range servers {
		port, _ := startFakeFTP(b, server.spec)

		for _, name := range []string{"folder", "missing"} {
			b.Run(server.name+"/"+name, func(b *testing.B) {
				adapter := &storageAdapter{cfg: getTestConfig(port)}
				require.NoError(b, adapter.Connect(b.Context()))

				b.ReportAllocs()

				for b.Loop() {
					_, err := adapter.StatObject(b.Context(), "big/"+name)
					if (err == nil) != (name == "folder") {
						b.Fatalf("Stat of %s: %v", name, err)
					}
				}
			})
		}
	}
}

// When the way back from a folder fails, the connection no longer is where later calls expect, so
// it is replaced by a new one at once. The call that failed returns the restore error, which is
// not a "not found", and the next call works.
func TestStorageAdapter_StatObject_FailedReturnReplacesConnection(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		sizes:        map[string]string{"app.log": "12"},
		dirs:         []string{"logs"},
		refuseReturn: true,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	old, err := adapter.serverConn()
	require.NoError(t, err)

	info, err := adapter.StatObject(t.Context(), "logs")

	require.ErrorIs(t, err, errFailedToRestoreDir)
	require.NotErrorIs(t, err, errObjectNotFound)
	require.NotErrorIs(t, err, os.ErrNotExist)
	assert.Nil(t, info)
	assert.Equal(t, []string{"SIZE logs", "PWD", "CWD logs", "CWD /home", "CWD /home"}, log.take())

	fresh, err := adapter.serverConn()
	require.NoError(t, err)
	assert.NotSame(t, old, fresh)

	info, err = adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.Equal(t, int64(12), info.Size)
	// The new connection asks SIZE for directories again.
	assert.Equal(t, []string{"SIZE app.log", "SIZE .", "MDTM app.log"}, log.take())
}

// When the new connection cannot be dialed either, the next call dials again, and an adapter that
// was never connected still is not initialized.
func TestStorageAdapter_StatObject_FailedReturnRedialsOnNextCall(t *testing.T) {
	port, _ := startFakeFTP(t, fakeFTPSpec{
		sizes:        map[string]string{"app.log": "12"},
		dirs:         []string{"logs"},
		refuseReturn: true,
	})

	cfg := getTestConfig(port)
	adapter := &storageAdapter{cfg: cfg}
	require.NoError(t, adapter.Connect(t.Context()))

	cfg.Port = 1 // nothing listens there

	_, err := adapter.StatObject(t.Context(), "logs")

	require.ErrorIs(t, err, errFailedToRestoreDir)

	_, err = adapter.StatObject(t.Context(), "app.log")

	require.Error(t, err)
	require.NotErrorIs(t, err, errFTPClientNotInitialized)

	cfg.Port = port

	info, err := adapter.StatObject(t.Context(), "app.log")

	require.NoError(t, err)
	assert.Equal(t, int64(12), info.Size)

	never := &storageAdapter{cfg: getTestConfig(port)}
	_, err = never.StatObject(t.Context(), "app.log")

	require.ErrorIs(t, err, errFTPClientNotInitialized)
}

// The restore error is no "not found" through Mkdir and Stat of the file system either. Stat
// then lists the folder over the new connection and finds it.
func TestFileSystem_FailedReturnIsNotNotFound(t *testing.T) {
	port, _ := startFakeFTP(t, fakeFTPSpec{
		lists:        map[string]string{"logs/": "-rw-r--r--   1 u g   12 Jan  2 03:04 a.log\r\n"},
		sizes:        map[string]string{},
		dirs:         []string{"logs"},
		refuseReturn: true,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	fs := &fileSystem{CommonFileSystem: &file.CommonFileSystem{Provider: adapter, Location: "test", ProviderName: "FTP"}}

	err := fs.Mkdir("logs", os.ModePerm)

	require.ErrorIs(t, err, errFailedToRestoreDir)
	require.NotErrorIs(t, err, errObjectNotFound)
	require.NotErrorIs(t, err, os.ErrNotExist)
	require.NotErrorIs(t, err, file.ErrFileNotFound)

	_, err = fs.Stat("logs")

	require.NotErrorIs(t, err, os.ErrNotExist)
	require.NotErrorIs(t, err, file.ErrFileNotFound)
}

// PWD doubles a quote inside the directory name, and the way back must use the real name.
func TestStorageAdapter_StatObject_QuoteInWorkingDirectory(t *testing.T) {
	port, log := startFakeFTP(t, fakeFTPSpec{
		sizes: map[string]string{},
		dirs:  []string{"logs"},
		home:  `/a"b`,
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
	assert.Equal(t, []string{"SIZE logs", "PWD", "CWD logs", `CWD /a"b`, "MDTM logs"}, log.take())
}

// vsftpd hides a dot-directory from LIST and has no MLST, so MKD of an existing one is refused.
// CWD finds the directory, empty or not, so makeDir returns nil.
func TestStorageAdapter_MakeDir_ExistingHiddenDotDir(t *testing.T) {
	port, _ := startFakeFTP(t, fakeFTPSpec{
		lists: map[string]string{
			"":       "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
			".cache": "-rw-r--r--   1 u g    5 Jan  2 03:04 blob\r\n",
			".empty": "",
		},
		dirs: []string{".cache", ".empty"},
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	require.NoError(t, adapter.makeDir(t.Context(), ".cache"))
	require.NoError(t, adapter.makeDir(t.Context(), ".empty"))
	require.ErrorIs(t, adapter.makeDir(t.Context(), ".missing"), errFailedToMakeDir)
}

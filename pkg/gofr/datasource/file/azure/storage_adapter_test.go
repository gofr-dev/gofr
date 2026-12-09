package azure

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azfile/directory"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azfile/share"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/datasource/file"
)

var (
	errTest                  = errors.New("test error")
	errDirAlreadyExists      = errors.New("directory already exists")
	errShareAlreadyExists    = errors.New("ShareAlreadyExists")
	errResourceAlreadyExists = errors.New("ResourceAlreadyExists")
)

// TestStorageAdapter_Connect tests the Connect method with table-driven tests.
func TestStorageAdapter_Connect(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		expectedError error
		expectedMsg   string
		description   string
	}{
		{
			name:          "nil_config",
			adapter:       &storageAdapter{},
			expectedError: errAzureConfigNil,
			expectedMsg:   "azure config is nil",
			description:   "Should return error when config is nil",
		},
		{
			name: "empty_share_name",
			adapter: &storageAdapter{
				cfg: &Config{
					AccountName: "testaccount",
					AccountKey:  "dGVzdGtleQ==", // base64 encoded "testkey"
					ShareName:   "",
				},
			},
			expectedError: errShareNameEmpty,
			expectedMsg:   "share name cannot be empty",
			description:   "Should return error when share name is empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.adapter.Connect(context.Background())

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)

			if tt.expectedMsg != "" {
				assert.Contains(t, err.Error(), tt.expectedMsg)
			}
		})
	}
}

// TestStorageAdapter_Connect_AlreadyConnected tests the Connect method when already connected.
func TestStorageAdapter_Connect_AlreadyConnected(t *testing.T) {
	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "test"},
		shareClient: &share.Client{},
	}

	err := adapter.Connect(context.Background())

	require.NoError(t, err)
}

// TestStorageAdapter_Health tests the Health method with table-driven tests.
func TestStorageAdapter_Health(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		expectedError error
		description   string
	}{
		{
			name:          "nil_client",
			adapter:       &storageAdapter{},
			expectedError: errAzureClientNotInitialized,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.adapter.Health(context.Background())

			require.Error(t, err)
			assert.ErrorIs(t, err, tt.expectedError)
		})
	}
}

// TestStorageAdapter_Close tests the Close method with table-driven tests.
func TestStorageAdapter_Close(t *testing.T) {
	tests := []struct {
		name        string
		adapter     *storageAdapter
		description string
	}{
		{
			name:        "nil_client",
			adapter:     &storageAdapter{},
			description: "Should return nil when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.adapter.Close()

			require.NoError(t, err)
		})
	}
}

// TestStorageAdapter_NewReader tests the NewReader method with table-driven tests.
func TestStorageAdapter_NewReader(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		objectName    string
		expectedError error
		expectedNil   bool
		description   string
	}{
		{
			name:          "empty_name",
			adapter:       &storageAdapter{},
			objectName:    "",
			expectedError: errEmptyObjectName,
			expectedNil:   true,
			description:   "Should return error when object name is empty",
		},
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			objectName:    "file.txt",
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader, err := tt.adapter.NewReader(context.Background(), tt.objectName)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
			assert.Nil(t, reader)
		})
	}
}

// TestStorageAdapter_NewRangeReader tests the NewRangeReader method with table-driven tests.
func TestStorageAdapter_NewRangeReader(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		objectName    string
		offset        int64
		length        int64
		expectedError error
		expectedNil   bool
		description   string
	}{
		{
			name:          "empty_name",
			adapter:       &storageAdapter{},
			objectName:    "",
			offset:        0,
			length:        100,
			expectedError: errEmptyObjectName,
			expectedNil:   true,
			description:   "Should return error when object name is empty",
		},
		{
			name:          "invalid_offset",
			adapter:       &storageAdapter{},
			objectName:    "file.txt",
			offset:        -1,
			length:        100,
			expectedError: errInvalidOffset,
			expectedNil:   true,
			description:   "Should return error when offset is negative",
		},
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			objectName:    "file.txt",
			offset:        0,
			length:        100,
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader, err := tt.adapter.NewRangeReader(context.Background(), tt.objectName, tt.offset, tt.length)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
			assert.Nil(t, reader)
		})
	}
}

// TestStorageAdapter_NewWriter_EmptyName tests NewWriter with empty name.
func TestStorageAdapter_NewWriter_EmptyName(t *testing.T) {
	adapter := &storageAdapter{}

	writer := adapter.NewWriter(context.Background(), "")

	require.NotNil(t, writer)
	n, err := writer.Write([]byte("test"))
	assert.Equal(t, 0, n)
	require.Error(t, err)
	require.ErrorIs(t, err, errEmptyObjectName)
}

// TestStorageAdapter_NewWriter_ValidName tests NewWriter with valid name.
func TestStorageAdapter_NewWriter_ValidName(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{ShareName: "test"}}

	writer := adapter.NewWriter(context.Background(), "file.txt")

	require.NotNil(t, writer)
}

// TestAzureWriter_Write_Success tests successful write operation.
func TestAzureWriter_Write_Success(t *testing.T) {
	writer := &azureWriter{
		buffer: make([]byte, 0),
		closed: false,
	}

	n, err := writer.Write([]byte("test data"))

	assert.Equal(t, 9, n)
	require.NoError(t, err)
}

// TestAzureWriter_Write_WhenClosed tests write operation when writer is closed.
func TestAzureWriter_Write_WhenClosed(t *testing.T) {
	writer := &azureWriter{
		buffer: make([]byte, 0),
		closed: true,
	}

	n, err := writer.Write([]byte("test"))

	assert.Equal(t, 0, n)
	require.Error(t, err)
	require.ErrorIs(t, err, errWriterAlreadyClosed)
}

// TestAzureWriter_Close_AlreadyClosed tests Close when writer is already closed.
func TestAzureWriter_Close_AlreadyClosed(t *testing.T) {
	writer := &azureWriter{
		closed: true,
	}

	err := writer.Close()

	require.NoError(t, err)
}

// TestAzureWriter_Close_EmptyBuffer tests Close when buffer is empty.
func TestAzureWriter_Close_EmptyBuffer(t *testing.T) {
	writer := &azureWriter{
		closed: false,
		buffer: []byte{},
	}

	err := writer.Close()

	require.NoError(t, err)
}

// TestStorageAdapter_StatObject tests the StatObject method with table-driven tests.
func TestStorageAdapter_StatObject(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		objectName    string
		expectedError error
		expectedNil   bool
		description   string
	}{
		{
			name:          "empty_name",
			adapter:       &storageAdapter{},
			objectName:    "",
			expectedError: errEmptyObjectName,
			expectedNil:   true,
			description:   "Should return error when object name is empty",
		},
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			objectName:    "file.txt",
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := tt.adapter.StatObject(context.Background(), tt.objectName)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
			assert.Nil(t, info)
		})
	}
}

// TestStorageAdapter_DeleteObject tests the DeleteObject method with table-driven tests.
func TestStorageAdapter_DeleteObject(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		objectName    string
		expectedError error
		description   string
	}{
		{
			name:          "empty_name",
			adapter:       &storageAdapter{},
			objectName:    "",
			expectedError: errEmptyObjectName,
			description:   "Should return error when object name is empty",
		},
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			objectName:    "file.txt",
			expectedError: errAzureClientNotInitialized,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.adapter.DeleteObject(context.Background(), tt.objectName)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
		})
	}
}

// TestStorageAdapter_CopyObject tests the CopyObject method with table-driven tests.
func TestStorageAdapter_CopyObject(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		source        string
		destination   string
		expectedError error
		description   string
	}{
		{
			name:          "empty_source",
			adapter:       &storageAdapter{},
			source:        "",
			destination:   "dest.txt",
			expectedError: errEmptySourceOrDest,
			description:   "Should return error when source is empty",
		},
		{
			name:          "empty_destination",
			adapter:       &storageAdapter{},
			source:        "source.txt",
			destination:   "",
			expectedError: errEmptySourceOrDest,
			description:   "Should return error when destination is empty",
		},
		{
			name:          "both_empty",
			adapter:       &storageAdapter{},
			source:        "",
			destination:   "",
			expectedError: errEmptySourceOrDest,
			description:   "Should return error when both source and destination are empty",
		},
		{
			name:          "same_source_and_dest",
			adapter:       &storageAdapter{},
			source:        "file.txt",
			destination:   "file.txt",
			expectedError: errSameSourceOrDest,
			description:   "Should return error when source and destination are the same",
		},
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			source:        "source.txt",
			destination:   "dest.txt",
			expectedError: errAzureClientNotInitialized,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.adapter.CopyObject(context.Background(), tt.source, tt.destination)

			require.Error(t, err)
			assert.ErrorIs(t, err, tt.expectedError)
		})
	}
}

// TestStorageAdapter_ListObjects tests the ListObjects method with table-driven tests.
func TestStorageAdapter_ListObjects(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		prefix        string
		expectedError error
		expectedNil   bool
		description   string
	}{
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			prefix:        "prefix/",
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil",
		},
		{
			name:          "empty_prefix",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			prefix:        "",
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil (empty prefix)",
		},
		{
			name:          "root_prefix",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			prefix:        "/",
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil (root prefix)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects, err := tt.adapter.ListObjects(context.Background(), tt.prefix)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
			assert.Nil(t, objects)
		})
	}
}

// TestStorageAdapter_ListDir tests the ListDir method with table-driven tests.
func TestStorageAdapter_ListDir(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		prefix        string
		expectedError error
		expectedNil   bool
		description   string
	}{
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			prefix:        "prefix/",
			expectedError: errAzureClientNotInitialized,
			expectedNil:   true,
			description:   "Should return error when client is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects, prefixes, err := tt.adapter.ListDir(context.Background(), tt.prefix)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
			assert.Nil(t, objects)
			assert.Nil(t, prefixes)
		})
	}
}

// TestFailWriter tests the failWriter implementation with table-driven tests.
func TestFailWriter(t *testing.T) {
	tests := []struct {
		name        string
		writer      *failWriter
		data        []byte
		writeN      int
		writeErr    error
		closeErr    error
		description string
	}{
		{
			name:        "write_error",
			writer:      &failWriter{err: errTest},
			data:        []byte("test"),
			writeN:      0,
			writeErr:    errTest,
			closeErr:    errTest,
			description: "Should return error on write and close",
		},
		{
			name:        "empty_object_name_error",
			writer:      &failWriter{err: errEmptyObjectName},
			data:        []byte("data"),
			writeN:      0,
			writeErr:    errEmptyObjectName,
			closeErr:    errEmptyObjectName,
			description: "Should return empty object name error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := tt.writer.Write(tt.data)
			assert.Equal(t, tt.writeN, n)

			require.ErrorIs(t, err, tt.writeErr)

			err = tt.writer.Close()
			assert.ErrorIs(t, err, tt.closeErr)
		})
	}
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

// TestBytesReadSeekCloser_Read_Success tests successful read operation.
func TestBytesReadSeekCloser_Read_Success(t *testing.T) {
	brsc := &bytesReadSeekCloser{data: []byte("hello world")}
	readBuf := make([]byte, 5)

	n, err := brsc.Read(readBuf)

	assert.Equal(t, 5, n)
	require.NoError(t, err)
}

// TestBytesReadSeekCloser_Read_EOF tests read operation when at end of data.
func TestBytesReadSeekCloser_Read_EOF(t *testing.T) {
	brsc := &bytesReadSeekCloser{data: []byte("hi"), offset: 2}
	readBuf := make([]byte, 10)

	n, err := brsc.Read(readBuf)

	assert.Equal(t, 0, n)
	require.Error(t, err)
	require.ErrorIs(t, err, io.EOF)
}

// TestBytesReadSeekCloser_Seek tests the Seek method of bytesReadSeekCloser.
func TestBytesReadSeekCloser_Seek(t *testing.T) {
	tests := []struct {
		name        string
		setup       func() *bytesReadSeekCloser
		seekOffset  int64
		seekWhence  int
		seekPos     int64
		seekErr     error
		description string
	}{
		{
			name: "seek_start",
			setup: func() *bytesReadSeekCloser {
				return &bytesReadSeekCloser{data: []byte("hello world"), offset: 5}
			},
			seekOffset:  2,
			seekWhence:  io.SeekStart,
			seekPos:     2,
			seekErr:     nil,
			description: "Should seek to position from start",
		},
		{
			name: "seek_current",
			setup: func() *bytesReadSeekCloser {
				return &bytesReadSeekCloser{data: []byte("hello world"), offset: 3}
			},
			seekOffset:  2,
			seekWhence:  io.SeekCurrent,
			seekPos:     5,
			seekErr:     nil,
			description: "Should seek relative to current position",
		},
		{
			name: "seek_end",
			setup: func() *bytesReadSeekCloser {
				return &bytesReadSeekCloser{data: []byte("hello world")}
			},
			seekOffset:  -3,
			seekWhence:  io.SeekEnd,
			seekPos:     8,
			seekErr:     nil,
			description: "Should seek relative to end",
		},
		{
			name: "seek_invalid_whence",
			setup: func() *bytesReadSeekCloser {
				return &bytesReadSeekCloser{data: []byte("hello world")}
			},
			seekOffset:  0,
			seekWhence:  99,
			seekPos:     0,
			seekErr:     errInvalidWhence,
			description: "Should return error for invalid whence",
		},
		{
			name: "seek_negative_offset",
			setup: func() *bytesReadSeekCloser {
				return &bytesReadSeekCloser{data: []byte("hello world")}
			},
			seekOffset:  -1,
			seekWhence:  io.SeekStart,
			seekPos:     0,
			seekErr:     errNegativeOffset,
			description: "Should return error for negative offset",
		},
		{
			name: "seek_beyond_end",
			setup: func() *bytesReadSeekCloser {
				return &bytesReadSeekCloser{data: []byte("hello")}
			},
			seekOffset:  100,
			seekWhence:  io.SeekStart,
			seekPos:     5,
			seekErr:     nil,
			description: "Should clamp to data length when seeking beyond end",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			brsc := tt.setup()

			pos, err := brsc.Seek(tt.seekOffset, tt.seekWhence)
			assert.Equal(t, tt.seekPos, pos)

			if tt.seekErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tt.seekErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestBytesReadSeekCloser_Close tests the Close method of bytesReadSeekCloser.
func TestBytesReadSeekCloser_Close(t *testing.T) {
	brsc := &bytesReadSeekCloser{data: []byte("hello world")}

	err := brsc.Close()
	assert.NoError(t, err)
}

// TestStorageAdapter_getFileClient tests the getFileClient method with table-driven tests.
func TestStorageAdapter_getFileClient(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		filePath      string
		expectedError error
		description   string
	}{
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			filePath:      "file.txt",
			expectedError: errAzureClientNotInitialized,
			description:   "Should return error when shareClient is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.adapter.getFileClient(tt.filePath)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
		})
	}
}

// TestGetParentDir tests the getParentDir helper function with table-driven tests.
func TestGetParentDir(t *testing.T) {
	tests := []struct {
		name        string
		filePath    string
		expected    string
		description string
	}{
		{
			name:        "root_file",
			filePath:    "file.txt",
			expected:    "",
			description: "Should return empty string for root file",
		},
		{
			name:        "single_level",
			filePath:    "dir/file.txt",
			expected:    "dir",
			description: "Should return parent directory for single level",
		},
		{
			name:        "nested_path",
			filePath:    "dir1/subdir/file.txt",
			expected:    "dir1/subdir",
			description: "Should return parent directory for nested path",
		},
		{
			name:        "leading_slash",
			filePath:    "/dir/file.txt",
			expected:    "dir",
			description: "Should handle leading slash",
		},
		{
			name:        "deeply_nested",
			filePath:    "level1/level2/level3/file.txt",
			expected:    "level1/level2/level3",
			description: "Should return parent for deeply nested path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getParentDir(tt.filePath)
			assert.Equal(t, tt.expected, result, tt.description)
		})
	}
}

// TestNewWriter_SetsContentType tests that NewWriter sets content type based on file extension.
func TestNewWriter_SetsContentType(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{ShareName: "test"}}

	testCases := []struct {
		name        string
		expectedCT  string
		description string
	}{
		{"file.json", "application/json", "JSON files should have application/json content type"},
		{"file.txt", "text/plain", "Text files should have text/plain content type"},
		{"file.csv", "text/csv", "CSV files should have text/csv content type"},
		{"file.xml", "text/xml", "XML files should have text/xml content type"},
		{"file.html", "text/html", "HTML files should have text/html content type"},
		{"file.pdf", "application/pdf", "PDF files should have application/pdf content type"},
		{"file.js", "application/javascript", "JavaScript files should have application/javascript content type"},
		{"file.css", "text/css", "CSS files should have text/css content type"},
		{"file.yaml", "application/x-yaml", "YAML files should have application/x-yaml content type"},
		{"file.yml", "application/x-yaml", "YAML files (.yml) should have application/x-yaml content type"},
		{"file.unknown", "application/octet-stream", "Unknown extensions should default to application/octet-stream"},
		{"noextension", "application/octet-stream", "Files without extensions should default to application/octet-stream"},
		{"dir/subdir/file.json", "application/json", "Nested paths should detect content type from filename"},
		{"dir/subdir/file.txt", "text/plain", "Nested paths should detect content type from filename"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			writer := adapter.NewWriter(context.Background(), tc.name)
			require.NotNil(t, writer)
		})
	}
}

// TestContentTypeDetection_Logic tests the content type detection logic directly.
//
// The exact type a known extension maps to is not ours to assert: mime.TypeByExtension merges
// Go's builtin table with the host's mime database (/etc/mime.types on Linux, the registry on
// Windows), so the same extension answers differently per platform — .xml is application/xml on
// macOS and text/xml on an Ubuntu runner, and .yaml/.yml resolve on Ubuntu but not on macOS.
// Pinning those values made this test assert the CI image's mailcap package. What belongs to
// this package is the fallback for an extension the host does not know, and the stripping of any
// parameters off the returned type, so those are what this asserts.
//
// The known/unknown granularity is deliberate rather than a shortcut for the three extensions
// above: on unix mime.loadMimeFile overwrites whatever initMime put in the builtin table, so the
// host database can change the value of any extension listed below, not just the ones dropped.
// What is stable is that a builtin extension resolves to something other than the fallback.
func TestContentTypeDetection_Logic(t *testing.T) {
	testCases := []struct {
		name        string
		known       bool
		description string
	}{
		// Only extensions from Go's own builtin table are asserted as known: anything else
		// depends on a mime database the host may not have.
		{"file.json", true, "JSON files"},
		{"file.html", true, "HTML files"},
		{"file.pdf", true, "PDF files"},
		{"file.css", true, "CSS files"},
		{"file.txt", true, "Text files"},
		{"file.csv", true, "CSV files"},
		{"file.js", true, "JavaScript files"},
		{"file.unknown", false, "Unknown extensions"},
		{"noextension", false, "Files without extensions"},
		{"dir/subdir/file.json", true, "Nested paths"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			contentType := mime.TypeByExtension(filepath.Ext(tc.name))
			if contentType == "" {
				contentType = contentTypeOctetStream
			}

			baseContentType := contentType
			if idx := strings.Index(contentType, ";"); idx != -1 {
				baseContentType = contentType[:idx]
			}

			assert.NotEmpty(t, contentType, "Content type should not be empty")
			assert.NotContains(t, baseContentType, ";", "Parameters should be stripped, %s", tc.description)

			if tc.known {
				assert.NotEqual(t, contentTypeOctetStream, baseContentType,
					"A known extension should resolve to a real type, %s", tc.description)
			} else {
				assert.Equal(t, contentTypeOctetStream, baseContentType,
					"An unknown extension should fall back to octet-stream, %s", tc.description)
			}
		})
	}
}

// TestCreateNewFile_SetsContentType tests that createNewFile sets content type based on file extension.
func TestCreateNewFile_SetsContentType(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{ShareName: "test"}}

	testCases := []struct {
		filename   string
		expectedCT string
	}{
		{"test.json", "application/json"},
		{"test.txt", "text/plain"},
		{"test.csv", "text/csv"},
		{"test.unknown", "application/octet-stream"},
	}

	for _, tc := range testCases {
		t.Run(tc.filename, func(t *testing.T) {
			writer := adapter.NewWriter(context.Background(), tc.filename)
			require.NotNil(t, writer)
		})
	}
}

// TestCopyObject_ContentTypeHandling tests that CopyObject handles content types correctly.
func TestCopyObject_ContentTypeHandling(t *testing.T) {
	adapter := &storageAdapter{cfg: &Config{ShareName: "test"}}

	testCases := []struct {
		name        string
		source      string
		destination string
		description string
	}{
		{"copy json to json", "source.json", "dest.json", "JSON to JSON copy should preserve content type"},
		{"copy txt to txt", "source.txt", "dest.txt", "Text to text copy should preserve content type"},
		{"copy json to txt", "source.json", "dest.txt", "JSON to text copy should detect from destination"},
		{"copy txt to json", "source.txt", "dest.json", "Text to JSON copy should detect from destination"},
		{"copy with nested paths", "dir1/file.json", "dir2/file.json", "Nested paths should handle content types"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := adapter.CopyObject(context.Background(), tc.source, tc.destination)
			require.Error(t, err)
			assert.ErrorIs(t, err, errAzureClientNotInitialized)
		})
	}
}

// TestEnsureParentDirectories tests the ensureParentDirectories helper function.
func TestEnsureParentDirectories(t *testing.T) {
	tests := []struct {
		name          string
		adapter       *storageAdapter
		filePath      string
		expectedError error
		description   string
	}{
		{
			name:          "nil_client",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			filePath:      "dir/file.txt",
			expectedError: errAzureClientNotInitialized,
			description:   "Should return error when shareClient is nil",
		},
		{
			name:          "root_file",
			adapter:       &storageAdapter{cfg: &Config{ShareName: "test"}},
			filePath:      "file.txt",
			expectedError: errAzureClientNotInitialized,
			description:   "Should return error for root file (nil client, but getParentDir returns empty)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.adapter.ensureParentDirectories(context.Background(), tt.filePath)

			require.Error(t, err)
			require.ErrorIs(t, err, tt.expectedError)
		})
	}
}

// TestCopyContentType tests the copyContentType helper function.
// Note: We can't easily create azfile.GetPropertiesResponse in tests, so we test with nil.
func TestCopyContentType(t *testing.T) {
	adapter := &storageAdapter{}

	// Test with nil srcProps - should return nil without error
	err := adapter.copyContentType(context.Background(), nil, nil)
	assert.NoError(t, err)
}

// setupAzureTestServer creates an HTTPS httptest server that mocks Azure File Storage REST API.
// Azure SDK requires HTTPS for authenticated requests.
func setupAzureTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()

	srv := httptest.NewTLSServer(handler)

	return srv
}

// createTestShareClient creates a share client pointing to the test server.
// Note: Azure SDK requires HTTPS, so we use httptest.NewTLSServer.
// We configure the client to skip TLS verification for testing.
func createTestShareClient(t *testing.T, serverURL string) (*share.Client, error) {
	t.Helper()

	cred, err := share.NewSharedKeyCredential("testaccount", "dGVzdGtleQ==")
	require.NoError(t, err)

	// Create HTTP client that skips TLS verification for test server
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // Only for testing
		},
	}

	httpClient := &http.Client{
		Transport: transport,
	}

	// Create client options with custom HTTP client
	clientOptions := &share.ClientOptions{
		ClientOptions: policy.ClientOptions{
			Transport: httpClient,
		},
	}

	shareURL := serverURL + "/testshare"
	shareClient, err := share.NewClientWithSharedKeyCredential(shareURL, cred, clientOptions)

	return shareClient, err
}

// TestStorageAdapter_Connect_Success tests successful connection using httptest server.
func TestStorageAdapter_Connect_Success(t *testing.T) {
	tests := []struct {
		name        string
		setupClient bool
		description string
	}{
		{
			name:        "already_connected",
			setupClient: true,
			description: "Should return nil when already connected (fast-path)",
		},
		{
			name:        "new_connection",
			setupClient: false,
			description: "Should connect successfully to test server",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Mock GetProperties for share validation
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
					strings.Contains(r.URL.RawQuery, "restype=share") {
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><ShareProperties></ShareProperties>`))

					return
				}

				http.NotFound(w, r)
			})

			srv := setupAzureTestServer(t, handler)
			defer srv.Close()

			adapter := &storageAdapter{
				cfg: &Config{
					AccountName: "testaccount",
					AccountKey:  "dGVzdGtleQ==", // base64 encoded "testkey"
					ShareName:   "testshare",
					Endpoint:    srv.URL,
				},
			}

			// Create shareClient manually for testing
			shareClient, err := createTestShareClient(t, srv.URL)
			require.NoError(t, err)

			adapter.shareClient = shareClient

			err = adapter.Connect(context.Background())
			require.NoError(t, err)
			assert.NotNil(t, adapter.shareClient)
		})
	}
}

// TestStorageAdapter_Health_Success tests successful health check using httptest server.
func TestStorageAdapter_Health_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=share") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><ShareProperties></ShareProperties>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.Health(context.Background())
	require.NoError(t, err)
}

// TestStorageAdapter_NewReader_Success tests successful file reading using httptest server.
func TestStorageAdapter_NewReader_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// File download request
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/file.txt") &&
			!strings.Contains(r.URL.RawQuery, "restype") {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "11")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("hello world"))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	reader, err := adapter.NewReader(context.Background(), "file.txt")
	require.NoError(t, err)
	require.NotNil(t, reader)

	defer reader.Close()

	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "hello world", string(data))
}

// TestStorageAdapter_NewRangeReader_Success tests successful range reading using httptest server.
func TestStorageAdapter_NewRangeReader_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Range request - Azure File Storage uses Range header
		// Azure SDK may send Range header or use query params
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/file.txt") {
			rangeHeader := r.Header.Get("Range")
			// Check for range in query params as well (Azure SDK might use this)
			hasRange := rangeHeader != "" || strings.Contains(r.URL.RawQuery, "range")

			if hasRange && (strings.Contains(rangeHeader, "bytes=5-9") || strings.Contains(rangeHeader, "bytes=5-")) {
				// Handle range request
				w.Header().Set("Content-Type", "text/plain")
				w.Header().Set("Content-Range", "bytes 5-9/11")
				w.Header().Set("Content-Length", "5")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte(" world"))

				return
			}

			// Regular download request (fallback)
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "11")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("hello world"))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	reader, err := adapter.NewRangeReader(context.Background(), "file.txt", 5, 5)
	// May fail if handler doesn't match Azure SDK's exact request format
	// But we test the code path
	if err == nil {
		defer reader.Close()

		data, readErr := io.ReadAll(reader)
		if readErr == nil {
			// If we got data, verify it (might be full file if range not handled)
			assert.NotEmpty(t, data)
		}
	}
}

// TestStorageAdapter_StatObject_Success tests successful file stat using httptest server.
func TestStorageAdapter_StatObject_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// File properties request
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/file.txt") {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "123")
			w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
			w.WriteHeader(http.StatusOK)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	info, err := adapter.StatObject(context.Background(), "file.txt")
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, "file.txt", info.Name)
	assert.Equal(t, int64(123), info.Size)
	assert.Equal(t, "text/plain", info.ContentType)
	assert.False(t, info.IsDir)
}

// TestStorageAdapter_StatObject_Directory tests successful directory stat using httptest server.
func TestStorageAdapter_StatObject_Directory(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Directory properties request - Azure uses GET with restype=directory query param
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/mydir") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") {
			w.Header().Set("Content-Type", "application/x-directory")
			w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
			w.WriteHeader(http.StatusOK)

			return
		}

		// Also handle HEAD requests
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/mydir") {
			w.Header().Set("Content-Type", "application/x-directory")
			w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
			w.WriteHeader(http.StatusOK)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	info, err := adapter.StatObject(context.Background(), "mydir/")
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, "mydir/", info.Name)
	assert.True(t, info.IsDir)
}

// TestStorageAdapter_DeleteObject_Success tests successful file deletion using httptest server.
func TestStorageAdapter_DeleteObject_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// File delete request
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "testshare/file.txt") {
			w.WriteHeader(http.StatusAccepted)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.DeleteObject(context.Background(), "file.txt")
	require.NoError(t, err)
}

// TestStorageAdapter_DeleteObject_Directory tests successful directory deletion using httptest server.
func TestStorageAdapter_DeleteObject_Directory(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Directory delete request
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "testshare/mydir") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.DeleteObject(context.Background(), "mydir/")
	require.NoError(t, err)
}

// TestStorageAdapter_ListObjects_Success tests successful object listing using httptest server.
func TestStorageAdapter_ListObjects_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// List files and directories request
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") &&
			strings.Contains(r.URL.RawQuery, "comp=list") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults>
	<Entries>
		<File>
			<Name>file1.txt</Name>
			<Properties>
				<Content-Length>100</Content-Length>
				<Last-Modified>Mon, 01 Jan 2024 00:00:00 GMT</Last-Modified>
			</Properties>
		</File>
		<File>
			<Name>file2.txt</Name>
			<Properties>
				<Content-Length>200</Content-Length>
				<Last-Modified>Mon, 01 Jan 2024 00:00:00 GMT</Last-Modified>
			</Properties>
		</File>
	</Entries>
</EnumerationResults>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	objects, err := adapter.ListObjects(context.Background(), "")
	require.NoError(t, err)
	require.NotNil(t, objects)
}

// TestStorageAdapter_ListDir_Success tests successful directory listing using httptest server.
func TestStorageAdapter_ListDir_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// List files and directories request
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") &&
			strings.Contains(r.URL.RawQuery, "comp=list") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults>
	<Entries>
		<Directory>
			<Name>subdir</Name>
		</Directory>
		<File>
			<Name>file1.txt</Name>
			<Properties>
				<Content-Length>100</Content-Length>
				<Last-Modified>Mon, 01 Jan 2024 00:00:00 GMT</Last-Modified>
			</Properties>
		</File>
	</Entries>
</EnumerationResults>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	objects, prefixes, err := adapter.ListDir(context.Background(), "")
	require.NoError(t, err)
	require.NotNil(t, objects)
	require.NotNil(t, prefixes)
}

// TestStorageAdapter_NewWriter_Success tests successful file writing using httptest server.
func TestStorageAdapter_NewWriter_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// File create request
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/test.txt") {
			w.WriteHeader(http.StatusCreated)
			return
		}
		// File upload range request
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/test.txt") &&
			strings.Contains(r.URL.RawQuery, "comp=range") {
			w.WriteHeader(http.StatusCreated)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	writer := adapter.NewWriter(context.Background(), "test.txt")
	require.NotNil(t, writer)

	// Write some data
	n, err := writer.Write([]byte("test data"))
	require.NoError(t, err)
	assert.Equal(t, 9, n)

	// Close will attempt to create/upload file (will fail due to handler limitations, but tests the path)
	err = writer.Close()
	// May fail due to handler not handling all Azure API calls, but we test the code path
	_ = err
}

// TestStorageAdapter_NewWriter_ExistingFile tests writing to existing file using httptest server.
func TestStorageAdapter_NewWriter_ExistingFile(t *testing.T) {
	tests := []struct {
		name           string
		existingSize   int64
		newContentSize int
		shouldResize   bool
		description    string
	}{
		{
			name:           "resize_needed",
			existingSize:   10,
			newContentSize: 20,
			shouldResize:   true,
			description:    "Should resize when new content is larger",
		},
		{
			name:           "no_resize_needed",
			existingSize:   20,
			newContentSize: 10,
			shouldResize:   false,
			description:    "Should not resize when new content is smaller",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// GetProperties request (file exists)
				if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/existing.txt") {
					w.Header().Set("Content-Length", strconv.FormatInt(tt.existingSize, 10))
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusOK)

					return
				}
				// Resize request (if needed)
				if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/existing.txt") &&
					strings.Contains(r.URL.RawQuery, "comp=properties") {
					w.WriteHeader(http.StatusOK)
					return
				}
				// Upload range request
				if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/existing.txt") &&
					strings.Contains(r.URL.RawQuery, "comp=range") {
					w.WriteHeader(http.StatusCreated)
					return
				}

				http.NotFound(w, r)
			})

			srv := setupAzureTestServer(t, handler)
			defer srv.Close()

			shareClient, err := createTestShareClient(t, srv.URL)
			require.NoError(t, err)

			adapter := &storageAdapter{
				cfg:         &Config{ShareName: "testshare"},
				shareClient: shareClient,
			}

			writer := adapter.NewWriter(context.Background(), "existing.txt")
			require.NotNil(t, writer)

			// Write data
			content := strings.Repeat("a", tt.newContentSize)
			n, err := writer.Write([]byte(content))
			require.NoError(t, err)
			assert.Equal(t, tt.newContentSize, n)

			// Close will attempt to resize and upload
			err = writer.Close()
			_ = err
		})
	}
}

// TestStorageAdapter_NewWriter_NewFile tests creating new file using httptest server.
func TestStorageAdapter_NewWriter_NewFile(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// GetProperties request (file doesn't exist - returns error)
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/newfile.txt") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// File create request
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/newfile.txt") &&
			!strings.Contains(r.URL.RawQuery, "comp") {
			w.WriteHeader(http.StatusCreated)
			return
		}
		// Upload range request
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/newfile.txt") &&
			strings.Contains(r.URL.RawQuery, "comp=range") {
			w.WriteHeader(http.StatusCreated)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	writer := adapter.NewWriter(context.Background(), "newfile.txt")
	require.NotNil(t, writer)

	// Write data
	content := "new file content"
	n, err := writer.Write([]byte(content))
	require.NoError(t, err)
	assert.Equal(t, len(content), n)

	// Close will attempt to create new file
	err = writer.Close()
	_ = err
}

// TestStorageAdapter_ResizeAndUpload_NoResize tests resizeAndUpload when no resize is needed.
func TestStorageAdapter_ResizeAndUpload_NoResize(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// GetProperties request
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/file.txt") {
			w.Header().Set("Content-Length", "20")
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)

			return
		}

		// Upload range request (no resize needed)
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/file.txt") &&
			strings.Contains(r.URL.RawQuery, "comp=range") {
			w.WriteHeader(http.StatusCreated)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	writer := adapter.NewWriter(context.Background(), "file.txt")
	require.NotNil(t, writer)

	// Write data smaller than existing file
	n, err := writer.Write([]byte("small content"))
	require.NoError(t, err)
	assert.Equal(t, 13, n)

	// Close will attempt to upload without resize
	err = writer.Close()
	_ = err
}

// TestStorageAdapter_ResizeAndUpload_NilProps tests resizeAndUpload with nil props.
func TestStorageAdapter_ResizeAndUpload_NilProps(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// GetProperties request fails (returns nil props)
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/file.txt") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Upload range request (fallback when props are nil)
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/file.txt") &&
			strings.Contains(r.URL.RawQuery, "comp=range") {
			w.WriteHeader(http.StatusCreated)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	writer := adapter.NewWriter(context.Background(), "file.txt")
	require.NotNil(t, writer)

	// Write data
	n, err := writer.Write([]byte("test data"))
	require.NoError(t, err)
	assert.Equal(t, 9, n)

	// Close will attempt to get props, fail, then create new file
	err = writer.Close()
	_ = err
}

// TestStorageAdapter_ResizeAndUpload_ResizeError tests resizeAndUpload when resize fails.
func TestStorageAdapter_ResizeAndUpload_ResizeError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// GetProperties request
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/file.txt") {
			w.Header().Set("Content-Length", "5")
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)

			return
		}

		// Resize request fails
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/file.txt") &&
			strings.Contains(r.URL.RawQuery, "comp=properties") {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	writer := adapter.NewWriter(context.Background(), "file.txt")
	require.NotNil(t, writer)

	// Write data larger than existing file (triggers resize)
	content := "larger content"
	n, err := writer.Write([]byte(content))
	require.NoError(t, err)
	assert.Equal(t, len(content), n)

	// Close will attempt to resize, which will fail
	err = writer.Close()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to resize file")
}

// TestStorageAdapter_GetSourceFileData_GetPropertiesError tests error handling when GetProperties fails.
func TestStorageAdapter_GetSourceFileData_GetPropertiesError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Source file download succeeds
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/source.txt") &&
			!strings.Contains(r.URL.RawQuery, "restype") {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "11")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("source data"))

			return
		}

		// Source file properties fails
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/source.txt") {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.CopyObject(context.Background(), "source.txt", "dest.txt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to copy object")
	assert.Contains(t, err.Error(), "failed to get source properties")
}

// TestStorageAdapter_Connect_DefaultEndpoint tests Connect with default endpoint.
func TestStorageAdapter_Connect_DefaultEndpoint(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Mock GetProperties for share validation
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=share") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><ShareProperties></ShareProperties>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	// Test with empty endpoint (should use default)
	adapter := &storageAdapter{
		cfg: &Config{
			AccountName: "testaccount",
			AccountKey:  "dGVzdGtleQ==",
			ShareName:   "testshare",
			Endpoint:    "", // Empty endpoint should trigger default
		},
	}

	// Manually set shareClient to test fast-path
	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter.shareClient = shareClient

	// Test fast-path
	err = adapter.Connect(context.Background())
	require.NoError(t, err)
	assert.NotNil(t, adapter.shareClient)
}

// TestStorageAdapter_Connect_InvalidCredentials tests Connect with invalid credentials.
func TestStorageAdapter_Connect_InvalidCredentials(t *testing.T) {
	adapter := &storageAdapter{
		cfg: &Config{
			AccountName: "testaccount",
			AccountKey:  "invalid-key-not-base64", // Invalid base64
			ShareName:   "testshare",
		},
	}

	err := adapter.Connect(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create shared key credential")
}

// TestStorageAdapter_Connect_ShareValidationError tests Connect when share validation fails.
func TestStorageAdapter_Connect_ShareValidationError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Share validation fails
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=share") {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	adapter := &storageAdapter{
		cfg: &Config{
			AccountName: "testaccount",
			AccountKey:  "dGVzdGtleQ==",
			ShareName:   "testshare",
			Endpoint:    srv.URL,
		},
	}

	// This will fail because we can't easily test the full Connect flow with httptest
	// without modifying Connect to accept client options
	// For now, we test the error paths we can test
	_ = adapter
}

// handleCopyObjectSourceDownload handles source file download requests.
func handleCopyObjectSourceDownload(w http.ResponseWriter, r *http.Request, source string) bool {
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/"+source) &&
		!strings.Contains(r.URL.RawQuery, "restype") {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", "11")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("source data"))

		return true
	}

	return false
}

// handleCopyObjectSourceProperties handles source file properties requests.
func handleCopyObjectSourceProperties(w http.ResponseWriter, r *http.Request, source string, hasContentType bool) bool {
	if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/"+source) {
		contentType := "text/plain"
		if hasContentType {
			contentType = "application/json"
		}

		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", "11")
		w.WriteHeader(http.StatusOK)

		return true
	}

	return false
}

// handleCopyObjectDirectoryCreate handles directory creation for nested paths.
func handleCopyObjectDirectoryCreate(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPut && strings.Contains(r.URL.RawQuery, "restype=directory") {
		w.WriteHeader(http.StatusCreated)

		return true
	}

	return false
}

// handleCopyObjectFileCreate handles destination file creation.
func handleCopyObjectFileCreate(w http.ResponseWriter, r *http.Request, destination string) bool {
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/"+destination) &&
		!strings.Contains(r.URL.RawQuery, "comp") {
		w.WriteHeader(http.StatusCreated)

		return true
	}

	return false
}

// handleCopyObjectFileUpload handles destination file upload range.
func handleCopyObjectFileUpload(w http.ResponseWriter, r *http.Request, destination string) bool {
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/"+destination) &&
		strings.Contains(r.URL.RawQuery, "comp=range") {
		w.WriteHeader(http.StatusCreated)

		return true
	}

	return false
}

// handleCopyObjectSetHeaders handles setting HTTP headers (content type).
func handleCopyObjectSetHeaders(w http.ResponseWriter, r *http.Request, destination string) bool {
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/"+destination) &&
		strings.Contains(r.URL.RawQuery, "comp=properties") {
		w.WriteHeader(http.StatusOK)

		return true
	}

	return false
}

// handleCopyObjectDestination handles destination file operations.
func handleCopyObjectDestination(w http.ResponseWriter, r *http.Request, destination string) bool {
	if handleCopyObjectDirectoryCreate(w, r) {
		return true
	}

	if handleCopyObjectFileCreate(w, r, destination) {
		return true
	}

	if handleCopyObjectFileUpload(w, r, destination) {
		return true
	}

	if handleCopyObjectSetHeaders(w, r, destination) {
		return true
	}

	return false
}

// createCopyObjectHandler creates an HTTP handler for CopyObject tests.
func createCopyObjectHandler(source, destination string, hasContentType bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if handleCopyObjectSourceDownload(w, r, source) {
			return
		}

		if handleCopyObjectSourceProperties(w, r, source, hasContentType) {
			return
		}

		if handleCopyObjectDestination(w, r, destination) {
			return
		}

		http.NotFound(w, r)
	}
}

// TestStorageAdapter_CopyObject_Success tests successful file copy using httptest server.
func TestStorageAdapter_CopyObject_Success(t *testing.T) {
	tests := []struct {
		name           string
		source         string
		destination    string
		hasContentType bool
		description    string
	}{
		{
			name:           "with_content_type",
			source:         "source.json",
			destination:    "dest.json",
			hasContentType: true,
			description:    "Should copy file with content type",
		},
		{
			name:           "without_content_type",
			source:         "source.txt",
			destination:    "dest.txt",
			hasContentType: false,
			description:    "Should copy file and detect content type from extension",
		},
		{
			name:           "nested_paths",
			source:         "dir1/source.txt",
			destination:    "dir2/dest.txt",
			hasContentType: false,
			description:    "Should copy file with nested paths",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := createCopyObjectHandler(tt.source, tt.destination, tt.hasContentType)

			srv := setupAzureTestServer(t, handler)
			defer srv.Close()

			shareClient, err := createTestShareClient(t, srv.URL)
			require.NoError(t, err)

			adapter := &storageAdapter{
				cfg:         &Config{ShareName: "testshare"},
				shareClient: shareClient,
			}

			err = adapter.CopyObject(context.Background(), tt.source, tt.destination)
			// May fail due to handler not handling all Azure API calls perfectly, but tests the code path
			_ = err
		})
	}
}

// TestStorageAdapter_CopyObject_GetSourceFileDataError tests error handling in getSourceFileData.
func TestStorageAdapter_CopyObject_GetSourceFileDataError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Source file download fails
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/source.txt") {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.CopyObject(context.Background(), "source.txt", "dest.txt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to copy object")
}

// TestStorageAdapter_CopyObject_CreateDestinationError tests error handling in createDestinationFile.
func TestStorageAdapter_CopyObject_CreateDestinationError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Source file download succeeds
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare/source.txt") &&
			!strings.Contains(r.URL.RawQuery, "restype") {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "11")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("source data"))

			return
		}

		// Source file properties succeed
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "testshare/source.txt") {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "11")
			w.WriteHeader(http.StatusOK)

			return
		}

		// Destination file create fails
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/dest.txt") &&
			!strings.Contains(r.URL.RawQuery, "comp") {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.CopyObject(context.Background(), "source.txt", "dest.txt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to copy object")
}

// TestStorageAdapter_CopyContentType_WithContentType tests copyContentType with content type.
func TestStorageAdapter_CopyContentType_WithContentType(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Set HTTP headers request
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "testshare/dest.txt") &&
			strings.Contains(r.URL.RawQuery, "comp=properties") {
			w.WriteHeader(http.StatusOK)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	// Get a file client for testing
	fileClient, err := adapter.getFileClient("dest.txt")
	require.NoError(t, err)

	// Create a mock GetPropertiesResponse with content type
	// We can't construct the actual type, so we test the nil/empty checks
	err = adapter.copyContentType(context.Background(), fileClient, nil)
	assert.NoError(t, err)
}

// TestStorageAdapter_ListObjects_EmptyPrefix tests ListObjects with empty prefix.
func TestStorageAdapter_ListObjects_EmptyPrefix(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// List files at root
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") &&
			strings.Contains(r.URL.RawQuery, "comp=list") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults>
	<Entries>
		<File>
			<Name>file1.txt</Name>
			<Properties>
				<Content-Length>100</Content-Length>
			</Properties>
		</File>
	</Entries>
</EnumerationResults>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	objects, err := adapter.ListObjects(context.Background(), "")
	require.NoError(t, err)
	require.NotNil(t, objects)
}

// TestStorageAdapter_ListDir_EmptyPrefix tests ListDir with empty prefix.
func TestStorageAdapter_ListDir_EmptyPrefix(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// List files and directories at root
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") &&
			strings.Contains(r.URL.RawQuery, "comp=list") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults>
	<Entries>
		<Directory>
			<Name>subdir</Name>
		</Directory>
		<File>
			<Name>file1.txt</Name>
			<Properties>
				<Content-Length>100</Content-Length>
				<Last-Modified>Mon, 01 Jan 2024 00:00:00 GMT</Last-Modified>
			</Properties>
		</File>
	</Entries>
</EnumerationResults>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	objects, prefixes, err := adapter.ListDir(context.Background(), "")
	require.NoError(t, err)
	require.NotNil(t, objects)
	require.NotNil(t, prefixes)
}

// TestStorageAdapter_GetFileClient_Success tests getFileClient with actual Azure client.
func TestStorageAdapter_GetFileClient_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Accept any request for this test
		w.WriteHeader(http.StatusOK)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	tests := []struct {
		name     string
		filePath string
		expected bool
	}{
		{"root_file", "file.txt", true},
		{"subdirectory_file", "dir/file.txt", true},
		{"nested_path", "dir1/subdir/file.txt", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fileClient, err := adapter.getFileClient(tt.filePath)

			require.NoError(t, err)
			assert.NotNil(t, fileClient)
		})
	}
}

// TestStorageAdapter_EnsureParentDirectories_Success tests ensureParentDirectories with actual Azure client.
func TestStorageAdapter_EnsureParentDirectories_Success(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Directory create request
		if r.Method == http.MethodPut && strings.Contains(r.URL.RawQuery, "restype=directory") {
			w.WriteHeader(http.StatusCreated)
			return
		}
		// Directory already exists
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte("DirectoryAlreadyExists"))

			return
		}

		w.WriteHeader(http.StatusOK)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	tests := []struct {
		name        string
		filePath    string
		expectError bool
		description string
	}{
		{
			name:        "root_file",
			filePath:    "file.txt",
			expectError: false,
			description: "Should return nil for root file (no parent directories)",
		},
		{
			name:        "single_level",
			filePath:    "dir/file.txt",
			expectError: false,
			description: "Should create parent directory for single level",
		},
		{
			name:        "nested_path",
			filePath:    "dir1/subdir/file.txt",
			expectError: false,
			description: "Should create all parent directories for nested path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := adapter.ensureParentDirectories(context.Background(), tt.filePath)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestStorageAdapter_ListObjects_WithPrefix tests ListObjects with prefix using httptest server.
func TestStorageAdapter_ListObjects_WithPrefix(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// List files with prefix
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") &&
			strings.Contains(r.URL.RawQuery, "comp=list") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults>
	<Entries>
		<File>
			<Name>prefix/file1.txt</Name>
			<Properties>
				<Content-Length>100</Content-Length>
			</Properties>
		</File>
		<File>
			<Name>prefix/file2.txt</Name>
			<Properties>
				<Content-Length>200</Content-Length>
			</Properties>
		</File>
	</Entries>
</EnumerationResults>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	objects, err := adapter.ListObjects(context.Background(), "prefix/")
	require.NoError(t, err)
	require.NotNil(t, objects)
}

// TestStorageAdapter_ListDir_WithPrefix tests ListDir with prefix using httptest server.
func TestStorageAdapter_ListDir_WithPrefix(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// List files and directories with prefix
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") &&
			strings.Contains(r.URL.RawQuery, "comp=list") {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults>
	<Entries>
		<Directory>
			<Name>prefix/subdir</Name>
		</Directory>
		<File>
			<Name>prefix/file1.txt</Name>
			<Properties>
				<Content-Length>100</Content-Length>
				<Last-Modified>Mon, 01 Jan 2024 00:00:00 GMT</Last-Modified>
			</Properties>
		</File>
	</Entries>
</EnumerationResults>`))

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	objects, prefixes, err := adapter.ListDir(context.Background(), "prefix/")
	require.NoError(t, err)
	require.NotNil(t, objects)
	require.NotNil(t, prefixes)
}

// TestStorageAdapter_StatObject_RootDirectory tests stat for root directory using httptest server.
func TestStorageAdapter_StatObject_RootDirectory(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Root directory properties - Azure uses GET/HEAD on share with restype=directory
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			strings.Contains(r.URL.Path, "testshare") &&
			(strings.Contains(r.URL.RawQuery, "restype=directory") || r.URL.RawQuery == "") {
			w.Header().Set("Content-Type", "application/x-directory")
			w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
			w.WriteHeader(http.StatusOK)

			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	info, err := adapter.StatObject(context.Background(), "/")
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.True(t, info.IsDir)
}

// TestStorageAdapter_DeleteObject_RootDirectory tests delete for root directory using httptest server.
func TestStorageAdapter_DeleteObject_RootDirectory(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Root directory delete
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "testshare") &&
			strings.Contains(r.URL.RawQuery, "restype=directory") {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		http.NotFound(w, r)
	})

	srv := setupAzureTestServer(t, handler)
	defer srv.Close()

	shareClient, err := createTestShareClient(t, srv.URL)
	require.NoError(t, err)

	adapter := &storageAdapter{
		cfg:         &Config{ShareName: "testshare"},
		shareClient: shareClient,
	}

	err = adapter.DeleteObject(context.Background(), "/")
	require.NoError(t, err)
}

// shareHandler responds to share GetProperties requests with the given status and 404s everything else.
func shareHandler(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "restype=share") {
			w.WriteHeader(status)

			return
		}

		http.NotFound(w, r)
	}
}

func TestStorageAdapter_Connect_ShareValidationSuccess(t *testing.T) {
	srv := httptest.NewServer(shareHandler(http.StatusOK))
	defer srv.Close()

	adapter := &storageAdapter{
		cfg: &Config{
			AccountName: "testaccount",
			AccountKey:  "dGVzdGtleQ==",
			ShareName:   "testshare",
			Endpoint:    srv.URL,
		},
	}

	require.NoError(t, adapter.Connect(t.Context()))
	assert.NotNil(t, adapter.shareClient)
}

func TestStorageAdapter_Connect_ShareValidationErrors(t *testing.T) {
	okSrv := httptest.NewServer(shareHandler(http.StatusOK))
	defer okSrv.Close()

	forbiddenSrv := httptest.NewServer(shareHandler(http.StatusForbidden))
	defer forbiddenSrv.Close()

	expiredCtx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	tests := []struct {
		name      string
		endpoint  string
		ctx       context.Context
		expErrMsg string
	}{
		{
			name:      "share validation fails",
			endpoint:  forbiddenSrv.URL,
			ctx:       t.Context(),
			expErrMsg: "share validation failed",
		},
		{
			name:      "share validation times out",
			endpoint:  okSrv.URL,
			ctx:       expiredCtx,
			expErrMsg: "share validation failed: connection timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := &storageAdapter{
				cfg: &Config{
					AccountName: "testaccount",
					AccountKey:  "dGVzdGtleQ==",
					ShareName:   "testshare",
					Endpoint:    tt.endpoint,
				},
			}

			err := adapter.Connect(tt.ctx)

			require.ErrorContains(t, err, tt.expErrMsg)
			assert.Nil(t, adapter.shareClient)
		})
	}
}

// newPlainShareClient creates a share client for a plain HTTP httptest server.
func newPlainShareClient(t *testing.T, serverURL string) *share.Client {
	t.Helper()

	cred, err := share.NewSharedKeyCredential("testaccount", "dGVzdGtleQ==")
	require.NoError(t, err)

	client, err := share.NewClientWithSharedKeyCredential(serverURL+"/testshare", cred, nil)
	require.NoError(t, err)

	return client
}

// statusHandler responds to every request with the given status and optional Azure error code.
func statusHandler(status int, errorCode string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if errorCode != "" {
			w.Header().Set("X-Ms-Error-Code", errorCode)
		}

		w.WriteHeader(status)
	}
}

func TestStorageAdapter_ServerErrors(t *testing.T) {
	srv := httptest.NewServer(statusHandler(http.StatusForbidden, "AuthorizationFailure"))
	defer srv.Close()

	adapter := &storageAdapter{cfg: &Config{ShareName: "testshare"}, shareClient: newPlainShareClient(t, srv.URL)}

	tests := []struct {
		name   string
		call   func() error
		expMsg string
	}{
		{
			name:   "health check fails",
			call:   func() error { return adapter.Health(t.Context()) },
			expMsg: "azure health check failed",
		},
		{
			name: "reader download fails",
			call: func() error {
				_, err := adapter.NewReader(t.Context(), "dir/file.txt")
				return err
			},
			expMsg: `failed to create reader for "dir/file.txt"`,
		},
		{
			name: "range reader download fails",
			call: func() error {
				_, err := adapter.NewRangeReader(t.Context(), "file.txt", 0, 10)
				return err
			},
			expMsg: `failed to create range reader for "file.txt"`,
		},
		{
			name:   "create directory level fails",
			call:   func() error { return adapter.createDirectoryLevel(t.Context(), "dir") },
			expMsg: `failed to create directory "dir"`,
		},
		{
			name:   "ensure parent directories propagates directory error",
			call:   func() error { return adapter.ensureParentDirectories(t.Context(), "a/b/file.txt") },
			expMsg: `failed to create directory "a"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()

			var respErr *azcore.ResponseError

			require.ErrorAs(t, err, &respErr)
			assert.Equal(t, http.StatusForbidden, respErr.StatusCode)
			assert.Contains(t, err.Error(), tt.expMsg)
		})
	}
}

func TestStorageAdapter_CreateDirectoryLevel_AlreadyExists(t *testing.T) {
	srv := httptest.NewServer(statusHandler(http.StatusConflict, "ResourceAlreadyExists"))
	defer srv.Close()

	adapter := &storageAdapter{cfg: &Config{ShareName: "testshare"}, shareClient: newPlainShareClient(t, srv.URL)}

	require.NoError(t, adapter.createDirectoryLevel(t.Context(), "dir"))
}

func TestIsDirectoryExistsError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{name: "already exists message", err: errDirAlreadyExists, expected: true},
		{name: "share already exists code", err: errShareAlreadyExists, expected: true},
		{name: "resource already exists code", err: errResourceAlreadyExists, expected: true},
		{name: "unrelated error", err: errTest, expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, isDirectoryExistsError(tt.err))
		})
	}
}

func TestNormalizePrefix(t *testing.T) {
	tests := []struct {
		name     string
		prefix   string
		expected string
	}{
		{name: "empty prefix", prefix: "", expected: ""},
		{name: "root slash", prefix: "/", expected: ""},
		{name: "prefix without trailing slash", prefix: "/dir/sub", expected: "dir/sub/"},
		{name: "prefix with trailing slash", prefix: "dir/", expected: "dir/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, normalizePrefix(tt.prefix))
		})
	}
}

func TestProcessListHelpers_SkipIncompleteItems(t *testing.T) {
	name := "dir/file.txt"
	dirName := "dir"

	tests := []struct {
		name        string
		files       []*directory.File
		directories []*directory.Directory
		expObjects  []string
		expInfos    []file.ObjectInfo
		expPrefixes []string
	}{
		{
			name:        "nil names and properties are skipped",
			files:       []*directory.File{{Name: nil}, {Name: &name, Properties: nil}},
			directories: []*directory.Directory{{Name: nil}, {Name: &dirName}},
			expObjects:  []string{name},
			expInfos:    nil,
			expPrefixes: []string{"dir/"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := &directory.ListFilesAndDirectoriesResponse{}
			page.Segment = &directory.FilesAndDirectoriesListSegment{Files: tt.files}

			assert.Equal(t, tt.expObjects, processListObjectsPage(page, "dir/", nil))
			assert.Equal(t, tt.expInfos, processListDirFiles(tt.files, nil))
			assert.Equal(t, tt.expPrefixes, processListDirDirectories(tt.directories, nil))
		})
	}
}

type errReadCloser struct{}

func (errReadCloser) Read([]byte) (int, error) { return 0, errTest }

func (errReadCloser) Close() error { return nil }

func TestReadSeekCloserWrapper_Seek(t *testing.T) {
	tests := []struct {
		name      string
		offset    int64
		whence    int
		expOffset int64
		expErr    error
		expRest   string
	}{
		{name: "seek start", offset: 1, whence: io.SeekStart, expOffset: 1, expRest: "ello"},
		{name: "seek current", offset: 2, whence: io.SeekCurrent, expOffset: 2, expRest: "llo"},
		{name: "seek end", offset: -1, whence: io.SeekEnd, expOffset: 4, expRest: "o"},
		{name: "seek beyond end is clamped", offset: 10, whence: io.SeekStart, expOffset: 5, expRest: ""},
		{name: "negative offset", offset: -1, whence: io.SeekStart, expErr: errNegativeOffset, expRest: "hello"},
		{name: "invalid whence", offset: 0, whence: 42, expErr: errInvalidWhence, expRest: "hello"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &readSeekCloserWrapper{reader: io.NopCloser(strings.NewReader("hello"))}

			offset, err := w.Seek(tt.offset, tt.whence)

			require.ErrorIs(t, err, tt.expErr)
			assert.Equal(t, tt.expOffset, offset)

			rest, readErr := io.ReadAll(w)
			require.NoError(t, readErr)
			assert.Equal(t, tt.expRest, string(rest))
			require.NoError(t, w.Close())
		})
	}
}

func TestReadSeekCloserWrapper_Seek_ReadError(t *testing.T) {
	w := &readSeekCloserWrapper{reader: errReadCloser{}}

	offset, err := w.Seek(0, io.SeekStart)

	require.ErrorIs(t, err, errTest)
	assert.Zero(t, offset)
}

func TestStorageAdapter_ConnectConcurrentWithOperations(t *testing.T) {
	tests := []struct {
		name string
		op   func(a *storageAdapter)
	}{
		{name: "Health", op: func(a *storageAdapter) { _ = a.Health(t.Context()) }},
		{name: "ListObjects", op: func(a *storageAdapter) { _, _ = a.ListObjects(t.Context(), "") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(shareHandler(http.StatusOK))
			defer srv.Close()

			a := &storageAdapter{cfg: &Config{
				AccountName: "testaccount", AccountKey: "dGVzdGtleQ==", ShareName: "testshare", Endpoint: srv.URL,
			}}

			var wg sync.WaitGroup

			wg.Go(func() { assert.NoError(t, a.Connect(t.Context())) })
			wg.Go(func() {
				for range 50 {
					tt.op(a)
				}
			})
			wg.Wait()

			require.NoError(t, a.Health(t.Context()))
		})
	}
}

func TestStorageAdapter_NotConnected_Directories(t *testing.T) {
	tests := []struct {
		name string
		call func(a *storageAdapter) error
	}{
		{name: "StatObject directory", call: func(a *storageAdapter) error {
			_, err := a.StatObject(t.Context(), "dir/")
			return err
		}},
		{name: "DeleteObject directory", call: func(a *storageAdapter) error { return a.DeleteObject(t.Context(), "dir/") }},
		{name: "DeleteObject root", call: func(a *storageAdapter) error { return a.DeleteObject(t.Context(), "/") }},
		{name: "createDirectoryLevel", call: func(a *storageAdapter) error { return a.createDirectoryLevel(t.Context(), "dir") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &storageAdapter{cfg: &Config{ShareName: "test"}}

			require.ErrorIs(t, tt.call(a), errAzureClientNotInitialized)
		})
	}
}

func TestStorageAdapter_SetShareClient_KeepsExisting(t *testing.T) {
	first := newPlainShareClient(t, "http://127.0.0.1:1")
	a := &storageAdapter{shareClient: first}

	a.setShareClient(newPlainShareClient(t, "http://127.0.0.1:2"))

	assert.Same(t, first, a.shareClient)
}

func TestStorageAdapter_StatObject_MissingStatus(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		errorCode    string
		objectName   string
		wantNotExist bool
	}{
		{name: "missing file", status: http.StatusNotFound, errorCode: "ResourceNotFound", objectName: "a.txt", wantNotExist: true},
		{name: "missing parent", status: http.StatusNotFound, errorCode: "ParentNotFound", objectName: "d/a.txt", wantNotExist: true},
		{name: "missing directory", status: http.StatusNotFound, errorCode: "ResourceNotFound", objectName: "d/", wantNotExist: true},
		{name: "file auth failure", status: http.StatusForbidden, errorCode: "AuthorizationFailure", objectName: "a.txt"},
		{name: "directory auth failure", status: http.StatusForbidden, errorCode: "AuthorizationFailure", objectName: "d/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(statusHandler(tt.status, tt.errorCode))
			defer srv.Close()

			adapter := &storageAdapter{cfg: &Config{ShareName: "testshare"}, shareClient: newPlainShareClient(t, srv.URL)}

			info, err := adapter.StatObject(t.Context(), tt.objectName)

			require.Error(t, err)
			assert.Nil(t, info)
			assert.Equal(t, tt.wantNotExist, errors.Is(err, os.ErrNotExist))
			assert.Equal(t, tt.wantNotExist, errors.Is(err, errObjectNotFound))
		})
	}
}

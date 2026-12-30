package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/api/googleapi"
)

var errTest = fmt.Errorf("test error")

// recordingMetrics records the status label of every app_file_stats observation.
type recordingMetrics struct {
	mu     sync.Mutex
	labels [][]string
}

func (*recordingMetrics) NewHistogram(string, string, ...float64) {}

func (m *recordingMetrics) RecordHistogram(_ context.Context, _ string, _ float64, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.labels = append(m.labels, labels)
}

func (m *recordingMetrics) statuses() []string {
	return m.values("status")
}

// values returns the value of the given label in every observation, in order.
func (m *recordingMetrics) values(label string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []string

	for _, l := range m.labels {
		for i := 0; i+1 < len(l); i += 2 {
			if l[i] == label {
				out = append(out, l[i+1])
			}
		}
	}

	return out
}

// setupCommonFS is a helper function to set up common test dependencies.
func setupCommonFS(t *testing.T) (*gomock.Controller, *MockStorageProvider, *CommonFileSystem) {
	t.Helper()

	ctrl := gomock.NewController(t)
	mockProvider := NewMockStorageProvider(ctrl)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)

	// Set up common expectations that all operations use
	mockLogger.EXPECT().
		Debug(gomock.Any()).
		AnyTimes()

	mockMetrics.EXPECT().
		RecordHistogram(gomock.Any(), AppFileStats, gomock.Any(), gomock.Any()).
		AnyTimes()

	fs := &CommonFileSystem{
		Provider: mockProvider,
		Location: "test-bucket",
		Logger:   mockLogger,
		Metrics:  mockMetrics,
	}

	return ctrl, mockProvider, fs
}

func TestCommonFileSystem_Mkdir(t *testing.T) {
	tests := []struct {
		name        string
		dirName     string
		writeErr    error
		closeErr    error
		expectError bool
		expectedErr error
	}{
		{
			name:        "successful directory creation",
			dirName:     "testdir",
			expectError: false,
		},
		{
			name:        "directory with trailing slash",
			dirName:     "testdir/",
			expectError: false,
		},
		{
			name:        "nested directory path",
			dirName:     "parent/child",
			expectError: false,
		},
		{
			name:        "empty directory name",
			dirName:     "",
			expectError: true,
			expectedErr: errEmptyDirectoryName,
		},
		{
			name:        "write error",
			dirName:     "testdir",
			writeErr:    errTest,
			expectError: true,
		},
		{
			name:        "close error",
			dirName:     "testdir",
			closeErr:    errTest,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			defer ctrl.Finish()

			if tt.dirName != "" {
				expectedName := tt.dirName
				if !strings.HasSuffix(expectedName, "/") {
					expectedName += "/"
				}

				// Mock StatObject to indicate directory doesn't exist
				mockProvider.EXPECT().
					StatObject(gomock.Any(), expectedName).
					Return(nil, errTest)

				mockWriter := NewMockWriteCloser(ctrl)

				mockProvider.EXPECT().
					NewWriter(gomock.Any(), expectedName).
					Return(mockWriter)

				mockWriter.EXPECT().
					Write([]byte("")).
					Return(0, tt.writeErr)

				if tt.closeErr != nil {
					mockWriter.EXPECT().Close().Return(tt.closeErr).AnyTimes()
				} else {
					mockWriter.EXPECT().Close().Return(nil).AnyTimes()
				}
			}

			err := fs.Mkdir(tt.dirName, os.ModePerm)

			if tt.expectError {
				require.Error(t, err)

				if tt.expectedErr != nil {
					assert.Equal(t, tt.expectedErr, err)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestCommonFileSystem_RemoveAll(t *testing.T) {
	tests := []struct {
		name        string
		dirPath     string
		objects     []string
		listErr     error
		deleteErr   error
		expectError bool
	}{
		{
			name:    "successful removal",
			dirPath: "testdir",
			objects: []string{
				"testdir/file1.txt",
				"testdir/file2.txt",
				"testdir/subdir/",
			},
			expectError: false,
		},
		{
			name:        "empty directory",
			dirPath:     "emptydir",
			objects:     []string{},
			expectError: false,
		},
		{
			name:        "list error",
			dirPath:     "testdir",
			listErr:     errTest,
			expectError: true,
		},
		{
			name:    "delete error",
			dirPath: "testdir",
			objects: []string{
				"testdir/file1.txt",
			},
			deleteErr:   errTest,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			defer ctrl.Finish()

			if tt.listErr != nil {
				mockProvider.EXPECT().
					ListObjects(gomock.Any(), tt.dirPath).
					Return(nil, tt.listErr)
			} else {
				mockProvider.EXPECT().
					ListObjects(gomock.Any(), tt.dirPath).
					Return(tt.objects, nil)

				if tt.deleteErr != nil {
					mockProvider.EXPECT().
						DeleteObject(gomock.Any(), tt.objects[0]).
						Return(tt.deleteErr)
				} else {
					for _, obj := range tt.objects {
						mockProvider.EXPECT().
							DeleteObject(gomock.Any(), obj).
							Return(nil)
					}
				}
			}

			err := fs.RemoveAll(tt.dirPath)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// Object stores list by plain string prefix, so listing "logs" also returns
// "logs.txt" and "logs-archive/...": RemoveAll must delete only the directory
// and what is under it (#4725).
func TestCommonFileSystem_RemoveAll_ScopedToDirectory(t *testing.T) {
	tests := []struct {
		name    string
		dirPath string
		listed  []string
		deleted []string
	}{
		{
			name:    "siblings sharing the prefix are kept",
			dirPath: "logs",
			listed: []string{
				"logs", "logs/", "logs/a.txt", "logs/sub/b.txt",
				"logs.txt", "logs-archive/2025.tar", "logs2/c.txt",
			},
			deleted: []string{"logs", "logs/", "logs/a.txt", "logs/sub/b.txt"},
		},
		{
			name:    "trailing slash on the directory",
			dirPath: "logs/",
			listed:  []string{"logs/", "logs/a.txt", "logs.txt"},
			deleted: []string{"logs/", "logs/a.txt"},
		},
		{
			name:    "leading ./ on the directory, listed without it",
			dirPath: "./logs",
			listed:  []string{"logs/a.txt", "logs.txt"},
			deleted: []string{"logs/a.txt"},
		},
		{
			name:    "repeated trailing slash, listed with one",
			dirPath: "logs//",
			listed:  []string{"logs/a.txt", "logs.txt"},
			deleted: []string{"logs/a.txt"},
		},
		{
			name:    "root has no boundary and deletes everything listed",
			dirPath: "",
			listed:  []string{"a.txt", "dir/b.txt"},
			deleted: []string{"a.txt", "dir/b.txt"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			defer ctrl.Finish()

			mockProvider.EXPECT().ListObjects(gomock.Any(), tt.dirPath).Return(tt.listed, nil)

			for _, obj := range tt.deleted {
				mockProvider.EXPECT().DeleteObject(gomock.Any(), obj).Return(nil)
			}

			require.NoError(t, fs.RemoveAll(tt.dirPath))
		})
	}
}

func TestCommonFileSystem_ReadDir(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name          string
		dir           string
		objects       []ObjectInfo
		prefixes      []string
		listErr       error
		expectedCount int
		expectError   bool
	}{
		{
			name: "successful read with files and directories",
			dir:  "testdir",
			objects: []ObjectInfo{
				{Name: "testdir/file1.txt", Size: 100, LastModified: now, IsDir: false},
				{Name: "testdir/file2.pdf", Size: 200, LastModified: now, IsDir: false},
			},
			prefixes: []string{
				"testdir/subdir1/",
				"testdir/subdir2/",
			},
			expectedCount: 4,
			expectError:   false,
		},
		{
			name:          "empty directory",
			dir:           "emptydir",
			objects:       []ObjectInfo{},
			prefixes:      []string{},
			expectedCount: 0,
			expectError:   false,
		},
		{
			name: "directory with marker objects (should be skipped)",
			dir:  "testdir",
			objects: []ObjectInfo{
				{Name: "testdir/", Size: 0, IsDir: true},
				{Name: "testdir/file.txt", Size: 100, LastModified: now, IsDir: false},
			},
			prefixes:      []string{},
			expectedCount: 1,
			expectError:   false,
		},
		{
			name:        "list error",
			dir:         "testdir",
			listErr:     errTest,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			defer ctrl.Finish()

			if tt.listErr != nil {
				mockProvider.EXPECT().
					ListDir(gomock.Any(), tt.dir).
					Return(nil, nil, tt.listErr)
			} else {
				mockProvider.EXPECT().
					ListDir(gomock.Any(), tt.dir).
					Return(tt.objects, tt.prefixes, nil)
			}

			fileInfos, err := fs.ReadDir(tt.dir)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Len(t, fileInfos, tt.expectedCount)
			}
		})
	}
}

func TestCommonFileSystem_Stat(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name        string
		fileName    string
		statInfo    *ObjectInfo
		statErr     error
		listObjects []ObjectInfo
		listDirs    []string
		listErr     error
		expectError bool
		expectedDir bool
		wantStatus  string
	}{
		{
			name:       "successful stat for file",
			fileName:   "file.txt",
			statInfo:   &ObjectInfo{Name: "file.txt", Size: 100, ContentType: "text/plain", LastModified: now},
			wantStatus: StatusSuccess,
		},
		{
			name:     "file not found, but directory exists",
			fileName: "testdir",
			statErr:  errTest,
			listObjects: []ObjectInfo{
				{Name: "testdir/file.txt", Size: 100, LastModified: now, IsDir: false},
			},
			expectedDir: true,
			wantStatus:  StatusSuccess,
		},
		{
			name:        "prefix holding only subfolders is a directory",
			fileName:    "parent",
			statErr:     fmt.Errorf("head parent: %w", os.ErrNotExist),
			listDirs:    []string{"parent/child/"},
			expectError: false,
			expectedDir: true,
			wantStatus:  StatusSuccess,
		},
		{
			name:        "file not found, directory also not found",
			fileName:    "nonexistent",
			statErr:     errTest,
			listObjects: []ObjectInfo{},
			expectError: true,
			wantStatus:  StatusError,
		},
		{
			name:        "missing object and empty prefix is recorded as not found",
			fileName:    "missing",
			statErr:     fmt.Errorf("head missing: %w", os.ErrNotExist),
			expectError: true,
			wantStatus:  statusNotFound,
		},
		{
			name:        "missing name whose listing reports not exist is recorded as not found",
			fileName:    "gone",
			statErr:     fmt.Errorf("head gone: %w", os.ErrNotExist),
			listErr:     fmt.Errorf("list gone/: %w", os.ErrNotExist),
			expectError: true,
			wantStatus:  statusNotFound,
		},
		{
			name:        "stat error and list error",
			fileName:    "testfile",
			statErr:     errTest,
			listErr:     errTest,
			expectError: true,
			wantStatus:  StatusError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			defer ctrl.Finish()

			metrics := &recordingMetrics{}
			fs.Metrics = metrics

			expectStatLookup(mockProvider, tt.fileName, tt.statInfo, tt.statErr, tt.listObjects, tt.listDirs, tt.listErr)

			fileInfo, err := fs.Stat(tt.fileName)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, fileInfo)
				assert.Equal(t, tt.expectedDir, fileInfo.IsDir())
			}

			assert.Equal(t, []string{tt.wantStatus}, metrics.statuses())
		})
	}
}

// A prefix holding only subfolders has no object to take a modification time from, so Stat
// reports the zero time for it (intended).
func TestCommonFileSystem_Stat_SubfoldersOnlyHasZeroModTime(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	expectStatLookup(mockProvider, "parent", nil, os.ErrNotExist, nil, []string{"parent/child/"}, nil)

	info, err := fs.Stat("parent")

	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.True(t, info.ModTime().IsZero())
}

// expectStatLookup sets the provider calls Stat makes: StatObject, then ListDir on the
// name's prefix when StatObject fails.
func expectStatLookup(mockProvider *MockStorageProvider, name string, info *ObjectInfo, statErr error,
	objects []ObjectInfo, dirs []string, listErr error) {
	mockProvider.EXPECT().StatObject(gomock.Any(), name).Return(info, statErr)

	if statErr == nil {
		return
	}

	prefix := name
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	mockProvider.EXPECT().ListDir(gomock.Any(), prefix).Return(objects, dirs, listErr)
}

func TestCommonFileSystem_ChDir(t *testing.T) {
	ctrl, _, fs := setupCommonFS(t)
	defer ctrl.Finish()

	err := fs.ChDir("some/dir")

	require.Error(t, err)
	assert.Equal(t, errChDirNotSupported, err)
}

func TestCommonFileSystem_Getwd(t *testing.T) {
	tests := []struct {
		name         string
		location     string
		expectedPath string
	}{
		{
			name:         "bucket name",
			location:     "my-bucket",
			expectedPath: "my-bucket",
		},
		{
			name:         "FTP connection",
			location:     "ftp://host",
			expectedPath: "ftp://host",
		},
		{
			name:         "empty location",
			location:     "",
			expectedPath: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockProvider := NewMockStorageProvider(ctrl)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			// Set up observability expectations
			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockMetrics.EXPECT().RecordHistogram(gomock.Any(), AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

			fs := &CommonFileSystem{
				Provider: mockProvider,
				Location: tt.location,
				Logger:   mockLogger,
				Metrics:  mockMetrics,
			}

			path, err := fs.Getwd()

			require.NoError(t, err)
			assert.Equal(t, tt.expectedPath, path)
		})
	}
}

// Mock WriteCloser for testing.
type MockWriteCloser struct {
	ctrl     *gomock.Controller
	recorder *MockWriteCloserMockRecorder
}

type MockWriteCloserMockRecorder struct {
	mock *MockWriteCloser
}

func NewMockWriteCloser(ctrl *gomock.Controller) *MockWriteCloser {
	mock := &MockWriteCloser{ctrl: ctrl}
	mock.recorder = &MockWriteCloserMockRecorder{mock}

	return mock
}

func (m *MockWriteCloser) EXPECT() *MockWriteCloserMockRecorder {
	return m.recorder
}

func (m *MockWriteCloser) Write(p []byte) (n int, err error) {
	ret := m.ctrl.Call(m, "Write", p)
	ret0, _ := ret[0].(int)
	ret1, _ := ret[1].(error)

	return ret0, ret1
}

func (m *MockWriteCloserMockRecorder) Write(p any) *gomock.Call {
	return m.mock.ctrl.RecordCallWithMethodType(m.mock, "Write", reflect.TypeOf((*MockWriteCloser)(nil).Write), p)
}

func (m *MockWriteCloser) Close() error {
	ret := m.ctrl.Call(m, "Close")
	ret0, _ := ret[0].(error)

	return ret0
}

func (m *MockWriteCloserMockRecorder) Close() *gomock.Call {
	return m.mock.ctrl.RecordCallWithMethodType(m.mock, "Close", reflect.TypeOf((*MockWriteCloser)(nil).Close))
}

func TestIsAlreadyExistsError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "GCS error code 409",
			err:      &googleapi.Error{Code: 409},
			expected: true,
		},
		{
			name:     "GCS error code 412",
			err:      &googleapi.Error{Code: 412},
			expected: true,
		},
		{
			name:     "GCS error code 404",
			err:      &googleapi.Error{Code: 404},
			expected: false,
		},
		{
			name:     "unrelated error",
			err:      errTest,
			expected: false,
		},
		{
			name:     "wrapped GCS error 409",
			err:      &googleapi.Error{Code: 409, Message: "Object already exists"},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsAlreadyExistsError(tt.err)

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGenerateCopyName(t *testing.T) {
	tests := []struct {
		name     string
		original string
		count    int
		expected string
	}{
		{
			name:     "simple file with extension",
			original: "file.txt",
			count:    1,
			expected: "file copy 1.txt",
		},
		{
			name:     "file with multiple dots",
			original: "document.backup.tar.gz",
			count:    2,
			expected: "document.backup.tar copy 2.gz",
		},
		{
			name:     "file without extension",
			original: "README",
			count:    1,
			expected: "README copy 1",
		},
		{
			name:     "file with path",
			original: "folder/subfolder/file.pdf",
			count:    3,
			expected: "folder/subfolder/file copy 3.pdf",
		},
		{
			name:     "file with high count number",
			count:    999,
			expected: " copy 999",
		},
		{
			name:     "file with spaces in name",
			original: "my document.docx",
			count:    1,
			expected: "my document copy 1.docx",
		},
		{
			name:     "hidden file",
			original: ".gitignore",
			count:    1,
			expected: " copy 1.gitignore",
		},
		{
			name:     "file with leading dot only",
			original: ".config",
			count:    2,
			expected: " copy 2.config",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := GenerateCopyName(tt.original, tt.count)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestCommonFileSystem_Create_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriteCloser(ctrl)

	mockProvider.EXPECT().
		NewWriter(gomock.Any(), "newfile.txt").
		Return(mockWriter)

	f, err := fs.Create("newfile.txt")

	require.NoError(t, err)
	assert.NotNil(t, f)
}

// A provider whose NewWriter cannot start a write returns a writer that reports the error
// from Err() (#3146). Every call that opens a file for writing returns that error, together
// with a file whose Write and Close return it too, so code that ignores the error does not
// dereference a nil File.
func TestCommonFileSystem_WriterStartError(t *testing.T) {
	errStart := fmt.Errorf("cannot start write: %w", os.ErrPermission)

	tests := []struct {
		name string
		open func(fs *CommonFileSystem) (File, error)
	}{
		{"Create", func(fs *CommonFileSystem) (File, error) { return fs.Create("out.txt") }},
		{"CreateWithOptions", func(fs *CommonFileSystem) (File, error) {
			return fs.CreateWithOptions(t.Context(), "out.txt", nil)
		}},
		{"OpenFile O_CREATE", func(fs *CommonFileSystem) (File, error) {
			return fs.OpenFile("out.txt", os.O_CREATE|os.O_WRONLY, 0)
		}},
		{"OpenFile O_TRUNC", func(fs *CommonFileSystem) (File, error) {
			return fs.OpenFile("out.txt", os.O_TRUNC|os.O_WRONLY, 0)
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, mockProvider, fs := setupCommonFS(t)

			mockProvider.EXPECT().
				NewWriter(gomock.Any(), "out.txt").
				Return(&failWriter{err: errStart})

			f, err := tc.open(fs)
			require.ErrorIs(t, err, errStart)
			require.NotNil(t, f)

			_, writeErr := f.Write([]byte("x"))
			require.ErrorIs(t, writeErr, errStart)
			require.ErrorIs(t, f.Close(), errStart)
		})
	}
}

// metadataProvider is a StorageProvider that also implements MetadataWriter.
type metadataProvider struct {
	*MockStorageProvider
}

func (metadataProvider) NewWriterWithOptions(context.Context, string, *FileOptions) io.WriteCloser {
	return &bufWriteCloser{}
}

func TestCommonFileSystem_FileOperationsCarryProviderName(t *testing.T) {
	expectWriter := func(p *MockStorageProvider) {
		p.EXPECT().NewWriter(gomock.Any(), "a.txt").Return(&bufWriteCloser{})
	}
	write := func(f File) error {
		_, err := f.Write([]byte("abc"))
		return err
	}

	tests := []struct {
		name         string
		withMetadata bool
		expect       func(p *MockStorageProvider)
		open         func(fs *CommonFileSystem) (File, error)
		use          func(f File) error
		wantTypes    []string
	}{
		{
			name:      "Create",
			expect:    expectWriter,
			open:      func(fs *CommonFileSystem) (File, error) { return fs.Create("a.txt") },
			use:       write,
			wantTypes: []string{OpCreate, OpWrite, OpClose},
		},
		{
			name:   "CreateWithOptions without metadata support",
			expect: expectWriter,
			open: func(fs *CommonFileSystem) (File, error) {
				return fs.CreateWithOptions(t.Context(), "a.txt", nil)
			},
			use:       write,
			wantTypes: []string{OpCreateWithOptions, OpWrite, OpClose},
		},
		{
			name:         "CreateWithOptions with metadata support",
			withMetadata: true,
			expect:       func(*MockStorageProvider) {},
			open: func(fs *CommonFileSystem) (File, error) {
				return fs.CreateWithOptions(t.Context(), "a.txt", nil)
			},
			use:       write,
			wantTypes: []string{OpCreateWithOptions, OpWrite, OpClose},
		},
		{
			name:   "OpenFile for append",
			expect: expectWriter,
			open: func(fs *CommonFileSystem) (File, error) {
				return fs.OpenFile("a.txt", os.O_WRONLY|os.O_APPEND, 0)
			},
			use:       write,
			wantTypes: []string{OpOpenFile, OpWrite, OpClose},
		},
		{
			name: "Open",
			expect: func(p *MockStorageProvider) {
				p.EXPECT().StatObject(gomock.Any(), "a.txt").Return(&ObjectInfo{Name: "a.txt", Size: 3}, nil)
				p.EXPECT().NewReader(gomock.Any(), "a.txt").Return(io.NopCloser(strings.NewReader("abc")), nil)
			},
			open: func(fs *CommonFileSystem) (File, error) { return fs.Open("a.txt") },
			use: func(f File) error {
				_, err := f.Read(make([]byte, 3))
				return err
			},
			wantTypes: []string{OpOpen, OpRead, OpClose},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockProvider := NewMockStorageProvider(gomock.NewController(t))
			tt.expect(mockProvider)

			metrics := &recordingMetrics{}
			fs := &CommonFileSystem{Provider: mockProvider, ProviderName: "GCS", Metrics: metrics}

			if tt.withMetadata {
				fs.Provider = metadataProvider{mockProvider}
			}

			f, err := tt.open(fs)
			require.NoError(t, err)
			require.NoError(t, tt.use(f))
			require.NoError(t, f.Close())

			assert.Equal(t, tt.wantTypes, metrics.values("type"))
			assert.Equal(t, []string{"GCS", "GCS", "GCS"}, metrics.values("provider"))
		})
	}
}

func TestCommonFileSystem_Create_NilWriter(t *testing.T) {
	_, mockProvider, fs := setupCommonFS(t)

	mockProvider.EXPECT().
		NewWriter(gomock.Any(), "out.txt").
		Return(nil)

	f, err := fs.Create("out.txt")
	require.ErrorIs(t, err, errWriterNil)
	assert.Nil(t, f)
}

func TestCommonFileSystem_Open_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	now := time.Now()
	info := &ObjectInfo{
		Name:         "file.txt",
		Size:         123,
		ContentType:  "text/plain",
		LastModified: now,
		IsDir:        false,
	}

	mockProvider.EXPECT().
		StatObject(gomock.Any(), "file.txt").
		Return(info, nil)

	reader := io.NopCloser(strings.NewReader("hello"))
	mockProvider.EXPECT().
		NewReader(gomock.Any(), "file.txt").
		Return(reader, nil)

	f, err := fs.Open("file.txt")
	require.NoError(t, err)
	assert.NotNil(t, f)
}

func TestCommonFileSystem_Open_StatObjectError(t *testing.T) {
	tests := []struct {
		name       string
		statErr    error
		wantErr    error
		wantStatus string
	}{
		// A store that is not connected, or a denied request, must not read as a missing file.
		{name: "provider error is returned as is", statErr: errTest, wantErr: errTest, wantStatus: StatusError},
		{
			name:       "missing object is ErrFileNotFound",
			statErr:    fmt.Errorf("head missing.txt: %w", os.ErrNotExist),
			wantErr:    ErrFileNotFound,
			wantStatus: statusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			defer ctrl.Finish()

			metrics := &recordingMetrics{}
			fs.Metrics = metrics

			mockProvider.EXPECT().
				StatObject(gomock.Any(), "missing.txt").
				Return(nil, tt.statErr)

			_, err := fs.Open("missing.txt")

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, []string{tt.wantStatus}, metrics.statuses())
		})
	}
}

func TestCommonFileSystem_Open_NewReaderError(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	info := &ObjectInfo{
		Name:         "file.txt",
		Size:         10,
		ContentType:  "text/plain",
		LastModified: time.Now(),
		IsDir:        false,
	}

	mockProvider.EXPECT().
		StatObject(gomock.Any(), "file.txt").
		Return(info, nil)

	mockProvider.EXPECT().
		NewReader(gomock.Any(), "file.txt").
		Return(nil, errTest)

	_, err := fs.Open("file.txt")

	require.Error(t, err)
	assert.Equal(t, errTest, err)
}

func TestCommonFileSystem_OpenFile_RDWRNeverOpensAppHostFileForRemoteProvider(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("report.csv", []byte("local copy"), 0o600))

	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	// O_RDWR without O_CREATE is not supported by a cloud provider, even though a file
	// with that name exists on the app host.
	f, err := fs.OpenFile("report.csv", os.O_RDWR, DefaultFileMode)

	require.ErrorIs(t, err, errUnsupportedFlags)
	assert.Nil(t, f)

	// O_RDWR|O_CREATE writes through the provider instead of the app host's disk.
	writer := &bufWriteCloser{}
	mockProvider.EXPECT().NewWriter(gomock.Any(), "report.csv").Return(writer)
	mockProvider.EXPECT().NewWriter(gomock.Any(), "new.csv").Return(&bufWriteCloser{})

	f, err = fs.OpenFile("report.csv", os.O_RDWR|os.O_CREATE, DefaultFileMode)
	require.NoError(t, err)

	_, err = f.Write([]byte("remote"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, "remote", writer.String())

	f, err = fs.OpenFile("new.csv", os.O_RDWR|os.O_CREATE, DefaultFileMode)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	content, err := os.ReadFile("report.csv")
	require.NoError(t, err)
	assert.Equal(t, "local copy", string(content))
	assert.NoFileExists(t, "new.csv")
}

func TestCommonFileSystem_OpenFile_LocalRDWR(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("data.txt", []byte("hello world"), 0o600))

	store := &CommonFileSystem{Provider: &localProvider{}, Location: localLocation}

	f, err := store.OpenFile("data.txt", os.O_RDWR, DefaultFileMode)
	require.NoError(t, err)

	buf := make([]byte, 5)
	_, err = io.ReadFull(f, buf)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(buf))

	_, err = f.WriteAt([]byte("W"), 6)
	require.NoError(t, err)

	// Seek and ReadAt return an error instead of dereferencing a nil provider.
	_, err = f.Seek(0, io.SeekStart)
	require.ErrorIs(t, err, errProviderNil)

	_, err = f.ReadAt(buf, 0)
	require.ErrorIs(t, err, errProviderNil)

	// Close fails with "file already closed": the handle's reader and writer are the same
	// *os.File, which CommonFile closes twice. #4578 gives the local store its own file
	// type, after which this local O_RDWR path is removed.
	require.ErrorIs(t, f.Close(), os.ErrClosed)

	content, err := os.ReadFile("data.txt")
	require.NoError(t, err)
	assert.Equal(t, "hello World", string(content))
}

func TestCommonFileSystem_OpenFile_Append_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriteCloser(ctrl)

	mockProvider.EXPECT().
		NewWriter(gomock.Any(), "append.txt").
		Return(mockWriter)

	f, err := fs.OpenFile("append.txt", os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	assert.NotNil(t, f)
}

func TestCommonFileSystem_OpenFile_Create_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockWriter := NewMockWriteCloser(ctrl)

	mockProvider.EXPECT().
		NewWriter(gomock.Any(), "create.txt").
		Return(mockWriter)

	f, err := fs.OpenFile("create.txt", os.O_CREATE|os.O_WRONLY, 0644)
	require.NoError(t, err)
	assert.NotNil(t, f)
}

func TestCommonFileSystem_OpenFile_UnsupportedFlags_Error(t *testing.T) {
	ctrl, _, fs := setupCommonFS(t)
	defer ctrl.Finish()

	_, err := fs.OpenFile("unsupported.txt", os.O_WRONLY, 0644)
	require.Error(t, err)
	assert.Equal(t, errUnsupportedFlags, err)
}

func TestCommonFileSystem_Remove_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockProvider.EXPECT().
		DeleteObject(gomock.Any(), "file.txt").
		Return(nil)

	err := fs.Remove("file.txt")
	require.NoError(t, err)
}

func TestCommonFileSystem_Remove_DeleteError(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockProvider.EXPECT().
		DeleteObject(gomock.Any(), "file.txt").
		Return(errTest)

	err := fs.Remove("file.txt")
	require.Error(t, err)
	assert.Equal(t, errTest, err)
}

func TestCommonFileSystem_Rename_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockProvider.EXPECT().
		CopyObject(gomock.Any(), "old.txt", "new.txt").
		Return(nil)

	mockProvider.EXPECT().
		DeleteObject(gomock.Any(), "old.txt").
		Return(nil)

	err := fs.Rename("old.txt", "new.txt")
	require.NoError(t, err)
}

func TestCommonFileSystem_Rename_CopyError(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockProvider.EXPECT().
		CopyObject(gomock.Any(), "old.txt", "new.txt").
		Return(errTest)

	err := fs.Rename("old.txt", "new.txt")
	require.Error(t, err)
	assert.Equal(t, errTest, err)
}

func TestCommonFileSystem_Rename_DeleteError(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	mockProvider.EXPECT().
		CopyObject(gomock.Any(), "old.txt", "new.txt").
		Return(nil)

	mockProvider.EXPECT().
		DeleteObject(gomock.Any(), "old.txt").
		Return(errTest)

	err := fs.Rename("old.txt", "new.txt")
	require.Error(t, err)
	assert.Equal(t, errTest, err)
}

func TestCommonFileSystem_MkdirAll_Success(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	dirPath := "a/b/c"

	mockWriter := NewMockWriteCloser(ctrl)

	// Each Mkdir call will:
	//   StatObject("x/") -> err (not exists)
	//   NewWriter("x/") -> mockWriter
	//   Write("") -> nil
	//   explicit Close() -> nil
	//   deferred Close() -> nil
	gomock.InOrder(
		mockProvider.EXPECT().StatObject(gomock.Any(), "a/").Return(nil, errTest),
		mockProvider.EXPECT().NewWriter(gomock.Any(), "a/").Return(mockWriter),
		mockWriter.EXPECT().Write([]byte("")).Return(0, nil),
		mockWriter.EXPECT().Close().Return(nil), // explicit close
		mockWriter.EXPECT().Close().Return(nil), // deferred close

		mockProvider.EXPECT().StatObject(gomock.Any(), "a/b/").Return(nil, errTest),
		mockProvider.EXPECT().NewWriter(gomock.Any(), "a/b/").Return(mockWriter),
		mockWriter.EXPECT().Write([]byte("")).Return(0, nil),
		mockWriter.EXPECT().Close().Return(nil),
		mockWriter.EXPECT().Close().Return(nil),

		mockProvider.EXPECT().StatObject(gomock.Any(), "a/b/c/").Return(nil, errTest),
		mockProvider.EXPECT().NewWriter(gomock.Any(), "a/b/c/").Return(mockWriter),
		mockWriter.EXPECT().Write([]byte("")).Return(0, nil),
		mockWriter.EXPECT().Close().Return(nil),
		mockWriter.EXPECT().Close().Return(nil),
	)

	err := fs.MkdirAll(dirPath, os.ModePerm)
	require.NoError(t, err)
}

func TestCommonFileSystem_MkdirAll_EmptyPath_Error(t *testing.T) {
	fs := &CommonFileSystem{}

	err := fs.MkdirAll("", os.ModePerm)

	require.Error(t, err)
	assert.Equal(t, errEmptyDirectoryName, err)
}

func TestCommonFileSystem_MkdirAll_Mkdir_WriteError(t *testing.T) {
	ctrl, mockProvider, fs := setupCommonFS(t)
	defer ctrl.Finish()

	dirPath := "x/y"

	mockWriter := NewMockWriteCloser(ctrl)

	// For first component "x/" simulate Write error
	gomock.InOrder(
		mockProvider.EXPECT().StatObject(gomock.Any(), "x/").Return(nil, errTest),
		mockProvider.EXPECT().NewWriter(gomock.Any(), "x/").Return(mockWriter),
		mockWriter.EXPECT().Write([]byte("")).Return(0, errTest),
		mockWriter.EXPECT().Close().Return(nil), // deferred close after return
	)

	err := fs.MkdirAll(dirPath, os.ModePerm)

	require.Error(t, err)
	assert.Equal(t, errTest, err)
}

// Tests for UseLogger, UseMetrics, Connect

func TestCommonFileSystem_UseLogger_SetsWhenCorrectType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	fs := &CommonFileSystem{}

	fs.UseLogger(mockLogger)

	assert.Equal(t, mockLogger, fs.Logger)
}

func TestCommonFileSystem_UseMetrics_SetsWhenCorrectType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockMetrics := NewMockMetrics(ctrl)
	fs := &CommonFileSystem{}

	fs.UseMetrics(mockMetrics)

	assert.Equal(t, mockMetrics, fs.Metrics)
}

func TestCommonFileSystem_Connect_UsesLoggerWhenPresent(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := NewMockLogger(ctrl)
	// Expect Debugf to be called once. Use gomock.Any() for the format and args.
	mockLogger.EXPECT().Debug(gomock.Any()).Times(1)

	fs := &CommonFileSystem{
		Logger:   mockLogger,
		Location: "my-location",
	}

	// Should call Debugf on provided logger
	err := fs.Connect(t.Context())
	assert.Equal(t, err, errProviderNil)
}

func TestCommonFileSystem_Connect_NoLogger_NoPanic(t *testing.T) {
	// No logger configured: Connect should be a no-op and not panic
	fs := &CommonFileSystem{
		Logger:   nil,
		Location: "no-logger",
	}

	err := fs.Connect(t.Context())
	assert.Equal(t, err, errProviderNil)
}

// Test for PrettyPrint on OperationLog: verify output contains key fields.
func TestOperationLog_PrettyPrint(t *testing.T) {
	var buf bytes.Buffer

	status := "OK"
	message := "done"

	ol := &OperationLog{
		Operation: "TestOp",
		Provider:  "local",
		Duration:  123,
		Status:    &status,
		Message:   &message,
	}

	ol.PrettyPrint(&buf)
	out := buf.String()

	assert.Contains(t, out, "TestOp")
	assert.Contains(t, out, "local")
	// Duration printed as number (µs suffix present in format string)
	assert.Contains(t, out, "123")
	assert.Contains(t, out, "OK")
	assert.Contains(t, out, "done")
}

// Test DefaultHistogramBuckets returns expected bucket values.
func TestDefaultHistogramBuckets(t *testing.T) {
	exp := []float64{
		50, 75, 100, 125, 150, 200, 300, 500, 750, 1000, 2000, 3000, 5000, 7500, 10000,
		25000, 50000, 100000, 250000, 500000, 1000000, 5000000, 10000000, 30000000, 60000000, 120000000, 180000000,
	}
	got := DefaultHistogramBuckets()

	assert.Equal(t, exp, got)
}

func TestValidateSeekOffset_SeekStartValid(t *testing.T) {
	got, err := ValidateSeekOffset(io.SeekStart, 10, 0, 100)

	require.NoError(t, err)
	assert.Equal(t, int64(10), got)
}

func TestValidateSeekOffset_SeekEndNegativeOffset(t *testing.T) {
	got, err := ValidateSeekOffset(io.SeekEnd, -10, 0, 100)

	require.NoError(t, err)
	assert.Equal(t, int64(90), got)
}

func TestValidateSeekOffset_SeekCurrentValid(t *testing.T) {
	got, err := ValidateSeekOffset(io.SeekCurrent, 5, 20, 100)

	require.NoError(t, err)
	assert.Equal(t, int64(25), got)
}

func TestValidateSeekOffset_InvalidWhence_ReturnsErrOutOfRange(t *testing.T) {
	_, err := ValidateSeekOffset(999, 0, 0, 100)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrOutOfRange)
}

func TestValidateSeekOffset_NegativeResultingOffset_ReturnsErrOutOfRange(t *testing.T) {
	_, err := ValidateSeekOffset(io.SeekStart, -1, 0, 100)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrOutOfRange)
}

func TestValidateSeekOffset_OffsetGreaterThanLength_ReturnsErrOutOfRange(t *testing.T) {
	_, err := ValidateSeekOffset(io.SeekStart, 101, 0, 100)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrOutOfRange)
}

func TestValidateSeekOffset_SeekCurrentBeyondLength_ReturnsErrOutOfRange(t *testing.T) {
	_, err := ValidateSeekOffset(io.SeekCurrent, 1000, 10, 100)

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrOutOfRange)
}

func TestCommonFileSystem_Connect(t *testing.T) {
	tests := []struct {
		name         string
		provider     func(p *MockStorageProvider) StorageProvider
		connected    bool
		setupMocks   func(p *MockStorageProvider, l *MockLogger)
		expErr       error
		expConnected bool
	}{
		{
			name:         "nil provider returns error",
			provider:     func(*MockStorageProvider) StorageProvider { return nil },
			setupMocks:   func(*MockStorageProvider, *MockLogger) {},
			expErr:       errProviderNil,
			expConnected: false,
		},
		{
			name:         "already connected skips provider connect",
			provider:     func(p *MockStorageProvider) StorageProvider { return p },
			connected:    true,
			setupMocks:   func(*MockStorageProvider, *MockLogger) {},
			expConnected: true,
		},
		{
			name:     "provider connect error is returned",
			provider: func(p *MockStorageProvider) StorageProvider { return p },
			setupMocks: func(p *MockStorageProvider, _ *MockLogger) {
				p.EXPECT().Connect(gomock.Any()).Return(errTest)
			},
			expErr:       errTest,
			expConnected: false,
		},
		{
			name:     "successful connect logs and marks connected",
			provider: func(p *MockStorageProvider) StorageProvider { return p },
			setupMocks: func(p *MockStorageProvider, l *MockLogger) {
				p.EXPECT().Connect(gomock.Any()).Return(nil)
				l.EXPECT().Infof("connected to %s", "test-bucket")
			},
			expConnected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockProvider := NewMockStorageProvider(ctrl)
			mockLogger := NewMockLogger(ctrl)
			mockMetrics := NewMockMetrics(ctrl)

			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockMetrics.EXPECT().NewHistogram(AppFileStats, gomock.Any(), gomock.Any()).Times(1)
			mockMetrics.EXPECT().RecordHistogram(gomock.Any(), AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

			fs := &CommonFileSystem{
				Provider: tt.provider(mockProvider),
				Location: "test-bucket",
				Logger:   mockLogger,
				Metrics:  mockMetrics,
			}
			fs.SetConnected(tt.connected)

			tt.setupMocks(mockProvider, mockLogger)

			err := fs.Connect(t.Context())

			require.ErrorIs(t, err, tt.expErr)
			assert.Equal(t, tt.expConnected, fs.IsConnected())
		})
	}
}

func TestCommonFileSystem_RetryAndConnectedState(t *testing.T) {
	tests := []struct {
		name            string
		disableRetry    bool
		connected       bool
		expRetryOff     bool
		expIsConnection bool
	}{
		{name: "retry enabled and disconnected", disableRetry: false, connected: false, expRetryOff: false, expIsConnection: false},
		{name: "retry disabled and connected", disableRetry: true, connected: true, expRetryOff: true, expIsConnection: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := &CommonFileSystem{}

			fs.SetDisableRetry(tt.disableRetry)
			fs.SetConnected(tt.connected)

			assert.Equal(t, tt.expRetryOff, fs.IsRetryDisabled())
			assert.Equal(t, tt.expIsConnection, fs.IsConnected())
		})
	}
}

// TestCommonFileSystem_RetryState_ConcurrentAccess exercises the pattern used by the GCS/FTP/Azure
// providers: a background retry goroutine calls Connect and polls IsConnected/IsRetryDisabled while
// the owner calls SetDisableRetry. Under -race this fails if the flags are plain bools (#4314).
func TestCommonFileSystem_RetryState_ConcurrentAccess(t *testing.T) {
	tests := []struct {
		name string
		// initDisableRetry is set on fs before the goroutines start, so the concurrent
		// SetDisableRetry(disableRetry) call below always exercises a real transition
		// instead of possibly leaving the flag at its zero value.
		initDisableRetry bool
		disableRetry     bool
		connectErr       error
		expConnected     bool
		expRetryOff      bool
	}{
		{
			name:             "retry disabled while retry goroutine connects",
			initDisableRetry: false,
			disableRetry:     true,
			expConnected:     true,
			expRetryOff:      true,
		},
		{
			name:             "retry re-enabled while retry goroutine connects",
			initDisableRetry: true,
			disableRetry:     false,
			expConnected:     true,
			expRetryOff:      false,
		},
		{
			name:             "provider connect error leaves connected state false",
			initDisableRetry: false,
			disableRetry:     true,
			connectErr:       errTest,
			expConnected:     false,
			expRetryOff:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockProvider := NewMockStorageProvider(ctrl)
			mockProvider.EXPECT().Connect(gomock.Any()).Return(tt.connectErr).MinTimes(1)

			fs := &CommonFileSystem{Provider: mockProvider, Location: "test-bucket"}
			// Seed the starting state directly on the field (not via SetDisableRetry,
			// the method under test) so the row below exercises a real transition.
			fs.disableRetry.Store(tt.initDisableRetry)

			var wg sync.WaitGroup

			// Simulates startRetryConnect: poll the flags, then Connect.
			wg.Go(func() {
				_ = fs.IsConnected()
				_ = fs.IsRetryDisabled()
				_ = fs.Connect(t.Context())
			})

			// Simulates the owner toggling retry / reading state concurrently.
			wg.Go(func() {
				fs.SetDisableRetry(tt.disableRetry)
				_ = fs.IsConnected()
			})

			wg.Wait()

			assert.Equal(t, tt.expConnected, fs.IsConnected())
			assert.Equal(t, tt.expRetryOff, fs.IsRetryDisabled())
		})
	}
}

// dirWriteCloser simulates a local provider whose writer fails because the target is a directory.
type dirWriteCloser struct{}

func (dirWriteCloser) Write([]byte) (int, error) { return 0, errIsADirectory }
func (dirWriteCloser) Close() error              { return nil }

var errIsADirectory = errors.New("write testdir/: is a directory")

func TestCommonFileSystem_Mkdir_ExistingAndWriterEdgeCases(t *testing.T) {
	tests := []struct {
		name       string
		setupMocks func(p *MockStorageProvider)
		expErr     error
	}{
		{
			name: "directory marker already exists",
			setupMocks: func(p *MockStorageProvider) {
				p.EXPECT().StatObject(gomock.Any(), "testdir/").Return(&ObjectInfo{Name: "testdir/", IsDir: true}, nil)
			},
		},
		{
			name: "provider returns nil writer",
			setupMocks: func(p *MockStorageProvider) {
				p.EXPECT().StatObject(gomock.Any(), "testdir/").Return(nil, errTest)
				p.EXPECT().NewWriter(gomock.Any(), "testdir/").Return(nil)
			},
			expErr: errWriterNil,
		},
		{
			name: "write reports is a directory treated as existing",
			setupMocks: func(p *MockStorageProvider) {
				p.EXPECT().StatObject(gomock.Any(), "testdir/").Return(nil, errTest)
				p.EXPECT().NewWriter(gomock.Any(), "testdir/").Return(dirWriteCloser{})
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, mockProvider, fs := setupCommonFS(t)

			tt.setupMocks(mockProvider)

			err := fs.Mkdir("testdir", DefaultDirMode)

			require.ErrorIs(t, err, tt.expErr)
		})
	}
}

func TestCommonFileSystem_OpenFile_RDWRThroughProvider(t *testing.T) {
	missing := t.TempDir() + "/missing-dir/file.txt"

	tests := []struct {
		name       string
		flag       int
		setupMocks func(p *MockStorageProvider)
		expErr     error
	}{
		{
			name:       "read-write without create falls back to unsupported flags",
			flag:       os.O_RDWR,
			setupMocks: func(*MockStorageProvider) {},
			expErr:     errUnsupportedFlags,
		},
		{
			name: "read-write append falls back to provider writer which is nil",
			flag: os.O_RDWR | os.O_APPEND,
			setupMocks: func(p *MockStorageProvider) {
				p.EXPECT().NewWriter(gomock.Any(), missing).Return(nil)
			},
			expErr: errWriterNil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, mockProvider, fs := setupCommonFS(t)

			tt.setupMocks(mockProvider)

			f, err := fs.OpenFile(missing, tt.flag, DefaultFileMode)

			require.ErrorIs(t, err, tt.expErr)
			assert.Nil(t, f)
		})
	}
}

func TestCommonFileSystem_CreateWithOptions_ProviderWithoutMetadata(t *testing.T) {
	tests := []struct {
		name       string
		opts       *FileOptions
		setupMocks func(p *MockStorageProvider, l *MockLogger, w *MockWriteCloser)
		expErr     error
		expFile    bool
	}{
		{
			name: "metadata requested but unsupported logs warning",
			opts: &FileOptions{ContentType: "text/csv"},
			setupMocks: func(p *MockStorageProvider, l *MockLogger, w *MockWriteCloser) {
				l.EXPECT().Warnf(gomock.Any(), "TEST", "obj.csv")
				p.EXPECT().NewWriter(gomock.Any(), "obj.csv").Return(w)
			},
			expFile: true,
		},
		{
			name: "no metadata requested creates file without warning",
			setupMocks: func(p *MockStorageProvider, _ *MockLogger, w *MockWriteCloser) {
				p.EXPECT().NewWriter(gomock.Any(), "obj.csv").Return(w)
			},
			expFile: true,
		},
		{
			name: "nil writer returns error",
			setupMocks: func(p *MockStorageProvider, _ *MockLogger, _ *MockWriteCloser) {
				p.EXPECT().NewWriter(gomock.Any(), "obj.csv").Return(nil)
			},
			expErr:  errWriterNil,
			expFile: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl, mockProvider, fs := setupCommonFS(t)
			fs.ProviderName = "TEST"

			mockWriter := NewMockWriteCloser(ctrl)
			tt.setupMocks(mockProvider, fs.Logger.(*MockLogger), mockWriter)

			f, err := fs.CreateWithOptions(t.Context(), "obj.csv", tt.opts)

			require.ErrorIs(t, err, tt.expErr)
			assert.Equal(t, tt.expFile, f != nil)
		})
	}
}

func TestCommonFileSystem_RecordsBucketLabel(t *testing.T) {
	mockProvider := NewMockStorageProvider(gomock.NewController(t))
	mockProvider.EXPECT().NewWriter(gomock.Any(), "dir/a.txt").Return(&bufWriteCloser{})

	metrics := &recordingMetrics{}
	fs := &CommonFileSystem{Provider: mockProvider, Location: "my-bucket", Metrics: metrics}

	f, err := fs.Create("dir/a.txt")
	require.NoError(t, err)

	_, err = f.Write([]byte("abc"))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.Len(t, metrics.labels, 3) // CREATE, WRITE and CLOSE

	for _, labels := range metrics.labels {
		require.Len(t, labels, 8)
		assert.Equal(t, []string{"bucket", "my-bucket"}, labels[6:], "labels: %v", labels)
	}
}

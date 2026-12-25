package ftp

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gofr.dev/pkg/gofr/datasource/file"
)

func TestNew_NilConfig(t *testing.T) {
	fs := New(nil)

	require.NotNil(t, fs)
	assert.Equal(t, "ftp://unconfigured", fs.(*fileSystem).CommonFileSystem.Location)
}

func TestNew_EmptyHost(t *testing.T) {
	config := &Config{Host: "", Port: 2121}

	fs := New(config)

	require.NotNil(t, fs)

	assert.Equal(t, "ftp://unconfigured", fs.(*fileSystem).CommonFileSystem.Location)
}

func TestNew_PortZero(t *testing.T) {
	config := &Config{Host: "localhost", Port: 0}

	fs := New(config)

	require.NotNil(t, fs)
	// Port 0 will default to 21 in buildLocation
	assert.Equal(t, "localhost:21", fs.(*fileSystem).CommonFileSystem.Location)
}

func TestNew_ConnectionFailure_StartsRetry(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	config := &Config{
		Host:     "non-existent-host",
		Port:     9999,
		User:     "testuser",
		Password: "testpass",
	}

	fs := New(config)
	require.NotNil(t, fs)

	// Inject logger and metrics (mimicking AddFileStore behavior)
	fs.UseLogger(mockLogger)
	fs.UseMetrics(mockMetrics)

	mockLogger.EXPECT().Warnf(
		"FTP server %s not available, starting background retry: %v",
		gomock.Any(),
		gomock.Any(),
	)

	mockMetrics.EXPECT().NewHistogram(file.AppFileStats, gomock.Any(), gomock.Any())
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), file.AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

	fs.Connect()

	time.Sleep(100 * time.Millisecond)

	fs.(*fileSystem).CommonFileSystem.SetDisableRetry(true)
}

func TestNew_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	config := &Config{
		Host:     "localhost",
		Port:     2121,
		User:     "testuser",
		Password: "testpass",
	}

	fs := New(config)
	require.NotNil(t, fs)

	assert.Equal(t, "localhost:2121", fs.(*fileSystem).CommonFileSystem.Location)

	// Inject logger and metrics
	fs.UseLogger(mockLogger)
	fs.UseMetrics(mockMetrics)

	mockMetrics.EXPECT().NewHistogram(file.AppFileStats, gomock.Any(), gomock.Any())

	mockLogger.EXPECT().Infof("connected to %s", "localhost:2121").MaxTimes(1)
	mockLogger.EXPECT().Warnf(
		"FTP server %s not available, starting background retry: %v",
		gomock.Any(),
		gomock.Any(),
	).MaxTimes(1)

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), file.AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

	fs.Connect()
}

func TestNew_WithRemoteDir(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	config := &Config{
		Host:      "localhost",
		Port:      2121,
		User:      "testuser",
		Password:  "testpass",
		RemoteDir: "/uploads",
	}

	fs := New(config)

	require.NotNil(t, fs)

	assert.Equal(t, "localhost:2121/uploads", fs.(*fileSystem).CommonFileSystem.Location)

	// Inject logger and metrics
	fs.UseLogger(mockLogger)
	fs.UseMetrics(mockMetrics)

	mockMetrics.EXPECT().NewHistogram(file.AppFileStats, gomock.Any(), gomock.Any())

	mockLogger.EXPECT().Infof("connected to %s", "localhost:2121/uploads").MaxTimes(1)
	mockLogger.EXPECT().Warnf(
		"FTP server %s not available, starting background retry: %v",
		gomock.Any(),
		gomock.Any(),
	).MaxTimes(1)

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), file.AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

	fs.Connect()
}

func TestNew_WithRootRemoteDir(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	config := &Config{
		Host:      "localhost",
		Port:      2121,
		User:      "testuser",
		Password:  "testpass",
		RemoteDir: "/",
	}

	fs := New(config)
	require.NotNil(t, fs)

	assert.Equal(t, "localhost:2121", fs.(*fileSystem).CommonFileSystem.Location)

	// Inject logger and metrics
	fs.UseLogger(mockLogger)
	fs.UseMetrics(mockMetrics)

	mockMetrics.EXPECT().NewHistogram(file.AppFileStats, gomock.Any(), gomock.Any())

	mockLogger.EXPECT().Infof("connected to %s", "localhost:2121").MaxTimes(1)
	mockLogger.EXPECT().Warnf(
		"FTP server %s not available, starting background retry: %v",
		gomock.Any(),
		gomock.Any(),
	).MaxTimes(1)

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), file.AppFileStats, gomock.Any(), gomock.Any()).AnyTimes()

	fs.Connect()
}

func TestNew_WithCustomDialTimeout(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	config := &Config{
		Host:        "localhost",
		Port:        2121,
		User:        "testuser",
		Password:    "testpass",
		DialTimeout: 3 * time.Second,
	}

	fs := New(config)

	require.NotNil(t, fs)

	adapter := fs.(*fileSystem).CommonFileSystem.Provider.(*storageAdapter)
	assert.Equal(t, 3*time.Second, adapter.cfg.DialTimeout)
}

func TestConnect_AlreadyConnected(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	config := &Config{
		Host:     "localhost",
		Port:     2121,
		User:     "testuser",
		Password: "testpass",
	}

	adapter := &storageAdapter{cfg: config}

	fs := &fileSystem{
		CommonFileSystem: &file.CommonFileSystem{
			Provider: adapter,
			Location: "localhost:2121",
			Logger:   mockLogger,
			Metrics:  mockMetrics,
		},
	}

	fs.CommonFileSystem.SetConnected(true)

	fs.Connect()

	assert.True(t, fs.CommonFileSystem.IsConnected())
}

func TestStartRetryConnect_ExitWhenRetryDisabled(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	config := &Config{
		Host:     "localhost",
		Port:     2121,
		User:     "testuser",
		Password: "testpass",
	}

	adapter := &storageAdapter{cfg: config}

	fs := &fileSystem{
		CommonFileSystem: &file.CommonFileSystem{
			Provider: adapter,
			Location: "localhost:2121",
			Logger:   mockLogger,
			Metrics:  mockMetrics,
		},
	}

	// Disable retry before starting
	fs.CommonFileSystem.SetDisableRetry(true)

	// Should exit immediately without any expectations
	done := make(chan bool)

	go func() {
		fs.startRetryConnect()

		done <- true
	}()

	select {
	case <-done:
		// Success: function exited immediately
	case <-time.After(100 * time.Millisecond):
		t.Fatal("startRetryConnect did not exit when retry is disabled")
	}
}

func TestFileSystem_Connect_InvalidConfig(t *testing.T) {
	tests := []struct {
		desc     string
		provider func(ctrl *gomock.Controller) file.StorageProvider
		expErr   error
	}{
		{
			desc:     "provider is not an FTP adapter",
			provider: func(ctrl *gomock.Controller) file.StorageProvider { return file.NewMockStorageProvider(ctrl) },
			expErr:   errInvalidProvider,
		},
		{
			desc:     "adapter without config",
			provider: func(*gomock.Controller) file.StorageProvider { return &storageAdapter{} },
			expErr:   errInvalidConfig,
		},
		{
			desc:     "adapter with empty host",
			provider: func(*gomock.Controller) file.StorageProvider { return &storageAdapter{cfg: &Config{Port: 21}} },
			expErr:   errInvalidConfig,
		},
		{
			desc:     "adapter with invalid port",
			provider: func(*gomock.Controller) file.StorageProvider { return &storageAdapter{cfg: &Config{Host: "localhost"}} },
			expErr:   errInvalidConfig,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockLogger := file.NewMockLogger(ctrl)

			fs := &fileSystem{
				CommonFileSystem: &file.CommonFileSystem{
					Provider: tc.provider(ctrl),
					Location: "localhost:21",
					Logger:   mockLogger,
				},
			}

			mockLogger.EXPECT().Errorf("Invalid FTP configuration: %v", tc.expErr)

			fs.Connect()

			assert.False(t, fs.CommonFileSystem.IsConnected())
		})
	}
}

func TestFileSystem_Connect_Success(t *testing.T) {
	server, _, cleanup := setupTestFTPServer(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	mockLogger := file.NewMockLogger(ctrl)
	mockMetrics := file.NewMockMetrics(ctrl)

	fs := New(getTestConfig(server.Port))
	fs.UseLogger(mockLogger)
	fs.UseMetrics(mockMetrics)

	location := fs.(*fileSystem).CommonFileSystem.Location

	mockMetrics.EXPECT().NewHistogram(file.AppFileStats, gomock.Any(), gomock.Any())
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), file.AppFileStats, gomock.Any(), gomock.Any())
	mockLogger.EXPECT().Debug(gomock.Any())
	mockLogger.EXPECT().Infof("connected to %s", location)
	mockLogger.EXPECT().Infof("FTP connection established to server %s", location)

	fs.Connect()

	assert.True(t, fs.(*fileSystem).CommonFileSystem.IsConnected())
}

func TestFileSystem_OpenFileDoesNotBlockOtherOperations(t *testing.T) {
	server, dir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	createTestFile(t, dir, "a.txt", []byte("0123456789"))
	createTestFile(t, dir, "b.txt", []byte("BBBBBBBB"))

	fs := New(getTestConfig(server.Port)).(*fileSystem)
	fs.Connect()
	require.True(t, fs.IsConnected())

	finishWithin(t, 5*time.Second, func(gt require.TestingT) {
		f, err := fs.Open("a.txt")
		require.NoError(gt, err)

		info, err := fs.Stat("b.txt")
		require.NoError(gt, err)
		assert.Equal(gt, int64(8), info.Size())

		buf := make([]byte, 3)
		n, err := f.ReadAt(buf, 4)
		require.NoError(gt, err)
		assert.Equal(gt, "456", string(buf[:n]))

		data, err := io.ReadAll(f)
		require.NoError(gt, err)
		assert.Equal(gt, "0123456789", string(data))
		require.NoError(gt, f.Close())

		_, err = fs.Stat("b.txt")
		require.NoError(gt, err)
	})
}

// readFTPFile opens name, reads it fully and closes it.
func readFTPFile(fs file.FileSystem, name string) (string, error) {
	f, err := fs.Open(name)
	if err != nil {
		return "", err
	}

	data, err := io.ReadAll(f)

	return string(data), errors.Join(err, f.Close())
}

func TestFileSystem_ConcurrentOperations(t *testing.T) {
	server, dir, cleanup := setupTestFTPServer(t)
	defer cleanup()

	const workers = 20

	for i := range workers {
		createTestFile(t, dir, fmt.Sprintf("f%02d.txt", i), fmt.Appendf(nil, "content-%02d", i))
	}

	fs := New(getTestConfig(server.Port)).(*fileSystem)
	fs.Connect()
	require.True(t, fs.IsConnected())

	type result struct {
		data     string
		readErr  error
		info     file.FileInfo
		statErr  error
		entries  []file.FileInfo
		entryErr error
	}

	results := make([]result, workers)

	finishWithin(t, 20*time.Second, func(require.TestingT) {
		var wg sync.WaitGroup

		for i := range workers {
			name := fmt.Sprintf("f%02d.txt", i)

			wg.Go(func() { results[i].data, results[i].readErr = readFTPFile(fs, name) })
			wg.Go(func() { results[i].info, results[i].statErr = fs.Stat(name) })
			wg.Go(func() { results[i].entries, results[i].entryErr = fs.ReadDir(".") })
		}

		wg.Wait()
	})

	for i, res := range results {
		require.NoError(t, res.readErr, "Open/ReadAll/Close f%02d.txt", i)
		assert.Equal(t, fmt.Sprintf("content-%02d", i), res.data)

		require.NoError(t, res.statErr, "Stat f%02d.txt", i)
		assert.Equal(t, int64(10), res.info.Size())

		require.NoError(t, res.entryErr, "ReadDir #%d", i)
		assert.Len(t, res.entries, workers)
	}
}

// newDirTestFS returns a connected FTP file system rooted at remoteDir on a test server.
// When remoteDir is "/base", the directory is created under the server root first.
func newDirTestFS(t *testing.T, remoteDir string) (fs *fileSystem, root string) {
	t.Helper()

	server, tmpDir, cleanup := setupTestFTPServer(t)
	t.Cleanup(cleanup)

	root = tmpDir

	if remoteDir != "" {
		root = filepath.Join(tmpDir, remoteDir)
		require.NoError(t, os.MkdirAll(root, 0o700))
	}

	cfg := getTestConfig(server.Port)
	cfg.RemoteDir = remoteDir

	adapter := &storageAdapter{cfg: cfg}
	require.NoError(t, adapter.Connect(t.Context()))

	fs = &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider:     adapter,
		Location:     "test",
		ProviderName: "FTP",
	}}

	return fs, root
}

func requireDir(t *testing.T, p string) {
	t.Helper()

	info, err := os.Stat(p)
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "%s should be a directory", p)
}

func TestFileSystem_Mkdir_CreatesDirectory(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, fs.Mkdir("reports", os.ModePerm))

	requireDir(t, filepath.Join(root, "reports"))
}

func TestFileSystem_Mkdir_RootRemoteDir(t *testing.T) {
	fs, root := newDirTestFS(t, "")

	require.NoError(t, fs.Mkdir("reports", os.ModePerm))

	requireDir(t, filepath.Join(root, "reports"))
}

func TestFileSystem_Mkdir_ExistingDirectory(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, os.Mkdir(filepath.Join(root, "reports"), 0o700))

	require.NoError(t, fs.Mkdir("reports", os.ModePerm))
	require.NoError(t, fs.Mkdir("reports/", os.ModePerm))

	requireDir(t, filepath.Join(root, "reports"))
}

func TestFileSystem_Mkdir_ExistingFile(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	createTestFile(t, root, "reports", []byte("data"))

	require.ErrorIs(t, fs.Mkdir("reports", os.ModePerm), errNotADirectory)

	info, err := os.Stat(filepath.Join(root, "reports"))
	require.NoError(t, err)
	assert.False(t, info.IsDir())
}

func TestFileSystem_Mkdir_EmptyName(t *testing.T) {
	fs, _ := newDirTestFS(t, "/base")

	require.Error(t, fs.Mkdir("", os.ModePerm))
	require.Error(t, fs.MkdirAll("", os.ModePerm))
}

func TestFileSystem_Mkdir_NotConnected(t *testing.T) {
	fs := &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider:     &storageAdapter{cfg: &Config{}},
		ProviderName: "FTP",
	}}

	require.ErrorIs(t, fs.Mkdir("reports", os.ModePerm), errFTPClientNotInitialized)
	require.ErrorIs(t, fs.MkdirAll("a/b", os.ModePerm), errFTPClientNotInitialized)
}

func TestFileSystem_Mkdir_InvalidProvider(t *testing.T) {
	fs := &fileSystem{CommonFileSystem: &file.CommonFileSystem{ProviderName: "FTP"}}

	require.ErrorIs(t, fs.Mkdir("reports", os.ModePerm), errInvalidProvider)
	require.ErrorIs(t, fs.MkdirAll("a/b", os.ModePerm), errInvalidProvider)
}

func TestFileSystem_MkdirAll_Nested(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, fs.MkdirAll("a/b/c", os.ModePerm))

	requireDir(t, filepath.Join(root, "a"))
	requireDir(t, filepath.Join(root, "a", "b"))
	requireDir(t, filepath.Join(root, "a", "b", "c"))
}

func TestFileSystem_MkdirAll_RootRemoteDir(t *testing.T) {
	fs, root := newDirTestFS(t, "")

	require.NoError(t, fs.MkdirAll("/a/b/", os.ModePerm))

	requireDir(t, filepath.Join(root, "a", "b"))
}

func TestFileSystem_MkdirAll_ExistingParents(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, os.Mkdir(filepath.Join(root, "a"), 0o700))

	require.NoError(t, fs.MkdirAll("a/b", os.ModePerm))
	require.NoError(t, fs.MkdirAll("a/b", os.ModePerm))

	requireDir(t, filepath.Join(root, "a", "b"))
}

func TestFileSystem_MkdirAll_FileInPath(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	createTestFile(t, root, "a", []byte("data"))

	require.ErrorIs(t, fs.MkdirAll("a/b", os.ModePerm), errNotADirectory)
}

func TestFileSystem_MkdirAll_NoComponents(t *testing.T) {
	fs, _ := newDirTestFS(t, "/base")

	require.NoError(t, fs.MkdirAll("/", os.ModePerm))
}

func TestFileSystem_Stat_NonEmptyDirectory(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, os.Mkdir(filepath.Join(root, "logs"), 0o700))
	createTestFile(t, root, "logs/app.log", make([]byte, 1200))

	info, err := fs.Stat("logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.NotEqual(t, int64(1200), info.Size())
	// The server does not advertise MDTM, and the folder is found with CWD, which gives no time.
	assert.True(t, info.ModTime().IsZero())
}

func TestFileSystem_Stat_EmptyDirectory(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, os.Mkdir(filepath.Join(root, "empty"), 0o700))

	info, err := fs.Stat("empty")

	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

func TestFileSystem_Stat_DirHoldingSameNameFile(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, os.Mkdir(filepath.Join(root, "logs"), 0o700))
	createTestFile(t, root, "logs/logs", []byte("x"))

	info, err := fs.Stat("logs")

	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

func TestFileSystem_Stat_FileAndMissing(t *testing.T) {
	fs, root := newDirTestFS(t, "/base")

	require.NoError(t, os.Mkdir(filepath.Join(root, "logs"), 0o700))
	createTestFile(t, root, "logs/app.log", make([]byte, 1200))

	info, err := fs.Stat("logs/app.log")

	require.NoError(t, err)
	assert.False(t, info.IsDir())
	assert.Equal(t, int64(1200), info.Size())
	assert.Equal(t, "logs/app.log", info.Name())

	_, err = fs.Stat("nope")
	require.ErrorIs(t, err, file.ErrFileNotFound)

	_, err = fs.Stat("logs/nope")
	require.ErrorIs(t, err, file.ErrFileNotFound)
}

// startRecordingFTPServer starts a server that logs in any user and answers MKD with 257. It
// returns the port and a function that reads the MKD arguments received so far.
func startRecordingFTPServer(t *testing.T) (port int, mkdArgs func() []string) {
	t.Helper()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu   sync.Mutex
		args []string
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go serveRecordingFTP(conn, &mu, &args)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)

	return addr.Port, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), args...)
	}
}

func serveRecordingFTP(conn net.Conn, mu *sync.Mutex, args *[]string) {
	defer conn.Close()

	_, _ = io.WriteString(conn, "220 ready\r\n")

	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		verb, arg, _ := strings.Cut(lines.Text(), " ")

		switch verb {
		case "QUIT":
			_, _ = io.WriteString(conn, "221 bye\r\n")

			return
		case "USER":
			_, _ = io.WriteString(conn, "230 logged in\r\n")
		case "TYPE":
			_, _ = io.WriteString(conn, "200 binary\r\n")
		case "MKD":
			mu.Lock()

			*args = append(*args, arg)

			mu.Unlock()

			_, _ = io.WriteString(conn, "257 created\r\n")
		default:
			_, _ = io.WriteString(conn, "502 not implemented\r\n")
		}
	}
}

// newRecordingFS returns a file system on a recording server and the reader of its MKD arguments.
func newRecordingFS(t *testing.T, remoteDir string) (fs *fileSystem, mkdArgs func() []string) {
	t.Helper()

	port, mkdArgs := startRecordingFTPServer(t)

	cfg := getTestConfig(port)
	cfg.RemoteDir = remoteDir

	adapter := &storageAdapter{cfg: cfg}
	require.NoError(t, adapter.Connect(t.Context()))

	return &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider:     adapter,
		Location:     "test",
		ProviderName: "FTP",
	}}, mkdArgs
}

func TestFileSystem_Mkdir_SendsCleanedPath(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"dot and trailing slash", "a/./b/", "a/b"},
		{"double slash and parent", "a//b/../c", "a/c"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fs, mkdArgs := newRecordingFS(t, "")

			require.NoError(t, fs.Mkdir(tc.in, os.ModePerm))

			assert.Equal(t, []string{tc.want}, mkdArgs())
		})
	}
}

func TestFileSystem_MkdirAll_SendsEachComponentOnce(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"dot and parent components are skipped", "a/./b/../c/", []string{"a", "a/b", "a/b/c"}},
		{"empty components are skipped", "a//b//", []string{"a", "a/b"}},
		{"repeated leading slashes keep one", "//a//b//", []string{"/a", "/a/b"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fs, mkdArgs := newRecordingFS(t, "")

			require.NoError(t, fs.MkdirAll(tc.in, os.ModePerm))

			assert.Equal(t, tc.want, mkdArgs())
		})
	}
}

// Every other operation hands a name to the server as buildPath makes it: a leading slash is
// kept, and with a RemoteDir it is joined under it. Mkdir and MkdirAll must do the same.
func TestFileSystem_Mkdir_LeadingSlashMatchesBuildPath(t *testing.T) {
	tests := []struct {
		remoteDir string
		wantMkdir string
		wantAll   []string
	}{
		{"", "/abs", []string{"/abs", "/abs/q"}},
		{"/base", "/base/abs", []string{"/base/abs", "/base/abs/q"}},
	}

	for _, tc := range tests {
		t.Run("remote dir "+tc.remoteDir, func(t *testing.T) {
			fs, mkdArgs := newRecordingFS(t, tc.remoteDir)

			require.NoError(t, fs.Mkdir("/abs", os.ModePerm))
			assert.Equal(t, []string{tc.wantMkdir}, mkdArgs())

			fs, mkdArgs = newRecordingFS(t, tc.remoteDir)

			require.NoError(t, fs.MkdirAll("/abs/q", os.ModePerm))
			assert.Equal(t, tc.wantAll, mkdArgs())
		})
	}
}

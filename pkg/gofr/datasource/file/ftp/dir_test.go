package ftp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/datasource/file"
)

const (
	fakeFeatMLST   = "211-Features:\r\n MLST type*;size*;modify*;\r\n211 End"
	fakeMLSTLogs   = "250-Listing\r\n Type=dir;Size=4096;Modify=20240102030405; logs\r\n250 End"
	fakeMLSTAppLog = "250-Listing\r\n Type=file;Size=12;Modify=20240102030405; app.log\r\n250 End"
)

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

	require.Error(t, fs.Mkdir("reports", os.ModePerm))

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

	require.Error(t, fs.MkdirAll("a/b", os.ModePerm))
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
	assert.False(t, info.ModTime().IsZero())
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

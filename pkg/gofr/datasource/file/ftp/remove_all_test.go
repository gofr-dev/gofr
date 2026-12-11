package ftp

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gofr.dev/pkg/gofr/datasource/file"
)

// newRemoveAllFS returns a connected FTP file system backed by the in-process server, plus the
// directory the server serves.
func newRemoveAllFS(t *testing.T) (*fileSystem, *storageAdapter, string) {
	t.Helper()

	server, dir, cleanup := setupTestFTPServer(t)
	t.Cleanup(cleanup)

	adapter := &storageAdapter{cfg: getTestConfig(server.Port)}
	require.NoError(t, adapter.Connect(context.Background()))

	fs := &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider: adapter, Location: "test", ProviderName: "FTP",
	}}

	return fs, adapter, dir
}

func mkHostDir(t *testing.T, dir, name string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
}

func TestRemoveAll_NestedTree(t *testing.T) {
	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "logs/2025/q1")
	createTestFile(t, dir, "logs/a.txt", []byte("a"))
	createTestFile(t, dir, "logs/2025/b.txt", []byte("b"))
	createTestFile(t, dir, "logs/2025/q1/c.txt", []byte("c"))

	require.NoError(t, fs.RemoveAll("logs"))

	_, err := os.Stat(filepath.Join(dir, "logs"))
	assert.True(t, os.IsNotExist(err), "logs must be gone, got %v", err)
}

func TestRemoveAll_EmptyDir(t *testing.T) {
	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "logs")

	require.NoError(t, fs.RemoveAll("logs"))

	_, err := os.Stat(filepath.Join(dir, "logs"))
	assert.True(t, os.IsNotExist(err), "logs must be gone, got %v", err)
}

func TestRemoveAll_File(t *testing.T) {
	fs, _, dir := newRemoveAllFS(t)

	createTestFile(t, dir, "f.txt", []byte("x"))

	require.NoError(t, fs.RemoveAll("f.txt"))

	_, err := os.Stat(filepath.Join(dir, "f.txt"))
	assert.True(t, os.IsNotExist(err), "f.txt must be gone, got %v", err)
}

func TestRemoveAll_RootEmptiesButKeeps(t *testing.T) {
	for _, root := range []string{"", ".", "/"} {
		t.Run("root "+root, func(t *testing.T) {
			fs, _, dir := newRemoveAllFS(t)

			mkHostDir(t, dir, "d")
			createTestFile(t, dir, "a.txt", []byte("a"))
			createTestFile(t, dir, "d/b.txt", []byte("b"))

			require.NoError(t, fs.RemoveAll(root))

			entries, err := os.ReadDir(dir)
			require.NoError(t, err, "the server directory must still exist")
			assert.Empty(t, entries)
		})
	}
}

func TestRemoveAll_KeepsWorkingDir(t *testing.T) {
	fs, adapter, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "a/logs")
	createTestFile(t, dir, "a/logs/x.txt", []byte("x"))
	createTestFile(t, dir, "a/keep.txt", []byte("keep"))

	conn, err := adapter.serverConn()
	require.NoError(t, err)

	before, err := conn.CurrentDir()
	require.NoError(t, err)

	require.NoError(t, fs.RemoveAll("a/logs"))

	_, err = os.Stat(filepath.Join(dir, "a", "logs"))
	assert.True(t, os.IsNotExist(err), "a/logs must be gone, got %v", err)

	after, err := conn.CurrentDir()
	require.NoError(t, err)
	assert.Equal(t, before, after, "RemoveAll must not change the working directory")

	r, err := adapter.NewReader(context.Background(), "a/keep.txt")
	require.NoError(t, err)

	defer r.Close()

	data, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))
}

func TestRemoveAll_ParentEscapeRefused(t *testing.T) {
	fs, _, dir := newRemoveAllFS(t)

	createTestFile(t, dir, "keep.txt", []byte("k"))

	for _, p := range []string{"..", "../x", "a/../../x"} {
		require.ErrorIs(t, fs.RemoveAll(p), errPathOutsideRoot, p)
	}

	_, err := os.Stat(filepath.Join(dir, "keep.txt"))
	require.NoError(t, err, "no file may be deleted")
}

func TestRemoveAll_SiblingsUntouched(t *testing.T) {
	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "logs")
	mkHostDir(t, dir, "logs-archive")
	createTestFile(t, dir, "logs/a.txt", []byte("a"))
	createTestFile(t, dir, "logs-archive/b.txt", []byte("b"))
	createTestFile(t, dir, "logs.txt", []byte("c"))

	require.NoError(t, fs.RemoveAll("logs"))

	for _, p := range []string{"logs-archive/b.txt", "logs.txt"} {
		_, err := os.Stat(filepath.Join(dir, p))
		require.NoError(t, err, p)
	}
}

func TestRemoveAll_MissingPath(t *testing.T) {
	fs, _, _ := newRemoveAllFS(t)

	require.NoError(t, fs.RemoveAll("nope"))
}

func TestRemoveAll_NotConnected(t *testing.T) {
	adapter := &storageAdapter{cfg: getTestConfig(21)}
	fs := &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider: adapter, Location: "test", ProviderName: "FTP",
	}}

	require.ErrorIs(t, fs.RemoveAll("x"), errFTPClientNotInitialized)
}

// A read-only directory makes DELE and RMD fail with 550. Old code treated every 550 as "not
// found" (removeEntry, and the final RemoveDir in removePath), so RemoveAll returned nil while
// the tree remained.
func TestRemoveAll_DeleteFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "ro")
	createTestFile(t, dir, "ro/f.txt", []byte("x"))
	require.NoError(t, os.Chmod(filepath.Join(dir, "ro"), 0o555))

	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "ro"), 0o755) })

	require.ErrorIs(t, fs.RemoveAll("ro"), errFailedToDeleteObject)

	_, err := os.Stat(filepath.Join(dir, "ro", "f.txt"))
	require.NoError(t, err, "the file must still be there")
}

// The same failure one level down, through the walk's removeEntry.
func TestRemoveAll_NestedDeleteFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "top/ro")
	createTestFile(t, dir, "top/ro/f.txt", []byte("x"))
	require.NoError(t, os.Chmod(filepath.Join(dir, "top", "ro"), 0o555))

	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "top", "ro"), 0o755) })

	require.ErrorIs(t, fs.RemoveAll("top"), errFailedToDeleteObject)
}

// With RemoteDir "/", the root case must act on the login directory like every other
// operation, and a named path must resolve against it.
func TestRemoveAll_RemoteDirSlash(t *testing.T) {
	fs, adapter, dir := newRemoveAllFS(t)
	adapter.cfg.RemoteDir = "/"

	mkHostDir(t, dir, "d")
	createTestFile(t, dir, "d/b.txt", []byte("b"))
	createTestFile(t, dir, "a.txt", []byte("a"))

	require.NoError(t, fs.RemoveAll("d"))

	_, err := os.Stat(filepath.Join(dir, "d"))
	assert.True(t, os.IsNotExist(err), "d must be gone, got %v", err)

	require.NoError(t, fs.RemoveAll(""))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// With RemoteDir "/", the root case must walk the login directory ("."), not the server's real
// root "/". The login directory is moved into a subdirectory of the server root, so listing "/"
// would delete outside.txt and the subdirectory itself.
func TestRemoveAll_RemoteDirSlashStaysInLoginDir(t *testing.T) {
	fs, adapter, dir := newRemoveAllFS(t)
	adapter.cfg.RemoteDir = "/"

	mkHostDir(t, dir, "login/d")
	createTestFile(t, dir, "login/d/b.txt", []byte("b"))
	createTestFile(t, dir, "login/a.txt", []byte("a"))
	createTestFile(t, dir, "outside.txt", []byte("o"))

	conn, err := adapter.serverConn()
	require.NoError(t, err)
	require.NoError(t, conn.ChangeDir("login"))

	require.NoError(t, fs.RemoveAll(""))

	_, err = os.Stat(filepath.Join(dir, "outside.txt"))
	require.NoError(t, err, "a file outside the login directory must stay")

	entries, err := os.ReadDir(filepath.Join(dir, "login"))
	require.NoError(t, err, "the login directory must still exist")
	assert.Empty(t, entries)
}

// The root walk has no final RMD to re-report a failure, so removeEntry's own error is what
// makes RemoveAll("") fail when a nested entry cannot be deleted.
func TestRemoveAll_RootNestedDeleteFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "top/ro")
	createTestFile(t, dir, "top/ro/f.txt", []byte("x"))
	require.NoError(t, os.Chmod(filepath.Join(dir, "top", "ro"), 0o555))

	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "top", "ro"), 0o755) })

	require.ErrorIs(t, fs.RemoveAll(""), errFailedToDeleteObject)

	_, err := os.Stat(filepath.Join(dir, "top", "ro", "f.txt"))
	require.NoError(t, err, "the file must still be there")
}

// RemoveAll and Stat share one control connection, so they must not interleave commands.
// Meant for the race detector: without the cmdMu hold in removeAll the two goroutines use the
// connection at once.
func TestRemoveAll_ConcurrentWithStat(t *testing.T) {
	fs, adapter, dir := newRemoveAllFS(t)

	for i := range 20 {
		mkHostDir(t, dir, fmt.Sprintf("logs/d%d", i))
		createTestFile(t, dir, fmt.Sprintf("logs/d%d/f.txt", i), []byte("x"))
	}

	createTestFile(t, dir, "keep.txt", []byte("k"))

	var wg sync.WaitGroup

	wg.Add(2)

	go func() {
		defer wg.Done()

		assert.NoError(t, fs.RemoveAll("logs"))
	}()

	go func() {
		defer wg.Done()

		for range 20 {
			_, err := adapter.StatObject(context.Background(), "keep.txt")
			assert.NoError(t, err)
		}
	}()

	wg.Wait()

	_, err := os.Stat(filepath.Join(dir, "logs"))
	assert.True(t, os.IsNotExist(err), "logs must be gone, got %v", err)
}

func TestRemoveAll_InvalidProvider(t *testing.T) {
	fs := &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider: nil, Location: "test", ProviderName: "FTP",
	}}

	require.ErrorIs(t, fs.RemoveAll("x"), errInvalidProvider)
}

// A dropped connection is a network error, not a server reply, so it must surface as an error
// from the DELE attempt, the listing at the root and the existence check.
func TestRemoveAll_ConnectionLost(t *testing.T) {
	fs, adapter, dir := newRemoveAllFS(t)

	createTestFile(t, dir, "f.txt", []byte("x"))

	conn, err := adapter.serverConn()
	require.NoError(t, err)

	require.NoError(t, conn.Quit())

	require.ErrorIs(t, fs.RemoveAll("f.txt"), errFailedToDeleteObject)
	require.ErrorIs(t, fs.RemoveAll(""), errFailedToListObjects)
	assert.True(t, entryExists(conn, "f.txt"), "an unverifiable listing counts as existing")

	_, err = os.Stat(filepath.Join(dir, "f.txt"))
	require.NoError(t, err, "the file must still be there")
}

// An empty directory inside a read-only parent: DELE and the listing work, RMD fails with 550
// and the entry is still listed, so the failure must be reported.
func TestRemoveAll_RemoveDirFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "ro/empty")
	require.NoError(t, os.Chmod(filepath.Join(dir, "ro"), 0o555))

	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "ro"), 0o755) })

	require.ErrorIs(t, fs.RemoveAll("ro/empty"), errFailedToDeleteObject)

	_, err := os.Stat(filepath.Join(dir, "ro", "empty"))
	require.NoError(t, err, "the directory must still be there")
}

// With a real RemoteDir, only that directory is touched: its contents go, it stays, and
// files outside it stay.
func TestRemoveAll_RemoteDir(t *testing.T) {
	for _, target := range []string{"", ".", "logs"} {
		t.Run("target "+target, func(t *testing.T) {
			fs, adapter, dir := newRemoveAllFS(t)
			adapter.cfg.RemoteDir = "/store"

			mkHostDir(t, dir, "store/logs/old")
			createTestFile(t, dir, "store/logs/old/c.txt", []byte("c"))
			createTestFile(t, dir, "store/a.txt", []byte("a"))
			createTestFile(t, dir, "outside.txt", []byte("o"))

			require.NoError(t, fs.RemoveAll(target))

			_, err := os.Stat(filepath.Join(dir, "outside.txt"))
			require.NoError(t, err, "a file outside RemoteDir must stay")

			_, err = os.Stat(filepath.Join(dir, "store", "logs"))
			assert.True(t, os.IsNotExist(err), "logs must be gone, got %v", err)

			_, err = os.Stat(filepath.Join(dir, "store"))
			require.NoError(t, err, "RemoteDir itself must stay")
		})
	}
}

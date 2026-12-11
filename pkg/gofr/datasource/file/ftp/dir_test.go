package ftp

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// startFakeListFTPServer starts a server without MLST that answers LIST over a passive data
// connection. lists maps the LIST argument ("" for the working directory) to the listing; a
// path not in lists gets a 550 reply.
func startFakeListFTPServer(t *testing.T, lists map[string]string) int {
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

			go serveFakeListFTP(t, conn, lists)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)

	return addr.Port
}

func serveFakeListFTP(t *testing.T, conn net.Conn, lists map[string]string) {
	t.Helper()

	defer conn.Close()

	_, _ = io.WriteString(conn, "220 ready\r\n")

	var data net.Listener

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
		case "EPSV":
			data = openFakeDataListener(t, conn)
		case "LIST":
			serveFakeList(conn, data, lists, arg)

			data = nil
		default:
			_, _ = io.WriteString(conn, "502 not implemented\r\n")
		}
	}
}

func openFakeDataListener(t *testing.T, conn net.Conn) net.Listener {
	t.Helper()

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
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

// A hidden dot-directory lists its children, which must not be mistaken for the directory.
func TestStorageAdapter_StatObject_HiddenDotDirIsNotItsChild(t *testing.T) {
	port := startFakeListFTPServer(t, map[string]string{
		"":       "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
		".cache": "-rw-r--r--   1 u g    5 Jan  2 03:04 blob\r\n",
		".none":  "",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	for _, name := range []string{".cache", ".none", ".missing"} {
		info, err := adapter.StatObject(t.Context(), name)

		require.ErrorIs(t, err, errObjectNotFound, name)
		assert.Nil(t, info, name)
	}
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
		{"empty components are skipped", "//a//b//", []string{"a", "a/b"}},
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

// The root is listed with a bare LIST. Sent as "LIST /", the request would get a 550 from a
// server whose only listing is the working directory.
func TestStorageAdapter_StatObject_RootSlashListsWorkingDirectory(t *testing.T) {
	port := startFakeListFTPServer(t, map[string]string{
		"": "-rw-r--r--   1 u g   12 Jan  2 03:04 app.log\r\n",
	})

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	info, err := adapter.StatObject(t.Context(), "/")

	require.NoError(t, err)
	assert.True(t, info.IsDir)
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

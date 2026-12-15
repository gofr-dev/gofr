package ftp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	for _, root := range []string{".", "/"} {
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

	require.NoError(t, fs.RemoveAll("."))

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

	require.NoError(t, fs.RemoveAll("."))

	_, err = os.Stat(filepath.Join(dir, "outside.txt"))
	require.NoError(t, err, "a file outside the login directory must stay")

	entries, err := os.ReadDir(filepath.Join(dir, "login"))
	require.NoError(t, err, "the login directory must still exist")
	assert.Empty(t, entries)
}

// The root walk has no final RMD to re-report a failure, so removeEntry's own error is what
// makes RemoveAll(".") fail when a nested entry cannot be deleted.
func TestRemoveAll_RootNestedDeleteFailureIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "top/ro")
	createTestFile(t, dir, "top/ro/f.txt", []byte("x"))
	require.NoError(t, os.Chmod(filepath.Join(dir, "top", "ro"), 0o555))

	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "top", "ro"), 0o755) })

	require.ErrorIs(t, fs.RemoveAll("."), errFailedToDeleteObject)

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
	// The walk lists on a connection of its own, so the lost shared one fails the delete.
	require.ErrorIs(t, fs.RemoveAll("."), errFailedToDeleteObject)

	lost := &treeRemover{conn: conn, tried: true}
	assert.True(t, lost.entryExists("f.txt"), "an unverifiable listing counts as existing")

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
	for _, target := range []string{".", "/", "logs"} {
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

// RemoveAll("") deletes nothing, as the local provider does; only "." or "/" empties the store.
func TestRemoveAll_EmptyNameIsNoop(t *testing.T) {
	fs, _, dir := newRemoveAllFS(t)

	mkHostDir(t, dir, "d")
	createTestFile(t, dir, "a.txt", []byte("a"))
	createTestFile(t, dir, "d/b.txt", []byte("b"))

	require.NoError(t, fs.RemoveAll("."))

	_, err := os.Stat(filepath.Join(dir, "a.txt"))
	require.NoError(t, err, "a top-level file must stay")

	_, err = os.Stat(filepath.Join(dir, "d", "b.txt"))
	require.NoError(t, err, "a nested file must stay")
}

// fakeTreeServer is an FTP server without MLST over an in-memory tree. Like vsftpd it hides
// dot-entries from LIST unless the request is LIST -a, and it fails DELE and RMD for the paths
// in refuse. A server started with noHiddenList answers LIST -a with a 550 reply.
type fakeTreeServer struct {
	mu           sync.Mutex
	tree         map[string]bool // path -> is a directory
	refuse       map[string]bool
	lists        []string // the argument of every LIST, in order
	noHiddenList atomic.Bool
	// emptyHiddenList makes LIST -a succeed with an empty listing, like a server that takes
	// "-a dir" as a path. conns counts the control connections accepted.
	emptyHiddenList atomic.Bool
	conns           atomic.Int32
}

func startFakeTreeServer(t *testing.T, tree map[string]bool, refuse ...string) (srv *fakeTreeServer, port int) {
	t.Helper()

	srv = &fakeTreeServer{tree: tree, refuse: map[string]bool{}}
	for _, p := range refuse {
		srv.refuse[p] = true
	}

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			srv.conns.Add(1)

			go srv.serve(t, conn)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)

	return srv, addr.Port
}

func (s *fakeTreeServer) serve(t *testing.T, conn net.Conn) {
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
			data = openTreeDataListener(t, conn)
		case "LIST":
			s.serveList(conn, data, arg)

			data = nil
		case "DELE":
			s.remove(conn, arg, false)
		case "RMD":
			s.remove(conn, arg, true)
		default:
			_, _ = io.WriteString(conn, "502 not implemented\r\n")
		}
	}
}

func (s *fakeTreeServer) serveList(conn net.Conn, data net.Listener, arg string) {
	s.mu.Lock()
	s.lists = append(s.lists, arg)
	s.mu.Unlock()

	hidden := arg == "-a" || strings.HasPrefix(arg, "-a ")
	dir := strings.TrimSpace(strings.TrimPrefix(arg, "-a"))

	if dir == "" {
		dir = "."
	}

	s.mu.Lock()
	listing, found := s.listing(dir, hidden)
	s.mu.Unlock()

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

	if hidden && s.emptyHiddenList.Load() {
		listing = ""
	}

	if !found || (hidden && s.noHiddenList.Load()) {
		_ = dc.Close()
		_, _ = io.WriteString(conn, "550 No such file or directory\r\n")

		return
	}

	_, _ = io.WriteString(conn, "150 listing\r\n")
	_, _ = io.WriteString(dc, listing)
	_ = dc.Close()
	_, _ = io.WriteString(conn, "226 done\r\n")
}

// openTreeDataListener answers EPSV with a listener for the next data transfer.
func openTreeDataListener(t *testing.T, conn net.Conn) net.Listener {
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

// listing returns the LIST lines of dir. The caller holds mu.
func (s *fakeTreeServer) listing(dir string, hidden bool) (string, bool) {
	if dir != "." && !s.tree[dir] {
		return "", false
	}

	var b strings.Builder

	if hidden {
		b.WriteString("drwxr-xr-x   2 u g 4096 Jan  2 03:04 .\r\ndrwxr-xr-x   2 u g 4096 Jan  2 03:04 ..\r\n")
	}

	for p, isDir := range s.tree {
		name := path.Base(p)
		if path.Dir(p) != dir || (strings.HasPrefix(name, ".") && !hidden) {
			continue
		}

		mode := "-rw-r--r--"
		if isDir {
			mode = "drwxr-xr-x"
		}

		fmt.Fprintf(&b, "%s   1 u g   12 Jan  2 03:04 %s\r\n", mode, name)
	}

	return b.String(), true
}

func (s *fakeTreeServer) remove(conn net.Conn, p string, isDir bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	reply := "250 done\r\n"

	switch dir, ok := s.tree[p]; {
	case !ok, dir != isDir, s.refuse[p], isDir && s.hasChildren(p):
		reply = "550 Delete operation failed.\r\n"
	default:
		delete(s.tree, p)
	}

	_, _ = io.WriteString(conn, reply)
}

func (s *fakeTreeServer) hasChildren(dir string) bool {
	for p := range s.tree {
		if path.Dir(p) == dir {
			return true
		}
	}

	return false
}

func (s *fakeTreeServer) listArgs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.lists...)
}

func (s *fakeTreeServer) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]string, 0, len(s.tree))
	for p := range s.tree {
		out = append(out, p)
	}

	sort.Strings(out)

	return out
}

func newFakeTreeFS(t *testing.T, port int) *fileSystem {
	t.Helper()

	adapter := &storageAdapter{cfg: getTestConfig(port)}
	require.NoError(t, adapter.Connect(t.Context()))

	return &fileSystem{CommonFileSystem: &file.CommonFileSystem{
		Provider: adapter, Location: "test", ProviderName: "FTP",
	}}
}

// vsftpd leaves dot-entries out of LIST, so the walk lists with LIST -a and skips "." and "..".
// Without that, RMD of logs fails with 550 and part of the tree is left behind.
func TestRemoveAll_DeletesHiddenEntries(t *testing.T) {
	srv, port := startFakeTreeServer(t, map[string]bool{
		"logs": true, "logs/a.txt": false, "logs/.env": false,
		"logs/.git": true, "logs/.git/HEAD": false, "logs/sub": true, "logs/sub/.keep": false,
		"other.txt": false,
	})

	fs := newFakeTreeFS(t, port)

	require.NoError(t, fs.RemoveAll("logs"))

	assert.Equal(t, []string{"other.txt"}, srv.paths())
}

// A failed delete does not stop the walk: the siblings are deleted too and the error is still
// returned.
func TestRemoveAll_CarriesOnAfterFailure(t *testing.T) {
	srv, port := startFakeTreeServer(t, map[string]bool{
		"logs": true, "logs/a.txt": false, "logs/b.txt": false, "logs/.env": false,
		"logs/bad": true, "logs/bad/f.txt": false, "logs/bad/g.txt": false,
		"logs/z": true, "logs/z/c.txt": false,
	}, "logs/a.txt", "logs/bad/f.txt")

	fs := newFakeTreeFS(t, port)

	require.ErrorIs(t, fs.RemoveAll("logs"), errFailedToDeleteObject)

	// Everything that could be deleted is gone; what is left is the refused files and the
	// directories that still hold them.
	assert.Equal(t, []string{"logs", "logs/a.txt", "logs/bad", "logs/bad/f.txt"}, srv.paths())
}

// LIST -a is only for the walk: it is not set on the shared connection, so listings of the
// file system do not start to show dotfiles, and a server that refuses LIST -a still gets its
// tree deleted through the plain listing.
func TestRemoveAll_HiddenListingStaysOnTheWalk(t *testing.T) {
	srv, port := startFakeTreeServer(t, map[string]bool{
		"logs": true, "logs/a.txt": false, "logs/.env": false,
	})

	fs := newFakeTreeFS(t, port)
	adapter, ok := fs.Provider.(*storageAdapter)
	require.True(t, ok)

	_, _, err := adapter.ListDir(t.Context(), "logs")
	require.NoError(t, err)

	assert.Equal(t, []string{"logs"}, srv.listArgs(), "ListDir must use the plain LIST")

	srv.noHiddenList.Store(true)

	require.Error(t, fs.RemoveAll("logs"), "the dotfile cannot be seen without LIST -a, so RMD fails")

	assert.Equal(t, []string{"logs", "logs/.env"}, srv.paths())
	assert.Contains(t, srv.listArgs(), "-a logs")
	assert.Contains(t, srv.listArgs(), "logs", "a refused LIST -a falls back to the plain listing")
}

// A server that takes "-a logs" as a path answers with success and an empty listing, so the
// walk uses the plain listing when the hidden one is empty.
func TestRemoveAll_EmptyHiddenListingFallsBackToPlain(t *testing.T) {
	srv, port := startFakeTreeServer(t, map[string]bool{
		"logs": true, "logs/a.txt": false, "logs/sub": true, "logs/sub/b.txt": false,
	})
	srv.emptyHiddenList.Store(true)

	fs := newFakeTreeFS(t, port)

	require.NoError(t, fs.RemoveAll("logs"))

	assert.Empty(t, srv.paths())
	assert.Contains(t, srv.listArgs(), "-a logs")
	assert.Contains(t, srv.listArgs(), "logs")
}

// The listing connection is dialed on the first listing, so deleting one file opens none.
func TestRemoveAll_FileDoesNotDialListingConnection(t *testing.T) {
	srv, port := startFakeTreeServer(t, map[string]bool{"f.txt": false, "logs": true, "logs/a.txt": false})

	fs := newFakeTreeFS(t, port)

	require.NoError(t, fs.RemoveAll("f.txt"))
	assert.Equal(t, int32(1), srv.conns.Load(), "only the shared connection")

	require.NoError(t, fs.RemoveAll("logs"))
	assert.Equal(t, int32(2), srv.conns.Load(), "one listing connection for the whole walk")
}

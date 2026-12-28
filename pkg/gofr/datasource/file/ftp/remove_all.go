package ftp

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"path"
	"strings"
	"time"

	"github.com/jlaffaye/ftp"
	"gofr.dev/pkg/gofr/datasource/file"
)

var (
	errPathOutsideRoot = errors.New("path is outside the FTP root directory")
	errRemoveRoot      = errors.New("cannot remove the FTP root directory")
)

// RemoveAll deletes the file or directory at dirPath. A directory is deleted with everything
// under it: files with DELE and subdirectories with RMD, bottom-up. A missing path is not an
// error, and neither is an empty dirPath, for which nothing is deleted. The store root ("." or
// "/", in any spelling that cleans to one) is refused with an error, and nothing is deleted.
func (f *fileSystem) RemoveAll(dirPath string) error {
	var msg string

	st := file.StatusError
	startTime := time.Now()

	defer f.CommonFileSystem.Observe(file.OpRemoveAll, startTime, &st, &msg)

	// Like os.RemoveAll and the local store. It must not reach path.Clean, which turns "" into
	// ".", the store root.
	if dirPath == "" {
		st = file.StatusSuccess
		msg = "Empty path, nothing to delete"

		return nil
	}

	adapter, ok := f.CommonFileSystem.Provider.(*storageAdapter)
	if !ok {
		msg = errInvalidProvider.Error()

		return errInvalidProvider
	}

	if err := adapter.removeAll(context.Background(), dirPath); err != nil {
		msg = fmt.Sprintf("failed to remove %q: %v", dirPath, err)

		return err
	}

	st = file.StatusSuccess
	msg = fmt.Sprintf("Directory %q and all contents deleted successfully", dirPath)

	return nil
}

// removeAll deletes name and everything under it. It walks the tree by full path and never
// changes the connection's working directory, which later relative paths depend on. The whole
// walk runs under one cmdMu hold, so it calls the connections directly instead of s.list.
func (s *storageAdapter) removeAll(_ context.Context, name string) error {
	// Decide on the cleaned path, before any network call.
	rel := path.Clean(name)
	if rel == "." || rel == "/" {
		return fmt.Errorf("%w: %q", errRemoveRoot, name)
	}

	if rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%w: %q", errPathOutsideRoot, name)
	}

	conn, err := s.serverConn()
	if err != nil {
		return err
	}

	full := s.buildPath(rel)

	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	w := s.newTreeRemover(conn)
	defer w.close()

	return w.removePath(full)
}

// treeRemover deletes on the shared connection and lists with hidden entries. Some servers
// leave dot-entries out of a plain LIST (vsftpd by default), so the walk lists with LIST -a.
// That is a dial option of the connection and changes every listing on it, so it is set on a
// connection of its own that lives for one walk and never on the shared one.
type treeRemover struct {
	s    *storageAdapter
	conn *ftp.ServerConn

	// hidden is the listing connection, dialed on the first listing. tried is set once the
	// dial was attempted or is not wanted, so a walk dials at most once.
	hidden *ftp.ServerConn
	tried  bool
}

// newTreeRemover returns a remover for conn. A server with MLST already lists hidden entries
// with MLSD, so it needs no connection of its own.
func (s *storageAdapter) newTreeRemover(conn *ftp.ServerConn) *treeRemover {
	return &treeRemover{s: s, conn: conn, tried: conn.IsTimePreciseInList()}
}

// hiddenConn dials the listing connection on first use. A failed dial is not retried: the walk
// uses the plain listing of the shared connection, as before.
func (w *treeRemover) hiddenConn() *ftp.ServerConn {
	if !w.tried {
		w.tried = true

		if hidden, err := w.s.dialWith(ftp.DialWithForceListHidden(true)); err == nil {
			w.hidden = hidden
		}
	}

	return w.hidden
}

func (w *treeRemover) close() {
	if w.hidden != nil {
		_ = w.hidden.Quit()
	}
}

// list lists dir with hidden entries. The plain listing on the shared connection decides when
// the server answers LIST -a with an error (a refused -a often looks like a 550 "not found") or
// with nothing at all (a server that takes "-a dir" as a path lists an empty directory), so a
// setup that lists today still lists.
func (w *treeRemover) list(dir string) ([]*ftp.Entry, error) {
	hidden := w.hiddenConn()
	if hidden == nil {
		return w.conn.List(dir)
	}

	entries, err := hidden.List(dir)
	if err != nil && !isReplyError(err) {
		return entries, err
	}

	if err != nil || !hasChildren(entries) {
		return w.conn.List(dir)
	}

	return entries, nil
}

// hasChildren reports whether a listing holds an entry other than "." and "..".
func hasChildren(entries []*ftp.Entry) bool {
	for _, e := range entries {
		if !isDotEntry(e.Name) {
			return true
		}
	}

	return false
}

// isDotEntry reports whether name is the "." or ".." entry a LIST -a returns.
func isDotEntry(name string) bool {
	return name == "." || name == ".."
}

// removePath deletes a file, or a directory with its contents, at the full path.
func (w *treeRemover) removePath(full string) error {
	// A file is the cheap common case; a reply error means a directory or a missing path.
	if delErr := w.conn.Delete(full); delErr == nil {
		return nil
	} else if !isReplyError(delErr) {
		return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, full, delErr)
	}

	if treeErr := w.removeTree(full, true); treeErr != nil {
		return treeErr
	}

	rmErr := w.conn.RemoveDir(full)
	if rmErr == nil {
		return nil
	}

	// 550 is also the generic RMD failure (not empty, permission denied), so a failed RMD is
	// only fine when the path is confirmed gone: it was missing, or removed concurrently.
	if isReplyError(rmErr) && !w.entryExists(full) {
		return nil
	}

	return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, full, rmErr)
}

// entryExists reports whether the parent directory of full lists the base name. A listing that
// fails counts as existing, so an unverifiable removal is reported as an error.
func (w *treeRemover) entryExists(full string) bool {
	entries, err := w.list(path.Dir(full))
	if err != nil {
		return !isFTPNotFoundError(err)
	}

	for _, entry := range entries {
		if entry.Name == path.Base(full) {
			return true
		}
	}

	return false
}

// removeTree deletes everything under dir, leaving dir itself. When top is true a missing
// dir is not an error. A failure on one entry does not stop the walk: the siblings are still
// deleted and every failure is returned.
func (w *treeRemover) removeTree(dir string, top bool) error {
	entries, err := w.list(dir)
	if err != nil {
		if top && isFTPNotFoundError(err) {
			return nil
		}

		return fmt.Errorf("%w %q: %w", errFailedToListObjects, dir, err)
	}

	var errs []error

	for _, entry := range entries {
		if isDotEntry(entry.Name) {
			continue
		}

		if rmErr := w.removeEntry(path.Join(dir, entry.Name), entry.Type == ftp.EntryTypeFolder); rmErr != nil {
			errs = append(errs, rmErr)
		}
	}

	return errors.Join(errs...)
}

// removeEntry deletes one child: a folder with its contents, anything else with DELE.
func (w *treeRemover) removeEntry(child string, isFolder bool) error {
	var err error

	if isFolder {
		// A folder that still holds an entry that failed cannot be removed.
		if subErr := w.removeTree(child, false); subErr != nil {
			return subErr
		}

		err = w.conn.RemoveDir(child)
	} else {
		err = w.conn.Delete(child)
	}

	// Any failure on an entry that was just listed is an error: 550 also means permission denied
	// or not empty, so it cannot be read as "already gone".
	if err != nil {
		return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, child, err)
	}

	return nil
}

// isReplyError reports whether err is a reply from the FTP server, as opposed to a local
// network or dial error.
func isReplyError(err error) bool {
	var reply *textproto.Error

	return errors.As(err, &reply)
}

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

var errPathOutsideRoot = errors.New("path is outside the FTP root directory")

// RemoveAll deletes the file or directory at dirPath. A directory is deleted with everything
// under it: files with DELE and subdirectories with RMD, bottom-up. A missing path is not an
// error. RemoveAll on the store root ("", "." or "/") empties RemoteDir but keeps it.
func (f *fileSystem) RemoveAll(dirPath string) error {
	var msg string

	st := file.StatusError
	startTime := time.Now()

	defer f.CommonFileSystem.Observe(file.OpRemoveAll, startTime, &st, &msg)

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
// walk runs under one cmdMu hold, so it calls conn directly instead of s.list.
func (s *storageAdapter) removeAll(_ context.Context, name string) error {
	conn, err := s.serverConn()
	if err != nil {
		return err
	}

	rel := path.Clean(name)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%w: %q", errPathOutsideRoot, name)
	}

	full := s.buildPath(rel)

	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	if rel == "." || rel == "/" {
		// The root is emptied, never removed. "" and "/" both mean the login directory, as in
		// buildPath, so a RemoteDir of "/" never walks the server's real root.
		root := s.cfg.RemoteDir
		if root == "" || root == "/" {
			root = "."
		}

		return removeTree(conn, root, true)
	}

	return removePath(conn, full)
}

// removePath deletes a file, or a directory with its contents, at the full path.
func removePath(conn *ftp.ServerConn, full string) error {
	// A file is the cheap common case; a reply error means a directory or a missing path.
	if delErr := conn.Delete(full); delErr == nil {
		return nil
	} else if !isReplyError(delErr) {
		return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, full, delErr)
	}

	if treeErr := removeTree(conn, full, true); treeErr != nil {
		return treeErr
	}

	rmErr := conn.RemoveDir(full)
	if rmErr == nil {
		return nil
	}

	// 550 is also the generic RMD failure (not empty, permission denied), so a failed RMD is
	// only fine when the path is confirmed gone: it was missing, or removed concurrently.
	if isReplyError(rmErr) && !entryExists(conn, full) {
		return nil
	}

	return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, full, rmErr)
}

// entryExists reports whether the parent directory of full lists the base name. A listing that
// fails counts as existing, so an unverifiable removal is reported as an error.
func entryExists(conn *ftp.ServerConn, full string) bool {
	entries, err := conn.List(path.Dir(full))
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
// dir is not an error.
func removeTree(conn *ftp.ServerConn, dir string, top bool) error {
	entries, err := conn.List(dir)
	if err != nil {
		if top && isFTPNotFoundError(err) {
			return nil
		}

		return fmt.Errorf("%w %q: %w", errFailedToListObjects, dir, err)
	}

	for _, entry := range entries {
		if entry.Name == "." || entry.Name == ".." {
			continue
		}

		if rmErr := removeEntry(conn, path.Join(dir, entry.Name), entry.Type == ftp.EntryTypeFolder); rmErr != nil {
			return rmErr
		}
	}

	return nil
}

// removeEntry deletes one child: a folder with its contents, anything else with DELE.
func removeEntry(conn *ftp.ServerConn, child string, isFolder bool) error {
	var err error

	if isFolder {
		if subErr := removeTree(conn, child, false); subErr != nil {
			return subErr
		}

		err = conn.RemoveDir(child)
	} else {
		err = conn.Delete(child)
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

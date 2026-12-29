package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"time"

	"gofr.dev/pkg/gofr/datasource/file"
)

// S3File is the handle returned by Open, OpenFile, Create and CreateWithOptions.
//
// It wraps the shared file.CommonFile. A handle from Open or OpenFile is also writable, as in
// earlier releases: every Write and WriteAt replaces the object at once (see Write). A handle
// from Create or CreateWithOptions streams its writes as a multipart upload and is unchanged.
//
//nolint:revive // s3.S3File is repetitive, but it is an existing exported name.
type S3File struct {
	*file.CommonFile

	// fs is set only on a handle from Open, which can be written; nil for a streaming handle.
	fs *fileSystem

	// offset is the position of the next Read or Write on a writable handle.
	offset int64

	// owned is the reader this wrapper opened; nil while the reader is the one Open made.
	owned io.Closer
}

// wrapStreaming returns f as an *S3File that streams its writes. A nil f stays a nil interface,
// so a failed open does not return a typed nil.
func wrapStreaming(f file.File) file.File {
	cf, ok := f.(*file.CommonFile)
	if !ok {
		return f
	}

	return &S3File{CommonFile: cf}
}

// wrapOpened returns a handle from the shared Open as a writable *S3File.
func (f *fileSystem) wrapOpened(opened file.File) file.File {
	cf, ok := opened.(*file.CommonFile)
	if !ok {
		return opened
	}

	return &S3File{CommonFile: cf, fs: f}
}

// Open opens an existing object. The handle can be read, sought and written.
func (f *fileSystem) Open(name string) (file.File, error) {
	opened, err := f.CommonFileSystem.Open(name)
	if opened == nil {
		return nil, err
	}

	return f.wrapOpened(opened), err
}

// OpenFile opens name with flag. Earlier releases ignored the flags and always returned what Open does,
// so an existing object keeps that: a handle that can be read and written, unless os.O_TRUNC together
// with os.O_WRONLY or os.O_RDWR asks for a fresh object. A missing object is created, and streams like
// Create, when os.O_WRONLY or os.O_RDWR is combined with os.O_CREATE, os.O_APPEND or os.O_TRUNC. With
// any other flags a missing object is file.ErrFileNotFound, also with os.O_CREATE or os.O_APPEND alone.
func (f *fileSystem) OpenFile(name string, flag int, perm os.FileMode) (file.File, error) {
	writing := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_APPEND) != 0

	if writing && flag&os.O_TRUNC == 0 {
		existing, err := f.CommonFileSystem.Open(name)
		if err == nil {
			return f.wrapOpened(existing), nil
		}

		if !errors.Is(err, file.ErrFileNotFound) || flag&(os.O_CREATE|os.O_APPEND) == 0 {
			return nil, err
		}
	}

	opened, err := f.CommonFileSystem.OpenFile(name, flag, perm)
	if opened == nil {
		return nil, err
	}

	if flag&(os.O_WRONLY|os.O_RDWR) == 0 {
		return f.wrapOpened(opened), err
	}

	return wrapStreaming(opened), err
}

// Create creates an object for writing; it exists once Close succeeds.
func (f *fileSystem) Create(name string) (file.File, error) {
	created, err := f.CommonFileSystem.Create(name)
	if created == nil {
		return nil, err
	}

	return wrapStreaming(created), err
}

// CreateWithOptions is Create with a Content-Type, Content-Disposition and user metadata.
func (f *fileSystem) CreateWithOptions(ctx context.Context, name string, opts *file.FileOptions) (file.File, error) {
	created, err := f.CommonFileSystem.CreateWithOptions(ctx, name, opts)
	if created == nil {
		return nil, err
	}

	return wrapStreaming(created), err
}

// Name returns the last path element of the object's key.
func (s *S3File) Name() string { return path.Base(s.key()) }

// key returns the object's full key.
func (s *S3File) key() string { return s.CommonFile.Name() }

// Read reads from the current offset.
func (s *S3File) Read(p []byte) (int, error) {
	n, err := s.CommonFile.Read(p)
	s.offset += int64(n)

	return n, err
}

// Seek sets the offset for the next Read or Write and returns it. Like the shared layer, the
// valid range is [0, size].
func (s *S3File) Seek(offset int64, whence int) (int64, error) {
	if s.fs == nil {
		return s.CommonFile.Seek(offset, whence)
	}

	var msg string

	st := file.StatusError
	start := time.Now()

	defer s.observe(file.OpSeek, start, &st, &msg)

	size := s.CommonFile.Size()

	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += s.offset
	case io.SeekEnd:
		offset += size
	default:
		return 0, os.ErrInvalid
	}

	if offset < 0 || offset > size {
		msg = fmt.Sprintf("offset %d out of bounds [0, %d]", offset, size)

		return 0, fmt.Errorf("%w: %s", file.ErrOutOfRange, msg)
	}

	// The shared Seek asks for an open-ended range, which this adapter reads as empty, so the
	// range is stated here.
	reader, err := s.fs.adapter.NewRangeReader(context.Background(), s.key(), offset, size-offset)
	if err != nil {
		msg = fmt.Sprintf("failed to read %q from %d: %v", s.key(), offset, err)
		return 0, err
	}

	s.reopen(s.info(size), reader, offset)

	st = file.StatusSuccess
	msg = fmt.Sprintf("Sought to position %d in %q", offset, s.key())

	return offset, nil
}

// Write replaces the object at once, as earlier releases did. At offset 0 the object becomes
// p; at any other offset the bytes before the offset and the bytes after the written ones are
// kept. The offset moves past p, and a later Read starts there and sees the new bytes.
func (s *S3File) Write(p []byte) (int, error) {
	if s.fs == nil {
		return s.CommonFile.Write(p)
	}

	var msg string

	st := file.StatusError
	start := time.Now()

	defer s.observe(file.OpWrite, start, &st, &msg)

	buffer := p

	if s.offset != 0 {
		current, err := s.fetch()
		if err != nil {
			msg = fmt.Sprintf("failed to read %q before writing: %v", s.key(), err)
			return 0, err
		}

		if buffer, err = splice(current, s.offset, p); err != nil {
			msg = err.Error()
			return 0, err
		}
	}

	if err := s.put(buffer); err != nil {
		msg = fmt.Sprintf("failed to write %q: %v", s.key(), err)
		return 0, err
	}

	s.offset += int64(len(p))
	s.replace(buffer)

	st = file.StatusSuccess
	msg = fmt.Sprintf("Wrote %d bytes to %q", len(p), s.key())

	return len(p), nil
}

// WriteAt replaces the object at once with p written at off, keeping the other bytes. The
// offset does not move.
func (s *S3File) WriteAt(p []byte, off int64) (int, error) {
	if s.fs == nil {
		return s.CommonFile.WriteAt(p, off)
	}

	var msg string

	st := file.StatusError
	start := time.Now()

	defer s.observe(file.OpWriteAt, start, &st, &msg)

	current, err := s.fetch()
	if err != nil {
		msg = fmt.Sprintf("failed to read %q before writing: %v", s.key(), err)
		return 0, err
	}

	buffer, err := splice(current, off, p)
	if err != nil {
		msg = err.Error()
		return 0, err
	}

	if err := s.put(buffer); err != nil {
		msg = fmt.Sprintf("failed to write %q: %v", s.key(), err)
		return 0, err
	}

	s.replace(buffer)

	st = file.StatusSuccess
	msg = fmt.Sprintf("WriteAt %d bytes to %q at offset %d", len(p), s.key(), off)

	return len(p), nil
}

// splice returns current with p written at off. An offset outside [0, len(current)] is
// file.ErrOutOfRange.
func splice(current []byte, off int64, p []byte) ([]byte, error) {
	if off < 0 || off > int64(len(current)) {
		return nil, fmt.Errorf("%w: offset %d out of bounds [0, %d]", file.ErrOutOfRange, off, len(current))
	}

	out := make([]byte, 0, max(int64(len(current)), off+int64(len(p))))
	out = append(out, current[:off]...)
	out = append(out, p...)

	if end := off + int64(len(p)); end < int64(len(current)) {
		out = append(out, current[end:]...)
	}

	return out, nil
}

// fetch reads the whole object.
func (s *S3File) fetch() ([]byte, error) {
	r, err := s.fs.adapter.NewReader(context.Background(), s.key())
	if err != nil {
		return nil, err
	}

	defer r.Close()

	return io.ReadAll(r)
}

// put stores body as the whole object.
func (s *S3File) put(body []byte) error {
	w := s.fs.adapter.NewWriter(context.Background(), s.key())

	if _, err := w.Write(body); err != nil {
		_ = w.Close()

		return err
	}

	return w.Close()
}

// replace points the handle at body, the object as just written, positioned at the offset, so
// reads and Size see the new bytes without another request.
func (s *S3File) replace(body []byte) {
	info := s.info(int64(len(body)))
	info.LastModified = time.Now()

	// Another client may have shrunk the object since the offset was set.
	offset := min(s.offset, int64(len(body)))

	s.reopen(info, io.NopCloser(bytes.NewReader(body[offset:])), offset)
}

func (s *S3File) info(size int64) *file.ObjectInfo {
	return &file.ObjectInfo{
		Name:         s.key(),
		Size:         size,
		ContentType:  mime.TypeByExtension(path.Ext(s.key())),
		LastModified: s.ModTime(),
	}
}

// reopen swaps in a fresh shared file around reader and moves the offset to offset.
func (s *S3File) reopen(info *file.ObjectInfo, reader io.ReadCloser, offset int64) {
	if s.owned != nil {
		_ = s.owned.Close()
	} else {
		_ = s.CommonFile.Close()
	}

	s.owned = reader
	s.offset = offset
	s.CommonFile = file.NewCommonFile(s.fs.adapter, info.Name, info, reader,
		s.fs.Logger, s.fs.Metrics, s.fs.Location)
}

func (s *S3File) observe(operation string, start time.Time, status, message *string) {
	file.ObserveOperation(&file.OperationObservability{
		Context:   context.Background(),
		Logger:    s.fs.Logger,
		Metrics:   s.fs.Metrics,
		Operation: operation,
		Location:  s.fs.Location,
		Provider:  "FILE",
		StartTime: start,
		Status:    status,
		Message:   message,
	})
}

package file

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestCommonFile_Name(t *testing.T) {
	tests := []struct {
		name     string
		fileName string
	}{
		{
			name:     "simple file name",
			fileName: "test.txt",
		},
		{
			name:     "file with path",
			fileName: "path/to/file.txt",
		},
		{
			name:     "empty name",
			fileName: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{name: tt.fileName}

			assert.Equal(t, tt.fileName, f.Name())
		})
	}
}

func TestCommonFile_Size(t *testing.T) {
	tests := []struct {
		name         string
		size         int64
		expectedSize int64
	}{
		{
			name:         "zero size",
			size:         0,
			expectedSize: 0,
		},
		{
			name:         "small file",
			size:         1024,
			expectedSize: 1024,
		},
		{
			name:         "large file",
			size:         1073741824, // 1GB
			expectedSize: 1073741824,
		},
		{
			name:         "unknown size reports zero",
			size:         -1,
			expectedSize: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{size: tt.size}

			assert.Equal(t, tt.expectedSize, f.Size())
		})
	}
}

func TestCommonFile_ModTime(t *testing.T) {
	now := time.Now()
	past := now.Add(-24 * time.Hour)

	tests := []struct {
		name         string
		lastModified time.Time
	}{
		{
			name:         "current time",
			lastModified: now,
		},
		{
			name:         "past time",
			lastModified: past,
		},
		{
			name:         "zero time",
			lastModified: time.Time{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{lastModified: tt.lastModified}

			assert.Equal(t, tt.lastModified, f.ModTime())
		})
	}
}

func TestCommonFile_IsDir(t *testing.T) {
	tests := []struct {
		name        string
		isDir       bool
		contentType string
		expected    bool
	}{
		{
			name:     "explicit directory flag",
			isDir:    true,
			expected: true,
		},
		{
			name:     "explicit file flag",
			isDir:    false,
			expected: false,
		},
		{
			name:        "directory content type",
			isDir:       false,
			contentType: "application/x-directory",
			expected:    true,
		},
		{
			name:        "file content type",
			isDir:       false,
			contentType: "text/plain",
			expected:    false,
		},
		{
			name:        "both directory indicators",
			isDir:       true,
			contentType: "application/x-directory",
			expected:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{
				isDir:       tt.isDir,
				contentType: tt.contentType,
			}

			assert.Equal(t, tt.expected, f.IsDir())
		})
	}
}

func TestCommonFile_Mode(t *testing.T) {
	tests := []struct {
		name         string
		isDir        bool
		contentType  string
		expectedMode fs.FileMode
	}{
		{
			name:         "directory mode",
			isDir:        true,
			expectedMode: DefaultDirMode,
		},
		{
			name:         "file mode",
			isDir:        false,
			expectedMode: DefaultFileMode,
		},
		{
			name:         "directory by content type",
			contentType:  "application/x-directory",
			expectedMode: DefaultFileMode,
		},
		{
			name:         "regular file content type",
			contentType:  "text/plain",
			expectedMode: DefaultFileMode,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{
				isDir:       tt.isDir,
				contentType: tt.contentType,
			}

			assert.Equal(t, tt.expectedMode, f.Mode())
		})
	}
}

func TestCommonFile_Sys(t *testing.T) {
	f := &CommonFile{
		name:  "test.txt",
		size:  100,
		isDir: false,
	}

	result := f.Sys()

	assert.Nil(t, result, "Sys() should always return nil for cloud storage")
}

func TestCommonFile_CompleteFileInfo(t *testing.T) {
	now := time.Now()

	f := &CommonFile{
		name:         "document.pdf",
		size:         2048,
		contentType:  "application/pdf",
		lastModified: now,
		isDir:        false,
	}

	assert.Equal(t, "document.pdf", f.Name())
	assert.Equal(t, int64(2048), f.Size())
	assert.Equal(t, now, f.ModTime())
	assert.False(t, f.IsDir())
	assert.Equal(t, DefaultFileMode, f.Mode())
	assert.Nil(t, f.Sys())
}

func TestCommonFile_CompleteDirectoryInfo(t *testing.T) {
	now := time.Now()

	f := &CommonFile{
		name:         "mydir",
		size:         0,
		contentType:  "application/x-directory",
		lastModified: now,
		isDir:        true,
	}

	assert.Equal(t, "mydir", f.Name())
	assert.Equal(t, int64(0), f.Size())
	assert.Equal(t, now, f.ModTime())
	assert.True(t, f.IsDir())
	assert.Equal(t, DefaultDirMode, f.Mode())
	assert.Nil(t, f.Sys())
}

func TestCommonFile_Read_SuccessAndNoBody(t *testing.T) {
	f := &CommonFile{body: io.NopCloser(strings.NewReader("hello")), name: "r.txt"}
	buf := make([]byte, 10)
	n, err := f.Read(buf)
	assert.Equal(t, 5, n)
	require.NoError(t, err)

	// No body
	f2 := &CommonFile{name: "no-body"}
	n2, err2 := f2.Read(buf)
	assert.Equal(t, 0, n2)
	assert.Equal(t, errFileNotOpenForReading, err2)
}

func TestCommonFile_ReadAt_Various(t *testing.T) {
	ctrl, mockProvider, _ := setupCommonFS(t)
	defer ctrl.Finish()

	// Success: provider.NewRangeReader returns a reader that has enough bytes.
	f := &CommonFile{
		provider: mockProvider,
		name:     "file.bin",
		size:     100,
	}

	p := make([]byte, 4)

	mockProvider.EXPECT().
		NewRangeReader(gomock.Any(), "file.bin", int64(2), int64(len(p))).
		Return(io.NopCloser(bytes.NewReader([]byte("abcdefgh"))), nil)

	n, err := f.ReadAt(p, 2)

	assert.Equal(t, 4, n)
	require.NoError(t, err)

	// Offset out of range
	f2 := &CommonFile{size: 5, name: "oob.bin"}
	_, err2 := f2.ReadAt(make([]byte, 2), 6)

	assert.Equal(t, ErrOutOfRange, err2)

	// NewRangeReader returns error.
	f3 := &CommonFile{
		provider: mockProvider,
		name:     "err.bin",
		size:     10,
	}

	mockProvider.EXPECT().
		NewRangeReader(gomock.Any(), "err.bin", int64(1), int64(2)).
		Return(nil, errTest)

	_, err3 := f3.ReadAt(make([]byte, 2), 1)

	assert.Equal(t, errTest, err3)
}

func TestCommonFile_Seek_SuccessAndProviderError(t *testing.T) {
	ctrl, mockProvider, _ := setupCommonFS(t)
	defer ctrl.Finish()

	// Success: seek to start.
	reader := io.NopCloser(strings.NewReader("content"))

	mockProvider.EXPECT().
		NewRangeReader(gomock.Any(), "seekfile", int64(0), int64(-1)).
		Return(reader, nil)

	f := &CommonFile{
		provider:   mockProvider,
		name:       "seekfile",
		currentPos: 5,
		size:       100,
	}

	pos, err := f.Seek(0, io.SeekStart)

	require.NoError(t, err)
	assert.Equal(t, int64(0), pos)
	assert.Equal(t, int64(0), f.currentPos)

	// Provider NewRangeReader error.
	mockProvider.EXPECT().
		NewRangeReader(gomock.Any(), "badseek", int64(1), int64(-1)).
		Return(nil, errTest)

	f2 := &CommonFile{
		provider:   mockProvider,
		name:       "badseek",
		currentPos: 0,
		size:       10,
	}

	_, err2 := f2.Seek(1, io.SeekStart)

	assert.Equal(t, errTest, err2)
}

func TestCommonFile_ReadAll_NoBody_JSON_Text(t *testing.T) {
	// No body -> error.
	f := &CommonFile{name: "no", body: nil}
	_, err := f.ReadAll()

	assert.Equal(t, errFileNotOpenForReading, err)

	// JSON path.
	bodyJSON := io.NopCloser(strings.NewReader(`[{"a":1}]`))
	fj := &CommonFile{name: "data.json", body: bodyJSON, logger: nil}
	rr, errj := fj.ReadAll()

	require.NoError(t, errj)
	assert.NotNil(t, rr)

	// Text/CSV path.
	bodyTxt := io.NopCloser(strings.NewReader("a,b\n1,2\n"))
	ft := &CommonFile{name: "data.txt", body: bodyTxt, logger: nil}
	r2, errt := ft.ReadAll()

	require.NoError(t, errt)
	assert.NotNil(t, r2)
}

// simple in-memory WriteCloser used by tests.
type bufWriteCloser struct {
	bytes.Buffer
}

func (*bufWriteCloser) Close() error { return nil }

// ReadCloser whose Close returns an error (used to test Close error accumulation).
type badReadCloser struct{}

func (badReadCloser) Read([]byte) (int, error) { return 0, io.EOF }
func (badReadCloser) Close() error             { return errTest }

// WriteCloser whose Close returns an error (used to test Close error accumulation).
type badWriteCloser struct{}

func (badWriteCloser) Write([]byte) (int, error) { return 0, nil }
func (badWriteCloser) Close() error              { return errTest }

func TestCommonFile_Write_SuccessAndNoWriter(t *testing.T) {
	// Success with simple in-memory WriteCloser.
	bw := &bufWriteCloser{}
	f := &CommonFile{writer: bw, name: "w.txt"}

	n, err := f.Write([]byte("abc"))

	require.NoError(t, err)
	assert.Equal(t, 3, n)

	// No writer
	f2 := &CommonFile{name: "nopen"}
	_, err2 := f2.Write([]byte("x"))

	assert.Equal(t, errFileNotOpenForWriting, err2)
}

func TestCommonFile_WriteAt_LocalAndUnsupported(t *testing.T) {
	f := &CommonFile{writer: &bufWriteCloser{}}
	_, err := f.WriteAt([]byte("x"), 0)

	assert.Equal(t, errWriteAtNotSupported, err)

	tmp, err := os.CreateTemp(t.TempDir(), "writetest_*")

	require.NoError(t, err)

	defer os.Remove(tmp.Name())
	defer tmp.Close()

	f2 := &CommonFile{writer: tmp, name: "local"}
	n, err2 := f2.WriteAt([]byte("xyz"), 0)

	require.NoError(t, err2)
	assert.Equal(t, 3, n)
}

func TestCommonFile_Close_SuccessAndErrors(t *testing.T) {
	// Success case: both close fine.
	body := io.NopCloser(bytes.NewReader([]byte("x")))
	w := &bufWriteCloser{}

	f := &CommonFile{body: body, writer: w, name: "cfile"}
	err := f.Close()

	require.NoError(t, err)
	assert.Nil(t, f.body)
	assert.Nil(t, f.writer)

	// Both Close return errors -> returned error should wrap errTest
	f2 := &CommonFile{
		body:   badReadCloser{},
		writer: badWriteCloser{},
		name:   "cerr",
	}

	err2 := f2.Close()
	require.Error(t, err2)
	assert.ErrorIs(t, err2, errTest)
}

// failingReadWriteCloser returns errTest from Read and Write.
type failingReadWriteCloser struct{}

func (failingReadWriteCloser) Read([]byte) (int, error)  { return 0, errTest }
func (failingReadWriteCloser) Write([]byte) (int, error) { return 0, errTest }
func (failingReadWriteCloser) Close() error              { return nil }

func TestCommonFile_Read_BodyResults(t *testing.T) {
	tests := []struct {
		name   string
		body   io.ReadCloser
		expN   int
		expErr error
	}{
		{name: "read error is returned", body: failingReadWriteCloser{}, expN: 0, expErr: errTest},
		{name: "end of file is passed through", body: io.NopCloser(strings.NewReader("")), expN: 0, expErr: io.EOF},
		{name: "partial content read", body: io.NopCloser(strings.NewReader("abc")), expN: 3, expErr: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{body: tt.body, name: "r.txt"}

			n, err := f.Read(make([]byte, 8))

			assert.Equal(t, tt.expN, n)
			require.ErrorIs(t, err, tt.expErr)
			assert.Equal(t, int64(tt.expN), f.currentPos)
		})
	}
}

// errAfterReader returns data on the first call and err on the next, like a connection dropped mid-body.
type errAfterReader struct {
	data []byte
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}

	n := copy(p, r.data)
	r.data = r.data[n:]

	return n, nil
}

func TestCommonFile_ReadAt(t *testing.T) {
	tests := []struct {
		name      string
		size      int64
		off       int64
		body      io.Reader
		wantN     int
		wantData  string
		wantErr   error
		noReader  bool
		wantState string
	}{
		{
			name: "full read", size: 10, off: 2, body: strings.NewReader("abcd"),
			wantN: 4, wantData: "abcd", wantState: StatusSuccess,
		},
		{
			name: "short read at end of object returns io.EOF", size: 10, off: 8, body: strings.NewReader("ab"),
			wantN: 2, wantData: "ab", wantErr: io.EOF, wantState: StatusSuccess,
		},
		{
			name: "error mid-body is returned with the bytes read", size: 10, off: 0,
			body:  &errAfterReader{data: []byte("ab"), err: errTest},
			wantN: 2, wantData: "ab", wantErr: errTest, wantState: StatusError,
		},
		{
			name: "connection dropped mid-body is not a clean end", size: 10, off: 0,
			body:  &errAfterReader{data: []byte("ab"), err: io.ErrUnexpectedEOF},
			wantN: 2, wantData: "ab", wantErr: io.ErrUnexpectedEOF, wantState: StatusError,
		},
		{
			name: "read reaching the known size without io.EOF is a clean end", size: 6, off: 4,
			body:  &errAfterReader{data: []byte("ab"), err: io.ErrUnexpectedEOF},
			wantN: 2, wantData: "ab", wantErr: io.EOF, wantState: StatusSuccess,
		},
		{
			name: "empty range returns io.EOF", size: 10, off: 0, body: bytes.NewReader(nil),
			wantN: 0, wantErr: io.EOF, wantState: StatusSuccess,
		},
		{
			name: "unknown size reads through the range reader", size: -1, off: 3, body: strings.NewReader("defg"),
			wantN: 4, wantData: "defg", wantState: StatusSuccess,
		},
		{
			name: "empty object returns io.EOF without a range read", size: 0, off: 0, noReader: true,
			wantErr: io.EOF, wantState: StatusSuccess,
		},
		{
			name: "offset at end of object returns io.EOF", size: 10, off: 10, noReader: true,
			wantErr: io.EOF, wantState: StatusSuccess,
		},
		{
			name: "negative offset is out of range", size: 10, off: -1, noReader: true,
			wantErr: ErrOutOfRange, wantState: StatusError,
		},
		{
			name: "offset past known size is out of range", size: 10, off: 11, noReader: true,
			wantErr: ErrOutOfRange, wantState: StatusError,
		},
		{
			name: "offset past an empty object is out of range", size: 0, off: 1, noReader: true,
			wantErr: ErrOutOfRange, wantState: StatusError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockProvider := NewMockStorageProvider(ctrl)
			metrics := &recordingMetrics{}

			if !tt.noReader {
				mockProvider.EXPECT().
					NewRangeReader(gomock.Any(), "f.bin", tt.off, int64(4)).
					Return(io.NopCloser(tt.body), nil)
			}

			f := &CommonFile{provider: mockProvider, name: "f.bin", size: tt.size, metrics: metrics}
			p := make([]byte, 4)

			n, err := f.ReadAt(p, tt.off)

			assert.Equal(t, tt.wantN, n)
			assert.Equal(t, tt.wantData, string(p[:n]))

			if tt.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.wantErr)
			}

			assert.Equal(t, []string{tt.wantState}, metrics.statuses())
		})
	}
}

func TestCommonFile_Write_WriterError(t *testing.T) {
	f := &CommonFile{writer: failingReadWriteCloser{}, name: "w.txt"}

	n, err := f.Write([]byte("abc"))

	assert.Equal(t, 0, n)
	require.ErrorIs(t, err, errTest)
}

func TestCommonFile_WriteAt_Errors(t *testing.T) {
	closedFile := func(t *testing.T) io.WriteCloser {
		t.Helper()

		tmp, err := os.CreateTemp(t.TempDir(), "writeat_closed_*")
		require.NoError(t, err)
		require.NoError(t, tmp.Close())

		return tmp
	}

	tests := []struct {
		name   string
		writer func(t *testing.T) io.WriteCloser
		expErr error
	}{
		{name: "no writer", writer: func(*testing.T) io.WriteCloser { return nil }, expErr: errFileNotOpenForWriting},
		{name: "closed local file", writer: closedFile, expErr: os.ErrClosed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &CommonFile{writer: tt.writer(t), name: "local"}

			n, err := f.WriteAt([]byte("xyz"), 0)

			assert.Equal(t, 0, n)
			require.ErrorIs(t, err, tt.expErr)
		})
	}
}

func TestCommonFile_Seek_InvalidOffsetAndOldReaderClose(t *testing.T) {
	tests := []struct {
		name       string
		body       io.ReadCloser
		offset     int64
		whence     int
		setupMocks func(p *MockStorageProvider)
		expPos     int64
		expErr     error
	}{
		{
			name:       "invalid whence returns out of range",
			offset:     0,
			whence:     42,
			setupMocks: func(*MockStorageProvider) {},
			expPos:     0,
			expErr:     ErrOutOfRange,
		},
		{
			name:   "old reader close error does not fail seek",
			body:   badReadCloser{},
			offset: 3,
			whence: io.SeekStart,
			setupMocks: func(p *MockStorageProvider) {
				p.EXPECT().NewRangeReader(gomock.Any(), "seekfile", int64(3), int64(-1)).
					Return(io.NopCloser(strings.NewReader("tent")), nil)
			},
			expPos: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, mockProvider, _ := setupCommonFS(t)

			tt.setupMocks(mockProvider)

			f := &CommonFile{provider: mockProvider, name: "seekfile", body: tt.body, size: 10}

			pos, err := f.Seek(tt.offset, tt.whence)

			assert.Equal(t, tt.expPos, pos)
			require.ErrorIs(t, err, tt.expErr)
		})
	}
}

func TestCommonFile_Seek_CloudWriterNotSupported(t *testing.T) {
	writer := &bufWriteCloser{}
	f := &CommonFile{name: "upload.bin", writer: writer, provider: &localProvider{}}

	_, err := f.Write([]byte("data"))
	require.NoError(t, err)

	pos, err := f.Seek(0, io.SeekStart)

	require.ErrorIs(t, err, errSeekNotSupported)
	assert.Equal(t, int64(0), pos)
	assert.Equal(t, "data", writer.String())

	// An offset that was out of range before is still reported as out of range.
	_, err = f.Seek(1, io.SeekStart)
	require.ErrorIs(t, err, ErrOutOfRange)
}

func TestCommonFile_Seek_LocalWriterReadsFromDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.txt")

	writer, err := os.Create(path)
	require.NoError(t, err)

	_, err = writer.WriteString("hello")
	require.NoError(t, err)

	// A local file being written is not a cloud writer: Seek opens a reader on the disk.
	f := &CommonFile{name: path, writer: writer, provider: &localProvider{}}

	pos, err := f.Seek(0, io.SeekStart)
	require.NoError(t, err)
	assert.Equal(t, int64(0), pos)

	content, err := io.ReadAll(f)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(content))
	require.NoError(t, f.Close())
}

func TestCommonFile_SeekAndReadAt_WithoutProvider(t *testing.T) {
	f := &CommonFile{name: "f.txt", size: 10, body: io.NopCloser(strings.NewReader("0123456789"))}

	_, err := f.Seek(1, io.SeekStart)
	require.ErrorIs(t, err, errProviderNil)

	_, err = f.ReadAt(make([]byte, 2), 1)
	require.ErrorIs(t, err, errProviderNil)

	// Offsets that were out of range before are still reported as out of range.
	_, err = f.Seek(-1, io.SeekStart)
	require.ErrorIs(t, err, ErrOutOfRange)

	_, err = f.ReadAt(make([]byte, 2), 11)
	require.ErrorIs(t, err, ErrOutOfRange)
}

func TestCommonFile_ReadAtWhileClosing(t *testing.T) {
	ctrl := gomock.NewController(t)
	provider := NewMockStorageProvider(ctrl)

	provider.EXPECT().NewRangeReader(gomock.Any(), "f.txt", gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ any, _ string, off, length int64) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("0123456789"[off : off+length])), nil
		}).AnyTimes()

	f := &CommonFile{
		provider: provider,
		name:     "f.txt",
		size:     10,
		body:     io.NopCloser(strings.NewReader("0123456789")),
		writer:   &bufWriteCloser{},
	}

	// Run with -race: ReadAt goes through the provider and does not touch the reader and
	// writer that Close releases.
	var (
		wg       sync.WaitGroup
		closeErr error
		reads    = make([]string, 8)
		readErrs = make([]error, 8)
	)

	for i := range reads {
		wg.Go(func() {
			buf := make([]byte, 4)

			n, err := f.ReadAt(buf, 2)
			reads[i], readErrs[i] = string(buf[:n]), err
		})
	}

	wg.Go(func() { closeErr = f.Close() })

	wg.Wait()

	require.NoError(t, closeErr)

	for i := range reads {
		require.NoError(t, readErrs[i])
		assert.Equal(t, "2345", reads[i])
	}
}

func TestReadUntilDone_FinalBytesWithEOFIsNotAnError(t *testing.T) {
	p := make([]byte, 3)

	n, err := readUntilDone(iotest.DataErrReader(strings.NewReader("abc")), p)

	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Equal(t, "abc", string(p))
}

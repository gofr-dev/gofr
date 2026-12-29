package file

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errTest = errors.New("mock read error")
)

func TestNewZip(t *testing.T) {
	// Create some mock content for the ZIP file
	content := []byte("file1.txt content")
	zipContent := bytes.NewBuffer(nil)
	// Create a new ZIP file using the mock content
	zipWriter := zip.NewWriter(zipContent)
	defer zipWriter.Close()

	// Add a file to the ZIP archive
	fileWriter, err := zipWriter.Create("file1.txt")
	if err != nil {
		t.Fatalf("Error creating file in ZIP: %v", err)
	}

	_, err = fileWriter.Write(content)
	if err != nil {
		t.Fatalf("Error writing to file in ZIP: %v", err)
	}

	// Close the ZIP writer
	err = zipWriter.Close()
	if err != nil {
		t.Fatalf("Error closing ZIP writer: %v", err)
	}

	// Create a new Zip instance from the ZIP content
	z, err := NewZip(zipContent.Bytes())
	require.NoError(t, err, "Error creating Zip instance")

	// Check if the Zip struct contains the expected files
	expectedFiles := map[string]file{
		"file1.txt": {name: "file1.txt", content: content, isDir: false, size: int64(len(content))},
	}

	assert.Equal(t, expectedFiles, z.Files, "Unexpected files in Zip struct")
}

func TestNewZipError(t *testing.T) {
	input := []byte(``)

	z, err := NewZip(input)

	assert.Nil(t, z)
	require.Error(t, err)
	assert.Equal(t, zip.ErrFormat, err)
}

func TestCreateLocalCopies_Success(t *testing.T) {
	mockZip := &Zip{
		// Create a Zip instance with some mock data
		Files: map[string]file{
			"file1.txt":      {name: "file1.txt", content: []byte("File 1 content"), isDir: false, size: 13},
			"dir1/file2.txt": {name: "dir1/file2.txt", content: []byte("File 2 content"), isDir: false, size: 13},
		},
	}

	destDir := "test"
	defer os.RemoveAll(destDir)

	if err := mockZip.CreateLocalCopies(destDir); err != nil {
		t.Fatalf("Error creating local copies: %v", err)
	}

	// Verify that the files were created
	expectedFiles := []string{"file1.txt", "dir1/file2.txt"}
	for _, filename := range expectedFiles {
		destPath := filepath.Join(destDir, filename)
		_, err := os.Stat(destPath)

		if os.IsNotExist(err) {
			t.Errorf("Expected file %s does not exist", destPath)
		} else if err != nil {
			t.Errorf("Error checking file %s: %v", destPath, err)
		}
	}
}

func TestCopyToBuffer(t *testing.T) {
	// Test when size is within limits
	t.Run("WithinSizeLimit", func(t *testing.T) {
		testData := "This is a test data"
		buffer := bytes.NewBufferString(testData)
		mock := &mockReadCloser{Buffer: buffer}

		buf, err := copyToBuffer(mock, uint64(len(testData)))
		require.NoError(t, err)
		assert.Equal(t, testData, buf.String())
	})

	// Test when size exceeds the maximum allowed size
	t.Run("ExceedsMaxSize", func(t *testing.T) {
		testData := "This is a test data"
		buffer := bytes.NewBufferString(testData)
		mock := &mockReadCloser{Buffer: buffer}

		_, err := copyToBuffer(mock, maxFileSize+1)
		require.Error(t, err)
		assert.Equal(t, errMaxFileSize, err)
	})

	// Test when an error occurs during copying
	t.Run("CopyError", func(t *testing.T) {
		// Create a mock reader that always returns an error
		mock := &mockReadCloser{err: errTest}

		_, err := copyToBuffer(mock, 10)
		require.Error(t, err)
		assert.Equal(t, errTest, err)
	})
}

// mockReadCloser is a mock implementation of io.Reader for testing error conditions.
type mockReadCloser struct {
	*bytes.Buffer
	err error
}

func (m *mockReadCloser) Read(p []byte) (int, error) {
	if m.err != nil {
		return 0, m.err
	}

	return m.Buffer.Read(p)
}

func (*mockReadCloser) Close() error {
	return nil
}

func TestCreateLocalCopies_WithDirectory(t *testing.T) {
	mockZip := &Zip{
		Files: map[string]file{
			"dir1/": {name: "dir1/", isDir: true},
		},
	}

	destDir := "test-dir"
	defer os.RemoveAll(destDir)

	err := mockZip.CreateLocalCopies(destDir)
	require.NoError(t, err)

	// Check if the directory exists
	expectedDir := filepath.Join(destDir, "dir1")
	info, err := os.Stat(expectedDir)
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "Expected dir1 to be a directory")
}
func TestCreateLocalCopies_Failure(t *testing.T) {
	mockZip := &Zip{
		Files: map[string]file{
			string([]byte{0x00}): {name: string([]byte{0x00}), content: []byte("invalid"), isDir: false, size: 7}, // Invalid path
		},
	}

	err := mockZip.CreateLocalCopies("test-bad")
	require.Error(t, err, "Expected error when creating file with invalid name")
}

func TestNewZip_PathTraversal_Success(t *testing.T) {
	tests := []struct {
		name     string
		filename string
	}{
		{
			name:     "valid filename",
			filename: "file.txt",
		},
		{
			name:     "valid nested path",
			filename: "dir/subdir/file.txt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			zipContent := bytes.NewBuffer(nil)
			zipWriter := zip.NewWriter(zipContent)

			fileWriter, err := zipWriter.Create(tt.filename)
			require.NoError(t, err)

			_, err = fileWriter.Write([]byte("test content"))
			require.NoError(t, err)

			err = zipWriter.Close()
			require.NoError(t, err)

			z, err := NewZip(zipContent.Bytes())

			require.NoError(t, err)
			assert.NotNil(t, z)
		})
	}
}

func TestNewZip_PathTraversal_Error(t *testing.T) {
	tests := []struct {
		name     string
		filename string
	}{
		{
			name:     "absolute path unix",
			filename: "/etc/passwd",
		},
		{
			name:     "absolute path windows",
			filename: "C:\\Windows\\System32\\config\\sam",
		},
		{
			name:     "unc path windows",
			filename: "\\\\server\\share\\file.txt",
		},
		{
			name:     "path traversal with parent directory",
			filename: "../etc/passwd",
		},
		{
			name:     "path traversal with multiple parent dirs",
			filename: "../../../../../../etc/passwd",
		},
		{
			name:     "path traversal hidden in path",
			filename: "foo/../../../etc/passwd",
		},
		{
			name:     "double dot only",
			filename: "..",
		},
		{
			name:     "single dot only",
			filename: ".",
		},
		{
			name:     "empty filename",
			filename: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			zipContent := bytes.NewBuffer(nil)
			zipWriter := zip.NewWriter(zipContent)

			fileWriter, err := zipWriter.Create(tt.filename)
			require.NoError(t, err)

			_, err = fileWriter.Write([]byte("test content"))
			require.NoError(t, err)

			err = zipWriter.Close()
			require.NoError(t, err)

			z, err := NewZip(zipContent.Bytes())

			require.Error(t, err)
			require.ErrorIs(t, err, errPathTraversal)
			assert.Nil(t, z)
		})
	}
}

func TestCreateLocalCopies_PathTraversal_Success(t *testing.T) {
	tests := []struct {
		name     string
		filename string
	}{
		{
			name:     "valid filename",
			filename: "file.txt",
		},
		{
			name:     "valid nested path",
			filename: "dir/subdir/file.txt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			destDir := t.TempDir()

			mockZip := &Zip{
				Files: map[string]file{
					tt.filename: {name: tt.filename, content: []byte("test content"), isDir: false, size: 12},
				},
			}

			err := mockZip.CreateLocalCopies(destDir)

			require.NoError(t, err)

			expectedPath := filepath.Join(destDir, tt.filename)
			_, statErr := os.Stat(expectedPath)
			assert.NoError(t, statErr, "Expected file to exist at %s", expectedPath)
		})
	}
}

func TestCreateLocalCopies_PathTraversal_Error(t *testing.T) {
	tests := []struct {
		name     string
		filename string
	}{
		{
			name:     "path traversal with parent directory",
			filename: "../etc/passwd",
		},
		{
			name:     "path traversal with multiple parent dirs",
			filename: "../../../../../../etc/passwd",
		},
		{
			name:     "path traversal hidden in path",
			filename: "foo/../../../etc/passwd",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			destDir := t.TempDir()

			mockZip := &Zip{
				Files: map[string]file{
					tt.filename: {name: tt.filename, content: []byte("test content"), isDir: false, size: 12},
				},
			}

			err := mockZip.CreateLocalCopies(destDir)

			require.Error(t, err)
			require.ErrorIs(t, err, errPathTraversal)
			assert.Contains(t, err.Error(), tt.filename)
		})
	}
}

// rawZip builds an archive whose single entry is written verbatim from header and data, so the
// header may declare a compression method or size that does not match the stored bytes.
func rawZip(t *testing.T, header *zip.FileHeader, data []byte) []byte {
	t.Helper()

	buf := bytes.NewBuffer(nil)
	zipWriter := zip.NewWriter(buf)

	w, err := zipWriter.CreateRaw(header)
	require.NoError(t, err)

	_, err = w.Write(data)
	require.NoError(t, err)

	require.NoError(t, zipWriter.Close())

	return buf.Bytes()
}

func TestNewZip_EntryErrors(t *testing.T) {
	tests := []struct {
		name   string
		header *zip.FileHeader
		expErr error
	}{
		{
			name:   "unsupported compression method",
			header: &zip.FileHeader{Name: "file.txt", Method: 99, CompressedSize64: 4, UncompressedSize64: 4},
			expErr: zip.ErrAlgorithm,
		},
		{
			name: "declared uncompressed size above limit",
			header: &zip.FileHeader{Name: "file.txt", Method: zip.Store, CompressedSize64: 4,
				UncompressedSize64: maxFileSize + 1},
			expErr: errMaxFileSize,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			z, err := NewZip(rawZip(t, tt.header, []byte("data")))

			require.ErrorIs(t, err, tt.expErr)
			assert.Nil(t, z)
		})
	}
}

func TestNewZip_TotalSizeLimit(t *testing.T) {
	const limit = 1000

	tests := []struct {
		name     string
		sizes    []int
		expFiles int
		expErr   error
	}{
		{name: "entries adding up to the limit", sizes: []int{limit / 2, limit / 2}, expFiles: 2},
		{name: "entries adding up to one byte over the limit", sizes: []int{limit / 2, limit/2 + 1},
			expErr: errMaxTotalSize},
		{name: "many small entries over the limit", sizes: []int{limit / 4, limit / 4, limit / 4, limit / 4, 1},
			expErr: errMaxTotalSize},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			z, err := newZip(zeroFilledZip(t, tt.sizes...), limit)

			require.ErrorIs(t, err, tt.expErr)
			assert.Equal(t, tt.expFiles, fileCount(z))
		})
	}
}

// Two 60 MB entries are accepted, as they were before the total limit existed.
func TestNewZip_AcceptsEntriesOverOldTotal(t *testing.T) {
	z, err := NewZip(zeroFilledZip(t, 60<<20, 60<<20))

	require.NoError(t, err)
	assert.Equal(t, 2, fileCount(z))
}

func TestZipSizeErrors_StatusCode(t *testing.T) {
	for _, err := range []error{errMaxFileSize, errMaxTotalSize} {
		var responder interface{ StatusCode() int }

		require.ErrorAs(t, err, &responder)
		assert.Equal(t, 413, responder.StatusCode(), err.Error())
	}
}

// fileCount returns the number of files in z, or 0 when NewZip returned no Zip.
func fileCount(z *Zip) int {
	if z == nil {
		return 0
	}

	return len(z.Files)
}

// zeroFilledZip builds a deflated archive with one entry of zero bytes per size, so a small
// archive can declare a large uncompressed size.
func zeroFilledZip(t *testing.T, sizes ...int) []byte {
	t.Helper()

	buf := bytes.NewBuffer(nil)
	zipWriter := zip.NewWriter(buf)

	for i, size := range sizes {
		w, err := zipWriter.Create(fmt.Sprintf("part-%d.bin", i))
		require.NoError(t, err)

		_, err = io.CopyN(w, zeroReader{}, int64(size))
		require.NoError(t, err)
	}

	require.NoError(t, zipWriter.Close())

	return buf.Bytes()
}

// zeroReader is an endless reader of zero bytes.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

func TestCreateLocalCopies_DirectoryCreationErrors(t *testing.T) {
	tests := []struct {
		name string
		file file
	}{
		{
			name: "directory entry beneath a regular file",
			file: file{name: "blocker/sub", isDir: true},
		},
		{
			name: "file entry whose parent is a regular file",
			file: file{name: "blocker/file.txt", content: []byte("content"), size: 7},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			destDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(destDir, "blocker"), []byte("x"), 0o600))

			z := &Zip{Files: map[string]file{tt.file.name: tt.file}}

			err := z.CreateLocalCopies(destDir)

			require.ErrorIs(t, err, syscall.ENOTDIR)
		})
	}
}

func TestNewZip_BadChecksum(t *testing.T) {
	content := []byte("file1.txt content")
	zipContent := bytes.NewBuffer(nil)
	zipWriter := zip.NewWriter(zipContent)

	fileWriter, err := zipWriter.CreateHeader(&zip.FileHeader{Name: "file1.txt", Method: zip.Store})
	require.NoError(t, err)

	_, err = fileWriter.Write(content)
	require.NoError(t, err)
	require.NoError(t, zipWriter.Close())

	raw := zipContent.Bytes()
	// Flip one byte of the stored CRC-32 in the local header (offset 14)
	// and in the central directory entry (CRC at offset 16 of PK\\x01\\x02).
	raw[14] ^= 0xFF

	central := bytes.Index(raw, []byte{'P', 'K', 1, 2})
	require.NotEqual(t, -1, central)

	raw[central+16] ^= 0xFF

	_, err = NewZip(raw)
	require.ErrorIs(t, err, zip.ErrChecksum)
}

package azure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azfile/directory"
	azfile "github.com/Azure/azure-sdk-for-go/sdk/storage/azfile/file"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azfile/fileerror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azfile/share"
	"gofr.dev/pkg/gofr/datasource/file"
)

var (
	// Storage adapter errors.
	errAzureConfigNil            = errors.New("azure config is nil")
	errAzureClientNotInitialized = errors.New("azure client or share is not initialized")
	errEmptyObjectName           = errors.New("object name is empty")
	errInvalidOffset             = errors.New("invalid offset: must be >= 0")
	errEmptySourceOrDest         = errors.New("source and destination names cannot be empty")
	errSameSourceOrDest          = errors.New("source and destination are the same")
	errFailedToCreateReader      = errors.New("failed to create reader")
	errFailedToCreateRangeReader = errors.New("failed to create range reader")
	errObjectNotFound            = notFoundError("object not found")
	errFailedToGetProperties     = errors.New("failed to get properties")
	errFailedToDeleteObject      = errors.New("failed to delete object")
	errFailedToCopyObject        = errors.New("failed to copy object")
	errSourceTruncated           = errors.New("source download ended early")
	errFailedToListObjects       = errors.New("failed to list objects")
	errFailedToListDirectory     = errors.New("failed to list directory")
	errWriterAlreadyClosed       = errors.New("writer already closed")
	errFailedToRemove            = errors.New("failed to remove")
	errShareNameEmpty            = errors.New("share name cannot be empty")
)

// notFoundError is the type of errObjectNotFound. It also matches os.ErrNotExist, so the
// file store records a missing object as NOT_FOUND instead of ERROR.
type notFoundError string

func (e notFoundError) Error() string { return string(e) }

func (notFoundError) Is(target error) bool { return target == os.ErrNotExist }

// propertiesError wraps a failed GetProperties call: errObjectNotFound only when Azure
// reported the file, directory or share missing, errFailedToGetProperties otherwise.
func propertiesError(name string, err error) error {
	if fileerror.HasCode(err, fileerror.ResourceNotFound, fileerror.ParentNotFound, fileerror.ShareNotFound) {
		return fmt.Errorf("%w %q: %w", errObjectNotFound, name, err)
	}

	return fmt.Errorf("%w for %q: %w", errFailedToGetProperties, name, err)
}

const (
	contentTypeDirectory   = "application/x-directory"
	contentTypeOctetStream = "application/octet-stream"
)

// storageAdapter adapts Azure File Storage client to implement file.StorageProvider.
type storageAdapter struct {
	cfg *Config

	// mu guards shareClient. Connect may run on the background retry goroutine while request
	// goroutines use the adapter, so shareClient is published under mu and read through
	// getShareClient.
	mu          sync.RWMutex
	shareClient *share.Client
}

// Connect initializes the Azure File Storage client and validates share access.
func (s *storageAdapter) Connect(ctx context.Context) error {
	// fast-path
	if _, err := s.getShareClient(); err == nil {
		return nil
	}

	if s.cfg == nil {
		return errAzureConfigNil
	}

	// Create Azure credentials
	cred, err := share.NewSharedKeyCredential(s.cfg.AccountName, s.cfg.AccountKey)
	if err != nil {
		return fmt.Errorf("failed to create shared key credential: %w", err)
	}

	// Build the share URL
	endpoint := s.cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://" + s.cfg.AccountName + ".file.core.windows.net"
	}

	// Validate share name format (Azure share names must be lowercase, 3-63 chars, alphanumeric and hyphens)
	shareName := strings.TrimSpace(s.cfg.ShareName)
	if shareName == "" {
		return errShareNameEmpty
	}

	// URL encode the share name to handle any special characters
	shareURL := endpoint + "/" + shareName

	// Create share client
	shareClient, err := share.NewClientWithSharedKeyCredential(shareURL, cred, nil)
	if err != nil {
		return fmt.Errorf("failed to create share client: %w", err)
	}

	// Validate share access by getting properties
	_, err = shareClient.GetProperties(ctx, nil)
	if err != nil {
		// Check if error is due to context deadline exceeded (timeout)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("share validation failed: connection timeout (10s): %w", err)
		}

		return fmt.Errorf("share validation failed: %w", err)
	}

	s.setShareClient(shareClient)

	return nil
}

// setShareClient publishes the share client built by Connect. A client published by a
// concurrent Connect call is kept; Azure clients hold no connection that needs closing.
func (s *storageAdapter) setShareClient(shareClient *share.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.shareClient == nil {
		s.shareClient = shareClient
	}
}

// getShareClient returns the connected share client, or errAzureClientNotInitialized while
// the adapter is not connected.
func (s *storageAdapter) getShareClient() (*share.Client, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.shareClient == nil {
		return nil, errAzureClientNotInitialized
	}

	return s.shareClient, nil
}

// Health checks if the Azure connection is healthy by verifying share access.
func (s *storageAdapter) Health(ctx context.Context) error {
	shareClient, err := s.getShareClient()
	if err != nil {
		return err
	}

	_, err = shareClient.GetProperties(ctx, nil)
	if err != nil {
		return fmt.Errorf("azure health check failed: %w", err)
	}

	return nil
}

// Close closes the Azure client connection.
func (*storageAdapter) Close() error {
	// Azure SDK clients don't have explicit Close methods
	// They are stateless and can be reused
	return nil
}

// NewReader creates a reader for the given file.
func (s *storageAdapter) NewReader(ctx context.Context, name string) (io.ReadCloser, error) {
	if name == "" {
		return nil, errEmptyObjectName
	}

	fileClient, err := s.getFileClient(name)
	if err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errFailedToCreateReader, name, err)
	}

	// Download file
	downloadResp, err := fileClient.DownloadStream(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errFailedToCreateReader, name, err)
	}

	return downloadResp.Body, nil
}

// NewRangeReader creates a range reader for the given file.
func (s *storageAdapter) NewRangeReader(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if name == "" {
		return nil, errEmptyObjectName
	}

	if offset < 0 {
		return nil, fmt.Errorf("%w (got: %d)", errInvalidOffset, offset)
	}

	fileClient, err := s.getFileClient(name)
	if err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errFailedToCreateRangeReader, name, err)
	}

	// Download file with range
	opts := &azfile.DownloadStreamOptions{
		Range: azfile.HTTPRange{
			Offset: offset,
			Count:  length,
		},
	}

	downloadResp, err := fileClient.DownloadStream(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errFailedToCreateRangeReader, name, err)
	}

	return downloadResp.Body, nil
}

// NewWriter creates a writer for the given file.
// Automatically creates parent directories to ensure they appear in listings
// (Azure File Storage requires explicit directory creation for directories to be visible).
func (s *storageAdapter) NewWriter(ctx context.Context, name string) io.WriteCloser {
	if name == "" {
		return &failWriter{err: errEmptyObjectName}
	}

	// Ensure parent directories exist (Azure requires explicit directory creation for listings)
	// This matches local filesystem behavior where parent directories are auto-created
	// Log error but don't fail - file creation might still work
	// Azure may create directories implicitly, but they won't appear in listings
	// This is a best-effort attempt to ensure directories are visible
	_ = s.ensureParentDirectories(ctx, name)

	fileClient, err := s.getFileClient(name)
	if err != nil {
		return &failWriter{err: err}
	}

	// Detect content type based on file extension (matches S3 behavior)
	contentType := mime.TypeByExtension(filepath.Ext(name))
	if contentType == "" {
		contentType = contentTypeOctetStream // Default for unknown extensions
	}

	// Create file if it doesn't exist (size 0 initially, will be resized on close)
	// File might already exist, that's okay for writing
	// Set content type based on file extension (e.g., .json -> application/json, .txt -> text/plain)
	// Only a successful Create guarantees the writer emptied the file, which lets Close remove it if the upload fails.
	_, createErr := fileClient.Create(ctx, 0, &azfile.CreateOptions{
		HTTPHeaders: &azfile.HTTPHeaders{
			ContentType: &contentType,
		},
	})

	return &azureWriter{
		ctx:        ctx,
		fileClient: fileClient,
		name:       name,
		buffer:     make([]byte, 0),
		owned:      createErr == nil,
	}
}

// failWriter is a helper for NewWriter validation errors.
type failWriter struct {
	err error
}

func (fw *failWriter) Write([]byte) (int, error) {
	return 0, fw.err
}

func (fw *failWriter) Close() error {
	return fw.err
}

// Err returns the error, so that file.CommonFileSystem returns it from Create at once.
func (fw *failWriter) Err() error {
	return fw.err
}

// azureWriter implements io.WriteCloser for Azure File Storage.
type azureWriter struct {
	ctx        context.Context
	fileClient *azfile.Client
	name       string
	buffer     []byte
	closed     bool
	// owned is true once this writer created or emptied the file, so a failed upload may remove it.
	owned bool
}

func (w *azureWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errWriterAlreadyClosed
	}

	w.buffer = append(w.buffer, p...)

	return len(p), nil
}

func (w *azureWriter) Close() error {
	if w.closed {
		return nil
	}

	w.closed = true

	if len(w.buffer) == 0 {
		return nil
	}

	// Get current file size to determine if we need to resize
	props, err := w.fileClient.GetProperties(w.ctx, nil)
	if err != nil {
		err = w.createNewFile()
	} else {
		err = w.resizeAndUpload(&props)
	}

	if err != nil && w.owned {
		// The file was created or emptied for this write, so nothing of value is lost by removing the
		// zero-filled remains of the failed upload.
		_, deleteErr := w.fileClient.Delete(w.ctx, nil)

		return removeAfterFailure(err, w.name, deleteErr)
	}

	return err
}

// removeAfterFailure returns err, joined with the failure to remove the partly written file when there was one.
func removeAfterFailure(err error, name string, deleteErr error) error {
	if deleteErr == nil {
		return err
	}

	return errors.Join(err, fmt.Errorf("%w %q after a failed upload: %w", errFailedToRemove, name, deleteErr))
}

// createNewFile creates a new file with the buffer size.
func (w *azureWriter) createNewFile() error {
	// Detect content type based on file extension (matches S3 behavior)
	contentType := mime.TypeByExtension(filepath.Ext(w.name))
	if contentType == "" {
		contentType = contentTypeOctetStream // Default for unknown extensions
	}

	_, createErr := w.fileClient.Create(w.ctx, int64(len(w.buffer)), &azfile.CreateOptions{
		HTTPHeaders: &azfile.HTTPHeaders{
			ContentType: &contentType,
		},
	})
	if createErr != nil {
		return fmt.Errorf("failed to create file: %w", createErr)
	}

	w.owned = true

	return w.upload()
}

// resizeAndUpload resizes the file if needed and uploads the buffer.
func (w *azureWriter) resizeAndUpload(props *azfile.GetPropertiesResponse) error {
	if props == nil || props.ContentLength == nil {
		// If we can't get current size, just upload
		return w.upload()
	}

	currentSize := *props.ContentLength

	if int64(len(w.buffer)) > currentSize {
		_, resizeErr := w.fileClient.Resize(w.ctx, int64(len(w.buffer)), nil)
		if resizeErr != nil {
			return fmt.Errorf("failed to resize file: %w", resizeErr)
		}
	}

	return w.upload()
}

// upload sends the buffer in ranges of at most azfile.MaxUpdateRangeBytes, the most one Put Range accepts.
func (w *azureWriter) upload() error {
	return w.fileClient.UploadBuffer(w.ctx, w.buffer, &azfile.UploadBufferOptions{
		ChunkSize: azfile.MaxUpdateRangeBytes,
	})
}

// statDirectory returns metadata for a directory.
func (s *storageAdapter) statDirectory(ctx context.Context, name string) (*file.ObjectInfo, error) {
	dirPath := strings.TrimSuffix(name, "/")
	dirPath = strings.TrimPrefix(dirPath, "/")

	dirClient, err := s.getDirectoryClient(dirPath)
	if err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errFailedToGetProperties, name, err)
	}

	props, err := dirClient.GetProperties(ctx, nil)
	if err != nil {
		return nil, propertiesError(name, err)
	}

	var lastModified time.Time
	if props.LastModified != nil {
		lastModified = *props.LastModified
	}

	return &file.ObjectInfo{
		Name:         name,
		Size:         0,
		ContentType:  contentTypeDirectory,
		LastModified: lastModified,
		IsDir:        true,
	}, nil
}

// statFile returns metadata for a file.
func (s *storageAdapter) statFile(ctx context.Context, name string) (*file.ObjectInfo, error) {
	fileClient, err := s.getFileClient(name)
	if err != nil {
		return nil, fmt.Errorf("%w for %q: %w", errFailedToGetProperties, name, err)
	}

	props, err := fileClient.GetProperties(ctx, nil)
	if err != nil {
		return nil, propertiesError(name, err)
	}

	contentType := ""
	if props.ContentType != nil {
		contentType = *props.ContentType
	}

	var size int64
	if props.ContentLength != nil {
		size = *props.ContentLength
	}

	var lastModified time.Time
	if props.LastModified != nil {
		lastModified = *props.LastModified
	}

	return &file.ObjectInfo{
		Name:         name,
		Size:         size,
		ContentType:  contentType,
		LastModified: lastModified,
		IsDir:        false,
	}, nil
}

// StatObject returns metadata for the given file or directory.
func (s *storageAdapter) StatObject(ctx context.Context, name string) (*file.ObjectInfo, error) {
	if name == "" {
		return nil, errEmptyObjectName
	}

	// Check if it's a directory (ends with /)
	if strings.HasSuffix(name, "/") {
		return s.statDirectory(ctx, name)
	}

	return s.statFile(ctx, name)
}

// DeleteObject deletes the file or directory with the given name.
func (s *storageAdapter) DeleteObject(ctx context.Context, name string) error {
	if name == "" {
		return errEmptyObjectName
	}

	// Check if it's a directory
	if strings.HasSuffix(name, "/") {
		dirPath := strings.TrimSuffix(name, "/")
		dirPath = strings.TrimPrefix(dirPath, "/")

		dirClient, err := s.getDirectoryClient(dirPath)
		if err != nil {
			return fmt.Errorf("%w for %q: %w", errFailedToDeleteObject, name, err)
		}

		_, err = dirClient.Delete(ctx, nil)
		if err != nil {
			return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, name, err)
		}

		return nil
	}

	// It's a file
	fileClient, err := s.getFileClient(name)
	if err != nil {
		return fmt.Errorf("%w for %q: %w", errFailedToDeleteObject, name, err)
	}

	_, err = fileClient.Delete(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w %q: %w", errFailedToDeleteObject, name, err)
	}

	return nil
}

// CopyObject copies a file from src to dst.
func (s *storageAdapter) CopyObject(ctx context.Context, src, dst string) error {
	if src == "" || dst == "" {
		return errEmptySourceOrDest
	}

	if src == dst {
		return errSameSourceOrDest
	}

	// Get source file client and download
	downloadResp, srcProps, err := s.getSourceFileData(ctx, src)
	if err != nil {
		return err
	}
	defer downloadResp.Body.Close()

	// Create destination file
	dstClient, err := s.createDestinationFile(ctx, dst, srcProps)
	if err != nil {
		return err
	}

	// Copy content type if available, then upload the content to the destination
	err = s.copyContentType(ctx, dstClient, srcProps)
	if err == nil {
		err = s.uploadToDestination(ctx, dstClient, downloadResp.Body, srcProps, src, dst)
	}

	if err != nil {
		// The destination was created above; do not leave a zero-filled file behind.
		_, deleteErr := dstClient.Delete(ctx, nil)

		return removeAfterFailure(err, dst, deleteErr)
	}

	return nil
}

// getSourceFileData downloads the source file and gets its properties.
func (s *storageAdapter) getSourceFileData(ctx context.Context, src string) (
	azfile.DownloadStreamResponse, *azfile.GetPropertiesResponse, error) {
	srcClient, err := s.getFileClient(src)
	if err != nil {
		return azfile.DownloadStreamResponse{}, nil,
			fmt.Errorf("%w: failed to get source client: %w", errFailedToCopyObject, err)
	}

	downloadResp, err := srcClient.DownloadStream(ctx, nil)
	if err != nil {
		return azfile.DownloadStreamResponse{}, nil,
			fmt.Errorf("%w from %q: %w", errFailedToCopyObject, src, err)
	}

	srcProps, err := srcClient.GetProperties(ctx, nil)
	if err != nil {
		downloadResp.Body.Close()

		return azfile.DownloadStreamResponse{}, nil,
			fmt.Errorf("%w: failed to get source properties: %w", errFailedToCopyObject, err)
	}

	return downloadResp, &srcProps, nil
}

// createDestinationFile creates the destination file with the same size as source.
// Automatically creates parent directories to ensure they appear in listings
// (matches local filesystem behavior where parent directories are auto-created).
func (s *storageAdapter) createDestinationFile(
	ctx context.Context, dst string, srcProps *azfile.GetPropertiesResponse) (*azfile.Client, error) {
	// Ensure parent directories exist (Azure requires explicit directory creation for listings)
	// This matches local filesystem behavior where parent directories are auto-created in CopyObject
	// Log error but don't fail - directory creation might still work
	// Azure may create directories implicitly, but they won't appear in listings
	// This is a best-effort attempt to ensure directories are visible
	_ = s.ensureParentDirectories(ctx, dst)

	dstClient, err := s.getFileClient(dst)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to get destination client: %w", errFailedToCopyObject, err)
	}

	var contentLength int64
	if srcProps != nil && srcProps.ContentLength != nil {
		contentLength = *srcProps.ContentLength
	}

	// Detect content type based on destination file extension (matches S3 behavior)
	// If source has content type, prefer it; otherwise detect from extension
	var contentType string
	if srcProps != nil && srcProps.ContentType != nil && *srcProps.ContentType != "" {
		contentType = *srcProps.ContentType
	} else {
		contentType = mime.TypeByExtension(filepath.Ext(dst))
		if contentType == "" {
			contentType = contentTypeOctetStream // Default for unknown extensions
		}
	}

	_, err = dstClient.Create(ctx, contentLength, &azfile.CreateOptions{
		HTTPHeaders: &azfile.HTTPHeaders{
			ContentType: &contentType,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: failed to create destination file: %w", errFailedToCopyObject, err)
	}

	// Note: copyContentType is still called after this to ensure content type is set correctly
	// even if Create() didn't set it properly. This provides redundancy and ensures correctness.

	return dstClient, nil
}

// copyContentType copies the content type from source to destination if available.
// This is called after createDestinationFile to ensure content type is correctly set.
// If content type was already set during Create(), this will set it again to the same value (safe).
func (*storageAdapter) copyContentType(ctx context.Context, dstClient *azfile.Client, srcProps *azfile.GetPropertiesResponse) error {
	if srcProps == nil || srcProps.ContentType == nil || *srcProps.ContentType == "" {
		return nil
	}

	_, err := dstClient.SetHTTPHeaders(ctx, &azfile.SetHTTPHeadersOptions{
		HTTPHeaders: &azfile.HTTPHeaders{
			ContentType: srcProps.ContentType,
		},
	})
	if err != nil {
		return fmt.Errorf("%w: failed to set content type: %w", errFailedToCopyObject, err)
	}

	return nil
}

// uploadToDestination uploads the content to the destination file.
// The body is streamed in ranges of at most azfile.MaxUpdateRangeBytes, the most one Put Range accepts.
// The SDK treats io.ErrUnexpectedEOF as a normal end of stream, so a download cut short would look like
// a success; the bytes are counted and compared with the source size instead.
func (*storageAdapter) uploadToDestination(ctx context.Context, dstClient *azfile.Client, body io.Reader,
	srcProps *azfile.GetPropertiesResponse, src, dst string) error {
	counter := &countingReader{r: body}

	err := dstClient.UploadStream(ctx, counter, &azfile.UploadStreamOptions{
		ChunkSize: azfile.MaxUpdateRangeBytes,
	})
	if err != nil {
		return fmt.Errorf("%w from %q to %q: %w", errFailedToCopyObject, src, dst, err)
	}

	if srcProps.ContentLength != nil && counter.n != *srcProps.ContentLength {
		return fmt.Errorf("%w from %q to %q: %w: read %d of %d bytes",
			errFailedToCopyObject, src, dst, errSourceTruncated, counter.n, *srcProps.ContentLength)
	}

	return nil
}

// countingReader counts the bytes read from the source download. The SDK's chunk uploader treats
// both io.EOF and io.ErrUnexpectedEOF as a clean end of stream, so a body that ends early is only
// caught by comparing this count with the source's ContentLength after the upload.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err
}

// normalizePrefix normalizes the prefix for listing operations.
func normalizePrefix(prefix string) string {
	normalizedPrefix := strings.TrimPrefix(prefix, "/")
	if normalizedPrefix != "" && !strings.HasSuffix(normalizedPrefix, "/") {
		normalizedPrefix += "/"
	}

	return normalizedPrefix
}

// getDirectoryClient returns the appropriate directory client for the given prefix, or
// errAzureClientNotInitialized while the adapter is not connected.
func (s *storageAdapter) getDirectoryClient(normalizedPrefix string) (*directory.Client, error) {
	shareClient, err := s.getShareClient()
	if err != nil {
		return nil, err
	}

	if normalizedPrefix == "" {
		return shareClient.NewRootDirectoryClient(), nil
	}

	dirPath := strings.TrimSuffix(normalizedPrefix, "/")

	return shareClient.NewDirectoryClient(dirPath), nil
}

// processListObjectsPage processes a single page of list results and adds files to objects.
func processListObjectsPage(page *directory.ListFilesAndDirectoriesResponse, normalizedPrefix string, objects []string) []string {
	for _, fileItem := range page.Segment.Files {
		if fileItem.Name == nil {
			continue
		}

		fileName := *fileItem.Name
		if normalizedPrefix == "" || strings.HasPrefix(fileName, normalizedPrefix) {
			objects = append(objects, fileName)
		}
	}

	return objects
}

// ListObjects lists all files with the given prefix.
func (s *storageAdapter) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	var objects []string

	normalizedPrefix := normalizePrefix(prefix)

	dirClient, err := s.getDirectoryClient(normalizedPrefix)
	if err != nil {
		return nil, err
	}

	pager := dirClient.NewListFilesAndDirectoriesPager(&directory.ListFilesAndDirectoriesOptions{})

	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w with prefix %q: %w", errFailedToListObjects, prefix, err)
		}

		objects = processListObjectsPage(&page, normalizedPrefix, objects)
	}

	return objects, nil
}

// processListDirDirectories processes directory items from a list page.
func processListDirDirectories(directories []*directory.Directory, prefixes []string) []string {
	for _, dirItem := range directories {
		if dirItem.Name == nil {
			continue
		}

		dirName := *dirItem.Name
		if !strings.HasSuffix(dirName, "/") {
			dirName += "/"
		}

		prefixes = append(prefixes, dirName)
	}

	return prefixes
}

// processListDirFiles processes file items from a list page.
func processListDirFiles(files []*directory.File, objects []file.ObjectInfo) []file.ObjectInfo {
	for _, fileItem := range files {
		if fileItem.Name == nil || fileItem.Properties == nil {
			continue
		}

		var size int64
		if fileItem.Properties.ContentLength != nil {
			size = *fileItem.Properties.ContentLength
		}

		var lastModified time.Time
		if fileItem.Properties.LastModified != nil {
			lastModified = *fileItem.Properties.LastModified
		}

		// FileProperty doesn't have ContentType field in directory package
		// We'll use empty string for ContentType as it's not available in directory listing
		objects = append(objects, file.ObjectInfo{
			Name:         *fileItem.Name,
			Size:         size,
			ContentType:  "", // ContentType not available in directory listing
			LastModified: lastModified,
			IsDir:        false,
		})
	}

	return objects
}

// ListDir lists files and directories (prefixes) under the given prefix.
func (s *storageAdapter) ListDir(ctx context.Context, prefix string) ([]file.ObjectInfo, []string, error) {
	var (
		objects  []file.ObjectInfo
		prefixes []string
	)

	normalizedPrefix := normalizePrefix(prefix)

	dirClient, err := s.getDirectoryClient(normalizedPrefix)
	if err != nil {
		return nil, nil, err
	}

	pager := dirClient.NewListFilesAndDirectoriesPager(&directory.ListFilesAndDirectoriesOptions{})

	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			// A missing directory or share also matches os.ErrNotExist, so Stat records it NOT_FOUND.
			if fileerror.HasCode(err, fileerror.ResourceNotFound, fileerror.ParentNotFound, fileerror.ShareNotFound) {
				return nil, nil, fmt.Errorf("%w %q: %w: %w", errFailedToListDirectory, prefix, errObjectNotFound, err)
			}

			return nil, nil, fmt.Errorf("%w %q: %w", errFailedToListDirectory, prefix, err)
		}

		prefixes = processListDirDirectories(page.Segment.Directories, prefixes)
		objects = processListDirFiles(page.Segment.Files, objects)
	}

	return objects, prefixes, nil
}

// isDirectoryExistsError checks if the error indicates the directory already exists.
func isDirectoryExistsError(err error) bool {
	errStr := err.Error()

	return strings.Contains(errStr, "already exists") ||
		strings.Contains(errStr, "ShareAlreadyExists") ||
		strings.Contains(errStr, "ResourceAlreadyExists")
}

// createDirectoryLevel creates a single directory level and handles errors.
func (s *storageAdapter) createDirectoryLevel(ctx context.Context, dirPath string) error {
	dirClient, err := s.getDirectoryClient(dirPath)
	if err != nil {
		return err
	}

	_, err = dirClient.Create(ctx, nil)
	if err != nil && !isDirectoryExistsError(err) {
		return fmt.Errorf("failed to create directory %q: %w", dirPath, err)
	}

	return nil
}

// ensureParentDirectories creates all parent directories for the given file path.
// Azure File Storage requires explicit directory creation for directories to appear in listings.
// This function ensures parent directories are created before file creation, matching
// local filesystem behavior where os.MkdirAll is called automatically.
func (s *storageAdapter) ensureParentDirectories(ctx context.Context, filePath string) error {
	if _, err := s.getShareClient(); err != nil {
		return err
	}

	// Extract parent directory path
	parentDir := getParentDir(filePath)
	if parentDir == "" {
		return nil // File is in root, no parent directories needed
	}

	// Normalize path (remove leading/trailing slashes)
	parentDir = strings.Trim(parentDir, "/")
	if parentDir == "" {
		return nil
	}

	// Split into components and create each level
	components := strings.Split(parentDir, "/")
	currentPath := ""

	for _, component := range components {
		if component == "" || component == "." || component == ".." {
			continue
		}

		if currentPath == "" {
			currentPath = component
		} else {
			currentPath = currentPath + "/" + component
		}

		if err := s.createDirectoryLevel(ctx, currentPath); err != nil {
			return err
		}
	}

	return nil
}

// getParentDir extracts the parent directory path from a file path.
// Example: "dir1/subdir/file.txt" -> "dir1/subdir".
// Example: "file.txt" -> "" (root directory).
func getParentDir(filePath string) string {
	// Remove leading slash if present
	filePath = strings.TrimPrefix(filePath, "/")

	// Find last slash
	lastSlash := strings.LastIndex(filePath, "/")
	if lastSlash == -1 {
		return "" // File is in root
	}

	// Return everything before the last slash
	return filePath[:lastSlash]
}

// getFileClient returns a file client for the given path.
func (s *storageAdapter) getFileClient(name string) (*azfile.Client, error) {
	shareClient, err := s.getShareClient()
	if err != nil {
		return nil, err
	}

	// Normalize the path
	name = strings.TrimPrefix(name, "/")
	dirPath := filepath.Dir(name)
	fileName := filepath.Base(name)

	// Handle root directory case
	if dirPath == "." || dirPath == "" || dirPath == "/" {
		// File is in root directory
		return shareClient.NewRootDirectoryClient().NewFileClient(fileName), nil
	}

	// File is in a subdirectory
	// Normalize directory path (remove leading/trailing slashes)
	dirPath = strings.TrimPrefix(dirPath, "/")
	dirPath = strings.TrimSuffix(dirPath, "/")

	return shareClient.NewDirectoryClient(dirPath).NewFileClient(fileName), nil
}

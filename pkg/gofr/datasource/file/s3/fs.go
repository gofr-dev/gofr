package s3

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"gofr.dev/pkg/gofr/datasource"
	"gofr.dev/pkg/gofr/datasource/file"
)

const (
	defaultTimeout       = 10 * time.Second
	defaultRetryInterval = time.Minute
)

var errRemoveBucketRoot = errors.New("cannot remove the root of the bucket")

type fileSystem struct {
	*file.CommonFileSystem
	adapter *storageAdapter

	// retryInterval is how often the background retry reconnects; a field so tests can shorten it.
	retryInterval time.Duration
}

// Config represents the s3 configuration.
type Config struct {
	// EndPoint is the S3 base endpoint. It is optional on Amazon S3, where the SDK resolves
	// the regional endpoint from Region; set it for S3-compatible services and local emulators.
	EndPoint        string
	BucketName      string // AWS Bucket name
	Region          string // AWS Region
	AccessKeyID     string // Aws configs
	SecretAccessKey string // Aws configs

	// SessionToken is an optional temporary-credentials session token (e.g. AWS STS
	// credentials or scoped Cloudflare R2 API tokens). Leave empty for long-lived
	// access keys.
	SessionToken string

	// Flavor selects provider-specific defaults for S3-compatible services such as
	// Cloudflare R2, MinIO, DigitalOcean Spaces, and Backblaze B2. An empty Flavor
	// targets Amazon S3. See flavor.go for the available presets.
	Flavor Flavor

	// UsePathStyle overrides the Flavor's addressing-style default when non-nil.
	// Path-style addresses objects as host/bucket/key; virtual-hosted-style uses
	// bucket.host/key.
	UsePathStyle *bool
}

// New initializes a new instance of the S3 file system with the provided configuration.
//
// It returns a file.CloudFileSystem, so callers get compile-time access to the
// cloud-specific capabilities (GenerateSignedURL, CreateWithOptions) in addition to
// the standard FileSystem operations.
func New(config *Config) file.CloudFileSystem {
	if config == nil {
		config = &Config{}
	}

	adapter := &storageAdapter{cfg: config}

	return &fileSystem{
		CommonFileSystem: &file.CommonFileSystem{
			Provider:     adapter,
			Location:     config.BucketName,
			ProviderName: "S3", // Set provider name for observability
		},
		adapter:       adapter,
		retryInterval: defaultRetryInterval,
	}
}

// UseLogger sets the logger on both the common file system and the storage adapter.
func (f *fileSystem) UseLogger(logger any) {
	f.CommonFileSystem.UseLogger(logger)

	if l, ok := logger.(datasource.Logger); ok {
		f.adapter.logger = l
	}
}

// Connect tries a single immediate connect; on failure it starts a background retry.
func (f *fileSystem) Connect() {
	if f.IsConnected() {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	if err := f.CommonFileSystem.Connect(ctx); err != nil {
		if f.Logger != nil {
			f.Logger.Errorf("S3 bucket %s not available, starting background retry: %v", f.Location, err)
		}

		go f.startRetryConnect()

		return
	}

	if f.Logger != nil {
		f.Logger.Infof("S3 connection established to bucket %s", f.Location)
	}
}

// startRetryConnect retries the connection every minute until it succeeds.
func (f *fileSystem) startRetryConnect() {
	if f.IsConnected() || f.IsRetryDisabled() {
		return
	}

	ticker := time.NewTicker(f.retryInterval)
	defer ticker.Stop()

	for range ticker.C {
		if f.IsConnected() || f.IsRetryDisabled() {
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)

		err := f.CommonFileSystem.Connect(ctx)

		cancel()

		if err == nil {
			if f.Logger != nil {
				f.Logger.Infof("S3 connection restored to bucket %s", f.Location)
			}

			return
		}

		if f.Logger != nil {
			f.Logger.Debugf("S3 retry failed, will try again: %v", err)
		}
	}
}

// RemoveAll deletes the object dirPath and every object under dirPath + "/". The root of the bucket
// ("", ".", "/" or any path that cleans to one) is refused, so an empty configuration value cannot
// delete the whole bucket.
func (f *fileSystem) RemoveAll(dirPath string) error {
	var msg string

	st := file.StatusError
	start := time.Now()

	defer f.Observe(file.OpRemoveAll, start, &st, &msg)

	if clean := path.Clean(dirPath); clean == "." || clean == "/" {
		msg = fmt.Sprintf("refused to remove %q", dirPath)

		return fmt.Errorf("%w: %q", errRemoveBucketRoot, dirPath)
	}

	ctx := context.Background()
	dir := strings.TrimRight(dirPath, "/")

	keys, err := f.adapter.ListObjects(ctx, dir)
	if err != nil {
		msg = fmt.Sprintf("failed to list objects: %v", err)

		return err
	}

	for _, key := range keys {
		// S3 lists by plain prefix, so "logs" also returns "logs.txt" and "logs-archive/...".
		if key != dir && !strings.HasPrefix(key, dir+"/") {
			continue
		}

		if err := f.adapter.DeleteObject(ctx, key); err != nil {
			msg = fmt.Sprintf("failed to delete %q: %v", key, err)

			return err
		}
	}

	st = file.StatusSuccess
	msg = fmt.Sprintf("Directory %q and all contents deleted successfully", dirPath)

	return nil
}

// ReadDir lists what is directly inside dir, with or without a trailing "/". Both "" and "." list the
// root of the bucket.
func (f *fileSystem) ReadDir(dir string) ([]file.FileInfo, error) {
	if dir == "." {
		dir = ""
	}

	// S3 lists by plain prefix, and "logs" would return the folder "logs/" itself.
	if dir != "" && !strings.HasSuffix(dir, "/") {
		dir += "/"
	}

	return f.CommonFileSystem.ReadDir(dir)
}

// Stat returns the metadata of an object or a folder. Its Name is the last element of name.
func (f *fileSystem) Stat(name string) (file.FileInfo, error) {
	info, err := f.CommonFileSystem.Stat(name)
	if err != nil {
		return nil, err
	}

	return baseNameInfo{FileInfo: info}, nil
}

// baseNameInfo reports the last path element as the name; the shared Stat reports the whole key.
type baseNameInfo struct {
	file.FileInfo
}

func (i baseNameInfo) Name() string { return path.Base(i.FileInfo.Name()) }

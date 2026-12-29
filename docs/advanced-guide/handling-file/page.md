---
description: "Read and write files across S3, GCS, Azure Blob, FTP, SFTP, and the local disk through GoFr's unified file store API — one interface, many storage backends."
nextjs:
  metadata:
    title: "Handling Files in GoFr — Unified File Store API"
    description: "Read and write files across S3, GCS, Azure Blob, FTP, SFTP, and the local disk through GoFr's unified file store API — one interface, many storage backends."
---

# Handling File

GoFr simplifies the complexity of working with different file stores by offering a uniform API. This allows developers to interact with different storage systems using the same set of methods, without needing to understand the underlying implementation details of each file store.

## USAGE

By default, local file-store is initialized and user can access it from the context.

GoFr also supports FTP/SFTP file-store. Developers can also connect and use their cloud storage bucket as a file-store. Following cloud storage options are currently supported:

- **AWS S3**
- **Google Cloud Storage (GCS)**
- **Azure File Storage**

The file-store can be initialized as follows:

### FTP file-store

```go
package main

import (
	"gofr.dev/pkg/gofr"

	"gofr.dev/pkg/gofr/datasource/file/ftp"
)

func main() {
	app := gofr.New()

	app.AddFileStore(ftp.New(&ftp.Config{
		Host:      "127.0.0.1",
		User:      "user",
		Password:  "password",
		Port:      21,
		RemoteDir: "/ftp/user",
	}))

	app.Run()
}
```

> FTP reads use their own connections, next to the one connection GoFr keeps for listing, stat, delete and writes:
> - each file opened for reading holds one connection until it is closed;
> - each `ReadAt` call opens one more connection while it runs, even though the file is already open (`Seek` replaces the file's connection, so it doesn't add one);
> - `RemoveAll` on a server without `MLST` opens one more connection while it runs, to list hidden files.
>
> So the FTP account needs to allow 1 session, plus one per open file, plus one per `ReadAt` running at the same time; an open file that is read with `ReadAt` needs 3. On a server that limits a user (or an IP address) to fewer sessions, the read that goes over the limit fails with a connection or login error, for example vsftpd's `421 There are too many connections from your internet address`. Raise the limit (`max_per_ip` / `max_clients` in vsftpd) or use an account without one.

### SFTP file-store

```go
package main

import (
	"golang.org/x/crypto/ssh/knownhosts"

	"gofr.dev/pkg/gofr"

	"gofr.dev/pkg/gofr/datasource/file/sftp"
)

func main() {
	app := gofr.New()

	hostKeyCallback, err := knownhosts.New("/home/user/.ssh/known_hosts")
	if err != nil {
		app.Logger().Fatalf("failed to load known hosts: %v", err)
	}

	app.AddFileStore(sftp.New(sftp.Config{
		Host:            "127.0.0.1",
		User:            "user",
		Password:        "password",
		Port:            22,
		HostKeyCallBack: hostKeyCallback,
	}))

	app.Run()
}
```

The SSH client refuses to connect without a `HostKeyCallBack`. Use `ssh.InsecureIgnoreHostKey()` from `golang.org/x/crypto/ssh` only for local testing, never in production.

If the connection fails (server unreachable, credentials or host key rejected), GoFr logs the error and every file call on the SFTP store (except ChDir, which is never supported) returns an error saying the SFTP client is not connected. The SFTP store does not reconnect yet, so restart the application once the server is reachable.

### AWS S3 Bucket as File-Store

To run S3 File-Store locally we can use localstack,
`docker run --rm -it -p 4566:4566 -p 4510-4559:4510-4559 localstack/localstack`

```go
package main

import (
	"gofr.dev/pkg/gofr"

	"gofr.dev/pkg/gofr/datasource/file/s3"
)

func main() {
	app := gofr.New()

	// For temporary credentials (AWS STS), set Config.SessionToken.
	// BaseEndpoint is not necessary while connecting to AWS as it automatically resolves it on the basis of region.
	// However, in case we are using any other AWS compatible service, such like running or testing locally, then this needs to be set.
	// Note that locally, AccessKeyID & SecretAccessKey is not checked if we use localstack.
	app.AddFileStore(s3.New(&s3.Config{
		EndPoint:        "http://localhost:4566",
		BucketName:      "gofr-bucket-2",
		Region:          "us-east-1",
		AccessKeyID:     app.Config.Get("AWS_ACCESS_KEY_ID"),
		SecretAccessKey: app.Config.Get("AWS_SECRET_ACCESS_KEY"),
	}))

	app.Run()
}
```

> Note: The current implementation supports handling only one bucket at a time,
> as shown in the example with `gofr-bucket-2`. Bucket switching mid-operation is not supported.

#### S3-Compatible Providers (Cloudflare R2, MinIO, and more)

The same `s3` file store works with any S3-compatible object storage. These providers differ from AWS in a few details that matter for connecting and for signed URLs: the addressing style (path-style vs virtual-hosted), the region used to sign requests, and whether they accept the integrity checksums that the AWS SDK adds to uploads by default.

Set `Config.Flavor` to apply the right defaults for your provider:

| Flavor | Provider | Notes |
|--------|----------|-------|
| `s3.FlavorAWS` (default, empty) | Amazon S3 | Path-style addressing (unchanged from earlier releases). |
| `s3.FlavorR2` | Cloudflare R2 | Signs with region `auto`; disables the SDK's upload checksum. |
| `s3.FlavorMinIO` | MinIO | Path-style; disables the SDK's upload checksum. |
| `s3.FlavorSpaces` | DigitalOcean Spaces | Virtual-hosted addressing. |
| `s3.FlavorB2` | Backblaze B2 | Path-style; disables the SDK's upload checksum. |
| `s3.FlavorGeneric` | Any other S3-compatible endpoint | Path-style; combine with explicit `Config` overrides. |

Example — Cloudflare R2:

```go
app.AddFileStore(s3.New(&s3.Config{
	Flavor:          s3.FlavorR2,
	EndPoint:        "https://<accountid>.r2.cloudflarestorage.com",
	BucketName:      "my-bucket",
	AccessKeyID:     app.Config.Get("R2_ACCESS_KEY_ID"),
	SecretAccessKey: app.Config.Get("R2_SECRET_ACCESS_KEY"),
}))
```

For a provider not listed above, use `s3.FlavorGeneric` together with the relevant overrides:

```go
usePathStyle := true

app.AddFileStore(s3.New(&s3.Config{
	Flavor:          s3.FlavorGeneric,
	EndPoint:        "https://storage.example.com",
	BucketName:      "my-bucket",
	Region:          "us-east-1",
	UsePathStyle:    &usePathStyle, // overrides the flavor's addressing-style default
	AccessKeyID:     app.Config.Get("S3_ACCESS_KEY_ID"),
	SecretAccessKey: app.Config.Get("S3_SECRET_ACCESS_KEY"),
}))
```

> **Notes:**
> - `Config.SessionToken` is available for temporary credentials (AWS STS or scoped R2 API tokens).
> - `Config.UsePathStyle` (a `*bool`) overrides the flavor's addressing default when set; leave it `nil` to use the flavor default.
> - Signed URLs (see [Cloud-Specific Operations](#cloud-specific-operations)) work across all flavors — the URL host follows the resolved addressing style so links resolve correctly.

> **S3 semantics to be aware of:**
> - **`Create` does not require a parent "directory".** S3 has no real directories — a prefix comes into existence with the first object stored under it — so `Create("uploads/2026/report.txt")` succeeds even when nothing else exists under `uploads/`. Unlike the local filesystem, no parent-directory check is performed and no `ErrOperationNotPermitted` is returned for a missing parent.
> - **A file handle is for streaming reads _or_ `ReadAll()`, not both.** `Read`/`ReadAt` stream bytes from the object, while `ReadAll()` decodes the whole object as CSV/JSON/text. Mixing them on the same handle — e.g. a `Read` followed by `ReadAll()` — is not supported, because `ReadAll()` consumes from wherever the last `Read` left off. Open a fresh handle for each mode.
> - **Backends that omit `Content-Length`.** Some S3-compatible responses (notably certain Cloudflare R2 responses) omit the object size. `Read` streams such an object and `ReadAt` works through the range read, so the missing size no longer blocks it. Size-dependent operations such as `Seek` relative to the end still treat the size as unknown.
> - **Shared file-store behavior.** The S3 store runs on the same shared layer as GCS and Azure, so it follows their rules: `Stat` on a name with no extension is a folder only if keys exist under `name/`; `Rename` copies and deletes across folders and extensions; `ReadDir` entries, `Stat` results and opened files are named by their last path element; `Getwd` returns the bucket name. The old S3-only rule that treated names starting with `0` as binary files is gone.
> - **Observability.** Every operation is recorded in the `app_file_stats` histogram (provider label `S3`) and logged at `DEBUG` level. A missing object is recorded with `status=NOT_FOUND` instead of `ERROR`. The earlier `AWS_S3` log lines are no longer emitted.
> - **`EndPoint` is optional on AWS.** Leave `Config.EndPoint` empty and the SDK resolves the regional endpoint from `Region`. Set it only for S3-compatible services or a local emulator.
> - **Writes stream as a multipart upload.** Data written to a created file is sent in 5 MiB parts as each part fills, so memory is bounded to one part per open file. `Close` uploads the last part and completes the object, and returns any upload error; if a part fails the upload is aborted and later `Write` and `Close` calls return that error. An object smaller than one part is sent with a single request on `Close`. Each part carries a CRC32 checksum, which is passed back when the upload completes (as the AWS SDK's upload manager does), unless the flavor only calculates checksums when required.
> - **A file from `Open` can still be written.** As in earlier releases, `Write` and `WriteAt` on a handle from `Open` replace the object at once: at offset 0 the object becomes the written bytes, and at any other offset (after a `Read` or `Seek`) the bytes before the offset and after the written ones are kept. A later `Read`, `ReadAt` or `Size` sees the new bytes. Each call downloads and re-uploads the whole object, so use `Create` to write more than a little. Handles from `Create` stream as described above. `OpenFile` ignored its flags in earlier releases, so on an existing object it still returns that same readable and writable handle for any flags except `os.O_TRUNC` with `os.O_WRONLY` or `os.O_RDWR`, which returns a streaming handle (it cannot be read, and the object is replaced when it is closed, even if nothing was written). A missing object is created and streams only when `os.O_WRONLY` or `os.O_RDWR` is combined with `os.O_CREATE`, `os.O_APPEND` or `os.O_TRUNC`; otherwise `OpenFile` returns `file.ErrFileNotFound`. `os.O_APPEND` does not append: a write at offset 0 replaces the object, as before. Each `Write` sends `Content-Type` from the file extension and `Content-Disposition: attachment`, as before.
> - **Add an `AbortIncompleteMultipartUpload` lifecycle rule.** A process that dies between parts leaves an incomplete multipart upload that is stored, and billed, until it is aborted. Add a bucket lifecycle rule that aborts incomplete multipart uploads after a few days (for example `AbortIncompleteMultipartUpload` with `DaysAfterInitiation: 7`).
> - **Bucket permissions.** On `Connect`, GoFr checks the bucket with `HeadBucket`. If that call is refused with 403 / `AccessDenied` (for example a policy without `s3:ListBucket`), the client is kept and a warning is logged, so setups with object-only permissions keep working. Any other failure, such as a missing bucket, still fails the connection and starts the background retry.

### Google Cloud Storage (GCS) Bucket as File-Store

**Local Setup with fake-gcs-server:**

1. Start fake-gcs-server with HTTP:
```bash
docker run -d --name fake-gcs-server -p 4443:4443 \
  fsouza/fake-gcs-server -scheme http -port 4443
```

2. Create a bucket:
```bash
curl -X POST http://localhost:4443/storage/v1/b?project=my-project-id \
  -H "Content-Type: application/json" \
  -d '{"name":"my-bucket"}'
```

3. Set environment variable in your `configs/.env` file:
```bash
STORAGE_EMULATOR_HOST=localhost:4443
```

4. Connect to GCS in your application:

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/file/gcs"
)

func main() {
	app := gofr.New()

	// Local setup with fake-gcs-server (uses STORAGE_EMULATOR_HOST)
	app.AddFileStore(gcs.New(&gcs.Config{
		BucketName: "my-bucket",
		ProjectID:  "my-project-id",
	}))

	app.Run()
	app.Run()
}
```

**Production Setup:**

For production, authenticate using one of these methods:

```go
// Option 1: Using GOOGLE_APPLICATION_CREDENTIALS environment variable
// Set: export GOOGLE_APPLICATION_CREDENTIALS=/path/to/credentials.json
app.AddFileStore(gcs.New(&gcs.Config{
	BucketName: "my-bucket",
	ProjectID:  "my-project-id",
}))

// Option 2: Using CredentialsJSON directly
credJSON, _ := os.ReadFile("gcs-credentials.json")
app.AddFileStore(gcs.New(&gcs.Config{
	BucketName:      "my-bucket",
	CredentialsJSON: string(credJSON),
	ProjectID:       "my-project-id",
}))
```

> **Note:** 
> - When `STORAGE_EMULATOR_HOST` is set, the client automatically connects to the local emulator without authentication.
> - For production, use either `GOOGLE_APPLICATION_CREDENTIALS` environment variable or `CredentialsJSON` config field
> - Currently supports one bucket per file-store instance

### Azure File Storage as File-Store

Azure File Storage provides fully managed file shares in the cloud. To use Azure File Storage with GoFr:

```go
package main

import (
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/datasource/file/azure"
)

func main() {
	app := gofr.New()

	// Create Azure File Storage filesystem
	fs, err := azure.New(&azure.Config{
		AccountName: "mystorageaccount",
		AccountKey:  "myaccountkey",
		ShareName:   "myshare",
		// Endpoint is optional, defaults to https://{AccountName}.file.core.windows.net
		// Endpoint: "https://custom-endpoint.file.core.windows.net",
	})

	if err != nil {
		app.Logger().Fatalf("Failed to initialize Azure File Storage: %v", err)
	}

	app.AddFileStore(fs)

	app.Run()
}
```

> **Note:** 
> - Azure File Storage uses file shares (similar to S3 buckets or GCS buckets)
> - Authentication requires both `AccountName` and `AccountKey`
> - The `Endpoint` field is optional and defaults to `https://{AccountName}.file.core.windows.net`
> - Currently supports one file share per file-store instance
> - The implementation automatically retries connection if the initial connection fails
> - **Automatic parent directory creation**: When creating files in nested paths (e.g., `dir1/subdir/file.txt`), parent directories are automatically created, matching local filesystem behavior
> - **Content type detection**: Content types are automatically detected based on file extensions (e.g., `.json` → `application/json`, `.txt` → `text/plain`)
> - **Large files**: Files are uploaded in 4 MiB ranges, so writing, copying and renaming work for files of any size the share allows. A file being written is held in memory until `Close`
> - **Failed uploads**: If the upload in `Close` or in a copy fails, the store removes the file it created or emptied for that write or copy and returns the error. A failed `Rename` keeps the original file

## Cloud-Specific Operations

Beyond the standard filesystem interface, some cloud storage providers support richer capabilities — setting file metadata on upload and generating secure, time-limited download URLs. These are available through the `CloudFileSystem` interface.

> **Note:** These operations are currently supported by **Google Cloud Storage (GCS)** and **AWS S3** (including S3-compatible providers such as Cloudflare R2, MinIO, DigitalOcean Spaces, and Backblaze B2 — see [S3-Compatible Providers](#s3-compatible-providers-cloudflare-r2-minio-and-more)). Other cloud providers may gain support in future releases.

### Checking Cloud Support

Use `file.AsCloud()` to safely check whether the configured file store supports cloud-specific operations. This avoids a raw type assertion and returns a typed interface:

```go
import "gofr.dev/pkg/gofr/datasource/file"

cfs, ok := file.AsCloud(c.File)
if !ok {
    return nil, file.ErrSignedURLsNotSupported
}
```

### Uploading a File with Metadata

`CreateWithOptions` works like `Create` but lets you set a `Content-Type`, `Content-Disposition`, and arbitrary key-value metadata on the object at upload time:

```go
f, err := cfs.CreateWithOptions(c, "reports/q1.csv", &file.FileOptions{
    ContentType:        "text/csv",
    ContentDisposition: `attachment; filename="q1.csv"`,
    Metadata: map[string]string{
        "uploaded-by":    "invoice-service",
        "report-quarter": "Q1-2026",
    },
})
if err != nil {
    return nil, err
}
defer f.Close()

_, err = f.Write(csvData)
```

Setting `ContentDisposition` ensures browsers download the file as an attachment rather than attempting to render it inline. Custom `Metadata` fields are stored on the object as user metadata (visible in the GCS console/`gsutil` output, or as `x-amz-meta-*` headers on S3 and S3-compatible providers).

### Generating a Signed URL

`GenerateSignedURL` creates a time-limited, pre-authenticated URL that allows anyone with the link to download the file — no cloud credentials required on the client side:

```go
url, err := cfs.GenerateSignedURL(c, "reports/q1.csv", 15*time.Minute, nil)
if err != nil {
    return nil, err
}

return url, nil
```

Pass `FileOptions` as the last argument to override the `Content-Disposition` header that the signed URL serves — useful when the object was uploaded without a disposition header but you want the browser to treat it as a download:

```go
url, err := cfs.GenerateSignedURL(c, "reports/q1.csv", 1*time.Hour, &file.FileOptions{
    ContentDisposition: `attachment; filename="report.csv"`,
})
```

> **Note:**
> - On **GCS**, signed URLs use the parsed service-account key when `CredentialsJSON` is set, otherwise they fall back to IAM-based signing (which requires the `iam.serviceAccounts.signBlob` permission).
> - On **S3** and S3-compatible providers, the URL is signed locally with AWS Signature Version 4 using the configured access key — no extra permission is needed.
> - The URL is pre-authenticated — anyone who has it can download the file until it expires.
> - Expiry is measured from the moment `GenerateSignedURL` is called.
> - `file.AsCloud` returns `(nil, false)` for local, FTP, and SFTP file stores — always check the `ok` result.

### Creating Directory

To create a single directory

```go
err := ctx.File.Mkdir("my_dir",os.ModePerm)
```

To create subdirectories as well

```go
err := ctx.File.MkdirAll("my_dir/sub_dir", os.ModePerm)
```

### Get current Directory

```go
currentDir, err := ctx.File.Getwd()
```

### Change current Directory

To switch to parent directory

```go
currentDir, err := ctx.File.Chdir("..")
```

To switch to another directory in same parent directory

```go
currentDir, err := ctx.File.Chdir("../my_dir2")
```

To switch to a subfolder of the current directory

```go
currentDir, err := ctx.File.Chdir("sub_dir")
```

> Note: This method attempts to change the directory, but S3's flat structure and fixed bucket
> make this operation inapplicable. Similarly, GCS uses a flat structure where directories are simulated through object prefixes.
> Azure File Storage supports directory operations natively, so `Chdir` works as expected.

### Read a Directory

The ReadDir function reads the specified directory and returns a sorted list of its entries as FileInfo objects. Each FileInfo object provides access to its associated methods, eliminating the need for additional stat calls.

If an error occurs during the read operation, ReadDir returns the successfully read entries up to the point of the error along with the error itself. Passing "." as the directory argument returns the entries for the current directory.

```go
entries, err := ctx.File.ReadDir("../testdir")

for _, entry := range entries {
    entryType := "File"

    if entry.IsDir() {
        entryType = "Dir"
    }

    fmt.Printf("%v: %v Size: %v Last Modified Time : %v\n", entryType, entry.Name(), entry.Size(), entry.ModTime())
}
```

> Note: In S3 and GCS, directories are represented as prefixes of file keys/object names. This method retrieves file
> entries only from the immediate level within the specified directory. Azure File Storage supports native directory
> structures, so `ReadDir` works with actual directories.

### Creating and Save a File with Content

```go
file, err := ctx.File.Create("my_file.text")
if err != nil {
	return nil, err
}

_, _ = file.Write([]byte("Hello World!"))

// Closes and saves the file.
file.Close()
```

> Note: If the store cannot start writing the file (for example, the local process lacks permission, or the name is empty on GCS, Azure or FTP), `Create`, `CreateWithOptions` and `OpenFile` with `os.O_CREATE` or `os.O_TRUNC` return the error. They also return a non-nil file whose `Write` and `Close` return the same error, so code that ignores the error does not panic.

> **Note for Azure File Storage:**
> - Files can be created in nested directories (e.g., `dir1/subdir/file.txt`). Parent directories are automatically created if they don't exist
> - Content types are automatically detected based on file extensions (e.g., `.json`, `.txt`, `.csv`, `.xml`, `.html`, `.pdf`)
> - This behavior matches local filesystem operations for consistency

### Reading file as CSV/JSON/TEXT

GoFr support reading CSV/JSON/TEXT files line by line.

```go
reader, err := file.ReadAll()

for reader.Next() {
	var b string

	// For reading CSV/TEXT files user need to pass pointer to string to SCAN.
	// In case of JSON user should pass structs with JSON tags as defined in encoding/json.
	err = reader.Scan(&b)

	fmt.Println(b)
}
```

### Opening and Reading Content from a File

To open a file with default settings, use the `Open` command, which provides read and seek permissions only. For write permissions, use `OpenFile` with the appropriate file modes.

> Note: On GCS, Azure File Storage and FTP, `OpenFile` opens a file either for reading or for writing through the store, and a write replaces the stored file. So `os.O_RDWR` on its own returns an error; combine it with `os.O_CREATE` or `os.O_TRUNC` to write the file. On these stores, `WriteAt` and `Seek` on a file being written return an error. The `os.O_RDWR` and `WriteAt` part of the example below works only on the local file system.

```go
csvFile, _ := ctx.File.Open("my_file.csv")

b := make([]byte, 200)

// Read reads up to len(b) bytes into b.
_, _ = file.Read(b)

csvFile.Close()

// Local file system only: open for reading and writing in place.
csvFile, err = ctx.File.OpenFile("my_file.csv", os.O_RDWR, os.ModePerm)

// WriteAt writes the buffer content at the specified offset.
_, err = csvFile.WriteAt([]byte("test content"), 4)
if err != nil {
     return nil, err
}
```

> Note: For the local store, S3, GCS, Azure and FTP, `ReadAt` follows `io.ReaderAt`: when it fills fewer than `len(b)` bytes it returns an error. That error is `io.EOF` when the read reached the end of the file, including a read that starts exactly at the end, or the storage error (for example a dropped connection) otherwise, together with the bytes read before it. A negative offset, or one past the end of the file, returns `file.ErrOutOfRange`.

> Note: For the local store, S3, GCS, Azure and FTP, `Open` (and `OpenFile` with read-only flags) returns `file.ErrFileNotFound` (`os.ErrNotExist`) only when the file does not exist. Any other storage error, such as a store that has not connected yet, a denied request, or on the local store a path through a regular file (`data.txt/x` gives `not a directory`), is returned as is, so it is not mistaken for a missing file.

> Note: On the local file system, `Open` and `OpenFile` behave like the `os` functions of the same name and return `os` errors, except that a missing file returns `file.ErrFileNotFound`. Check for it with `errors.Is(err, file.ErrFileNotFound)`, which also matches `os.ErrNotExist`. If `Create` cannot create the file, it returns the error, and the returned file's `Write` and `Close` return it too. As on the other stores, `Seek` returns an error matching `file.ErrOutOfRange` for a negative offset or, on a file opened only for reading, one past the end. A file opened for writing can seek past the end, where a later `Write` extends it.

### Getting Information of the file/directory

Stat retrieves details of a file or directory, including its name, size, last modified time, and type (such as whether it is a file or folder)

```go
file, _ := ctx.File.Stat("my_file.text")
entryType := "File"

if entry.IsDir() {
     entryType = "Dir"
}

fmt.Printf("%v: %v Size: %v Last Modified Time : %v\n", entryType, entry.Name(), entry.Size(), entry.ModTime())
```

> Note: In S3 and GCS, `Stat` looks for an object with the exact name first. If none exists, the name is a folder only when keys exist under `name/`, whether or not it has a file extension. A missing name returns an error. A folder reports a size of 0, and its modification time comes from the first object under it.
>
> Azure File Storage supports native file and directory structures, so `Stat` returns accurate metadata for both files and directories.

### Rename/Move a File

To rename or move a file, provide source and destination fields.
In case of renaming a file provide current name as source, new_name in destination.
To move file from one location to another provide current location as source and new location as destination.

```go
err := ctx.File.Rename("old_name.text", "new_name.text")
```

> Note: On the local file system, `Rename` behaves like `os.Rename` and also creates any missing parent directories of the destination. Across filesystems, only a regular file can be moved: it is copied with its mode and modification time, and then the original is removed. Moving a directory or symlink to another filesystem returns the error from `os.Rename`.

### Deleting Files

`Remove` deletes a single file

> Note: Currently, the S3 package supports the deletion of unversioned files from general-purpose buckets only. Directory buckets and versioned files are not supported for deletion by this method. GCS supports deletion of both files and empty directories. Azure File Storage supports deletion of both files and empty directories.

```go
err := ctx.File.Remove("my_dir")
```

The `RemoveAll` command deletes all subdirectories as well. If you delete the current working directory, such as "../currentDir", the working directory is left as it is, so change to an existing directory before you use relative paths again.

> Note: S3, GCS, Azure File Storage and FTP handle both files and directories. In S3, `RemoveAll("logs")` deletes the object `logs` and everything under `logs/`, but not `logs.txt` or `logs-archive/`. It returns an error for the root of the bucket (`""`, `"."` or `"/"`) and deletes nothing.
>
> On FTP, `RemoveAll` deletes the files and subdirectories under the path and then the directory itself, without changing the connection's working directory. `RemoveAll` returns an error and deletes nothing for the store root (`"."`, `"/"` or any spelling that cleans to one), so it never empties `RemoteDir`. An empty path deletes nothing and returns no error, as in the local file store. A path that leads outside `RemoteDir` (`..`) returns an error too.
>
> If one entry cannot be deleted, `RemoveAll` goes on with the other entries and returns the errors at the end. On a server without `MLST` (for example vsftpd), the walk lists with `LIST -a` on one extra connection that it opens for the call and closes, so hidden files such as `.env` or `.git` are deleted too; listings by `ReadDir` are not changed. If the server refuses `LIST -a`, the walk uses the plain listing, and `RemoveAll` returns an error for a directory that still holds hidden files.

```go
err := ctx.File.RemoveAll("my_dir/my_text")
```

> GoFr supports relative paths, allowing locations to be referenced relative to the current working directory. However, since S3 and GCS use
> a flat file structure, all methods require a full path relative to the bucket. Azure File Storage supports native directory structures,
> so relative paths work as expected with directory navigation.

> Errors have been skipped in the example to focus on the core logic, it is recommended to handle all the errors.

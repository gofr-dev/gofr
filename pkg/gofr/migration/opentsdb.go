package migration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gofr.dev/pkg/gofr/container"
)

type openTSDBDS struct {
	container.OpenTSDB
	filePath string
}

type openTSDBMigrator struct {
	filePath string
	migrator
	mu sync.Mutex

	// afterTempCreated runs after the temporary file has been created and
	// before anything is written to it. It is nil in production; tests set
	// it to observe that the migration file target is still absent during
	// that window.
	afterTempCreated func()
}

type tsdbMigrationRecord struct {
	Version   int64  `json:"version"`
	Method    string `json:"method"`
	StartTime string `json:"start_time"`
	Duration  int64  `json:"duration"`
}

const (
	dirPerm = 0755
	// defaultMigrationFilePerm is used when the migration file does not exist yet.
	defaultMigrationFilePerm = 0644
	// tempFilePerm is the requested mode for a new temporary file. It is 0666
	// so the process umask decides the final mode, the same way os.Create
	// does; a fixed mode would ignore the umask and can leave the file
	// world-readable.
	tempFilePerm = 0o666
	// maxTempFileAttempts bounds the retries on a random temporary file name
	// colliding with a file another instance already created.
	maxTempFileAttempts = 10
	// tempFilePrefix matches the glob tests use to find leftover temp files.
	tempFilePrefix = ".gofr_migrations-"
)

// apply initializes openTSDBMigrator using the openTsdbDS.
func (ds openTSDBDS) apply(m migrator) migrator {
	return &openTSDBMigrator{ // Return pointer to avoid copying the mutex
		filePath: ds.filePath,
		migrator: m,
	}
}

// checkAndCreateMigrationTable ensures the migration directory and file structure exists.
// It only creates an empty file if no migration file exists at all.
func (om *openTSDBMigrator) checkAndCreateMigrationTable(c *container.Container) error {
	om.mu.Lock()
	defer om.mu.Unlock()

	// Ensure directory exists
	dir := filepath.Dir(om.filePath)
	if dir != "." {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return fmt.Errorf("failed to create migration directory %q: %w", dir, err)
		}
	}

	// Check if file exists and is readable
	if _, err := os.Stat(om.filePath); err == nil {
		// File exists, validate it's proper JSON
		return om.validateExistingFile(c)
	} else if !os.IsNotExist(err) {
		// Some other error accessing the file
		return fmt.Errorf("unexpected error stating migration file: %w", err)
	}

	// File doesn't exist, create empty migration file
	return om.createEmptyMigrationFile(c)
}

// validateExistingFile checks if the existing migration file is valid JSON.
func (om *openTSDBMigrator) validateExistingFile(c *container.Container) error {
	file, err := os.Open(om.filePath)
	if err != nil {
		return fmt.Errorf("failed to open existing migration file: %w", err)
	}
	defer file.Close()

	var migrations []tsdbMigrationRecord
	if err = json.NewDecoder(file).Decode(&migrations); err != nil {
		c.Errorf("Existing migration file is corrupted: %v", err)
		return fmt.Errorf("existing migration file contains invalid JSON: %w", err)
	}

	c.Debugf("Found existing migration file with %d migrations", len(migrations))

	return nil
}

// createEmptyMigrationFile creates a new empty migration file.
// It writes "[]" to a temporary file in the same directory and publishes it
// into place, so concurrent instances never observe an empty file. The
// temporary file is created with mode 0666 so the process umask decides its
// permissions, the same way development's plain os.Create did. If the target
// already exists (another instance created it), that is treated as success.
func (om *openTSDBMigrator) createEmptyMigrationFile(c *container.Container) error {
	tmpFile, err := createMigrationTempFile(filepath.Dir(om.filePath))
	if err != nil {
		return fmt.Errorf("failed to create temporary file: %w", err)
	}

	tmpFilePath := tmpFile.Name()

	defer func() {
		_ = tmpFile.Close()

		_ = os.Remove(tmpFilePath) // Clean up temp file if it was not published
	}()

	// The target must still be absent here: the temp file exists, nothing
	// has been written yet, and the migration file has not been published.
	if om.afterTempCreated != nil {
		om.afterTempCreated()
	}

	// Write "[]" to the temp file.
	if _, err := tmpFile.WriteString("[]"); err != nil {
		return fmt.Errorf("failed to initialize migration file: %w", err)
	}

	// Close the temp file first: Windows cannot rename a file that is still open
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary file: %w", err)
	}

	if err := publishMigrationFile(tmpFilePath, om.filePath); err != nil {
		return err
	}

	c.Debugf("Created new migration file: %s", om.filePath)

	return nil
}

// createMigrationTempFile creates a uniquely named empty file in dir. O_EXCL
// makes the creation fail instead of truncating a file another instance
// already owns, and the random name keeps concurrent instances from colliding.
func createMigrationTempFile(dir string) (*os.File, error) {
	var err error

	for range maxTempFileAttempts {
		var name string

		name, err = migrationTempFileName(dir)
		if err != nil {
			return nil, err
		}

		var f *os.File

		f, err = os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, tempFilePerm)
		if err == nil {
			return f, nil
		}

		if !os.IsExist(err) {
			return nil, err
		}
	}

	return nil, err
}

// migrationTempFileName returns a temp file path in dir with a
// cryptographically random suffix.
func migrationTempFileName(dir string) (string, error) {
	var suffix [8]byte

	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("failed to generate temporary file name: %w", err)
	}

	return filepath.Join(dir, tempFilePrefix+hex.EncodeToString(suffix[:])+".tmp"), nil
}

// publishMigrationFile publishes tempPath as target. os.Link comes first
// because it fails when the target already exists, which means another
// instance created the migration file first and its content must be kept.
// Hard links are not supported everywhere - FUSE mounts report
// "operation not supported" - so when Link fails for any other reason the
// temp file is renamed into place instead, but only while the target is
// still absent, so an existing migration file is never overwritten.
func publishMigrationFile(tempPath, target string) error {
	err := os.Link(tempPath, target)
	if err == nil || os.IsExist(err) {
		return nil
	}

	if _, statErr := os.Stat(target); statErr == nil {
		return nil // the target appeared while we were linking
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("failed to create migration file: %w", err)
	}

	if err = os.Rename(tempPath, target); err != nil && !os.IsExist(err) {
		return fmt.Errorf("failed to create migration file: %w", err)
	}

	return nil
}

// getAppliedMigrations reads JSON file to find every applied migration version.
func (om *openTSDBMigrator) getAppliedMigrations(c *container.Container) (map[int64]struct{}, error) {
	om.mu.Lock()
	defer om.mu.Unlock()

	migrations, err := om.loadMigrationsUnsafe()
	if err != nil {
		return nil, fmt.Errorf("opentsdb: %w", err)
	}

	c.Debugf("JSON migration file applied migrations: %v", len(migrations))

	applied, err := om.migrator.getAppliedMigrations(c)
	if err != nil {
		return nil, err
	}

	for _, m := range migrations {
		applied[m.Version] = struct{}{}
	}

	return applied, nil
}

// beginTransaction delegates to base migrator.
func (om *openTSDBMigrator) beginTransaction(c *container.Container) (transactionData, error) {
	return om.migrator.beginTransaction(c)
}

// commitMigration records a new migration in a JSON file in a thread-safe manner.
// It prevents duplicates and delegates the actual migration logic to the embedded migrator.
func (om *openTSDBMigrator) commitMigration(c *container.Container, data *transactionData) error {
	// First, delegate to base migrator to perform the actual migration
	if err := om.migrator.commitMigration(c, data); err != nil {
		return err
	}

	if !data.UsedDatasources[dsOpenTSDB] {
		return nil
	}

	// Then record it in our JSON file
	om.mu.Lock()
	defer om.mu.Unlock()

	// Load existing migrations from file
	migrations, err := om.loadMigrationsUnsafe()
	if err != nil {
		return fmt.Errorf("failed to load existing migrations: %w", err)
	}

	// Skip if migration already exists
	if migrationExists(migrations, data.MigrationNumber) {
		c.Debugf("Migration %v already exists in JSON file, skipping JSON update", data.MigrationNumber)
		return nil
	}

	// Add new migration entry
	newRecord := tsdbMigrationRecord{
		Version:   data.MigrationNumber,
		Method:    migrationMethodUP,
		StartTime: data.StartTime.Format(time.RFC3339),
		Duration:  time.Since(data.StartTime).Milliseconds(),
	}
	migrations = append(migrations, newRecord)

	// Atomically write updated migration list to file
	if err := om.writeMigrationsAtomically(migrations); err != nil {
		c.Errorf("Failed to write migration to JSON file: %v", err)
		return fmt.Errorf("failed to record migration in JSON file: %w", err)
	}

	c.Debugf("Committed migration %v to JSON file", data.MigrationNumber)

	return nil
}

// loadMigrationsUnsafe loads migrations without acquiring the mutex.
// Should only be called when the mutex is already held.
func (om *openTSDBMigrator) loadMigrationsUnsafe() ([]tsdbMigrationRecord, error) {
	var migrations []tsdbMigrationRecord

	file, err := os.Open(om.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			// File does not exist yet, return empty list
			return migrations, nil
		}

		return nil, fmt.Errorf("failed to open migration file: %w", err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&migrations); err != nil {
		return nil, fmt.Errorf("failed to decode existing migrations: %w", err)
	}

	return migrations, nil
}

// migrationExists checks if a given migration version already exists in the list.
func migrationExists(migrations []tsdbMigrationRecord, version int64) bool {
	for _, existing := range migrations {
		if existing.Version == version {
			return true
		}
	}

	return false
}

// migrationFileMode returns the mode the migration file should have: the mode of
// the file being replaced, or the default when there is no file yet.
func migrationFileMode(filePath string) os.FileMode {
	info, err := os.Stat(filePath)
	if err != nil {
		return defaultMigrationFilePerm
	}

	return info.Mode().Perm()
}

// writeMigrationsAtomically writes the migration list to disk using a unique temp file
// in the same directory, ensuring that the operation is atomic and safe against partial
// writes. Every call gets its own temp file, so concurrent instances cannot rename or
// remove each other's file, and the migration file keeps its permissions across the rename.
func (om *openTSDBMigrator) writeMigrationsAtomically(migrations []tsdbMigrationRecord) error {
	tmpFile, err := os.CreateTemp(filepath.Dir(om.filePath), ".gofr_migrations-*.tmp")
	if err != nil {
		return fmt.Errorf("failed to create temporary file: %w", err)
	}

	tmpFilePath := tmpFile.Name()

	defer func() {
		_ = tmpFile.Close()

		if err != nil {
			_ = os.Remove(tmpFilePath) // Clean up temp file on failure
		}
	}()

	// Write JSON with indentation for readability
	enc := json.NewEncoder(tmpFile)
	enc.SetIndent("", "  ")

	if err = enc.Encode(migrations); err != nil {
		return fmt.Errorf("failed to encode migrations to JSON: %w", err)
	}

	// os.CreateTemp creates the file with 0600. Give it the mode of the file being
	// replaced, because a rename would otherwise reset its permissions.
	if err = tmpFile.Chmod(migrationFileMode(om.filePath)); err != nil {
		return fmt.Errorf("failed to set temporary file permissions: %w", err)
	}

	// Ensure data is flushed to disk
	if err = tmpFile.Sync(); err != nil {
		return fmt.Errorf("failed to sync temporary file: %w", err)
	}

	// Close the temp file first: Windows cannot rename a file that is still open
	if err = tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary file: %w", err)
	}

	// Atomically replace original file with temp file
	if err = os.Rename(tmpFilePath, om.filePath); err != nil {
		return fmt.Errorf("failed to rename temporary file: %w", err)
	}

	return nil
}

// rollback logs the failure and delegates to the base migrator.
func (om *openTSDBMigrator) rollback(c *container.Container, data *transactionData) {
	// writeMigrationsAtomically removes its own temp file on failure. Don't clean up
	// by pattern here: another instance may be writing its own temp file.

	// Delegate to base migrator
	om.migrator.rollback(c, data)
	c.Fatalf("Migration %v failed.", data.MigrationNumber)
}

func (om *openTSDBMigrator) lock(ctx context.Context, cancel context.CancelFunc, c *container.Container, ownerID string) error {
	return om.migrator.lock(ctx, cancel, c, ownerID)
}

func (om *openTSDBMigrator) unlock(c *container.Container, ownerID string) error {
	return om.migrator.unlock(c, ownerID)
}

func (*openTSDBMigrator) name() string {
	return "OpenTSDB"
}

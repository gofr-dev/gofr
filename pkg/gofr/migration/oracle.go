package migration

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr/container"
)

var (
	errInvalidOracleTransaction      = errors.New("invalid Oracle transaction")
	errNestedTransactionNotSupported = errors.New("nested transactions not supported")
)

type oracleDS struct {
	Oracle
}

type oracleMigrator struct {
	Oracle
	migrator
}

// Provides a wrapper to apply the oracle migrator logic.
func (od oracleDS) apply(m migrator) migrator {
	return oracleMigrator{
		Oracle:   od.Oracle,
		migrator: m,
	}
}

const (
	checkAndCreateOracleMigrationTable = `
BEGIN
    EXECUTE IMMEDIATE 'CREATE TABLE gofr_migrations (
        version NUMBER NOT NULL,
        method VARCHAR2(64) NOT NULL,
        start_time TIMESTAMP NOT NULL,
        duration NUMBER NULL,
        PRIMARY KEY (version, method)
    )';
EXCEPTION
    WHEN OTHERS THEN
        IF SQLCODE != -955 THEN RAISE; END IF;
END;
`
	getOracleGoFrMigrationVersions = `
SELECT DISTINCT version
FROM gofr_migrations
`
	insertOracleGoFrMigrationRow = `
INSERT INTO gofr_migrations (version, method, start_time, duration)
VALUES (:1, :2, :3, :4)
`
	checkAndCreateOracleMigrationLocksTable = `
BEGIN
	EXECUTE IMMEDIATE 'CREATE TABLE gofr_migration_locks (
		lock_key VARCHAR2(64) PRIMARY KEY,
		owner_id VARCHAR2(64) NOT NULL,
		expires_at TIMESTAMP NOT NULL
		)';
EXCEPTION
	WHEN OTHERS THEN
		IF SQLCODE != -955 THEN RAISE; END IF;
END;
`
	deleteExpiredOracleLocks = `DELETE FROM gofr_migration_locks WHERE expires_at < :1`
	insertOracleLock         = `INSERT INTO gofr_migration_locks (lock_key, owner_id, expires_at) VALUES (:1, :2, :3)`
	updateOracleLock         = `
BEGIN
	UPDATE gofr_migration_locks SET expires_at = :1 WHERE lock_key = :2 AND owner_id = :3;
	IF SQL%ROWCOUNT = 0 THEN
		RAISE_APPLICATION_ERROR(-20001, 'lock refresh failed: no rows updated');
	END IF;
END;
`
	deleteOracleLock = `
BEGIN
	DELETE FROM gofr_migration_locks WHERE lock_key = :1 AND owner_id = :2;
	IF SQL%ROWCOUNT = 0 THEN
		RAISE_APPLICATION_ERROR(-20002, 'lock release failed: lock was already released or stolen');
	END IF;
END;
`
)

// Create migration table if it doesn't exist.
func (om oracleMigrator) checkAndCreateMigrationTable(c *container.Container) error {
	if err := om.Oracle.Exec(context.Background(), checkAndCreateOracleMigrationTable); err != nil {
		c.Errorf("failed to create Oracle migration table: %v", err)
		return err
	}

	if err := om.Oracle.Exec(context.Background(), checkAndCreateOracleMigrationLocksTable); err != nil {
		c.Errorf("failed to create Oracle migration locks table: %v", err)
		return err
	}

	return om.migrator.checkAndCreateMigrationTable(c)
}

// Get the versions of every applied migration.
func (om oracleMigrator) getAppliedMigrations(c *container.Container) (map[int64]struct{}, error) {
	var results []map[string]any

	err := om.Oracle.Select(context.Background(), &results, getOracleGoFrMigrationVersions)
	if err != nil {
		return nil, fmt.Errorf("oracle: %w", err)
	}

	c.Debugf("Oracle applied migrations fetched: %v", len(results))

	applied, err := om.migrator.getAppliedMigrations(c)
	if err != nil {
		return nil, err
	}

	for _, row := range results {
		// Oracle returns unquoted column names in upper case.
		if v, ok := row["VERSION"]; ok {
			applied[om.convertToInt64(v)] = struct{}{}
		}
	}

	return applied, nil
}

// convertToInt64 converts various Oracle number types to int64.
func (om oracleMigrator) convertToInt64(value any) int64 {
	switch v := value.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	default:
		return om.parseStringValue(v)
	}
}

// parseStringValue handles godror.Number type by converting to string then parsing.
func (oracleMigrator) parseStringValue(value any) int64 {
	str := fmt.Sprintf("%v", value)
	if str == "" || str == "<nil>" {
		return 0
	}

	parsed, err := strconv.ParseInt(str, 10, 64)
	if err != nil {
		return 0
	}

	return parsed
}

// Commit the migration and insert a record into the migration table.
func (om oracleMigrator) commitMigration(c *container.Container, data *transactionData) error {
	if data.OracleTx == nil {
		c.Error("invalid Oracle transaction")
		return errInvalidOracleTransaction
	}

	if data.UsedDatasources[dsOracle] {
		// Insert migration record using the transaction.
		err := data.OracleTx.ExecContext(context.Background(), insertOracleGoFrMigrationRow,
			data.MigrationNumber, migrationMethodUP, data.StartTime, time.Since(data.StartTime).Milliseconds())
		if err != nil {
			c.Errorf("failed to insert migration record: %v", err)

			return err
		}

		c.Debugf("inserted record for migration %v in Oracle gofr_migrations table", data.MigrationNumber)
	}

	// Always commit the transaction to avoid leaving dangling transactions.
	if err := data.OracleTx.Commit(); err != nil {
		c.Errorf("failed to commit Oracle transaction: %v", err)
		return err
	}

	return om.migrator.commitMigration(c, data)
}

// Rollback the migration transaction.
func (om oracleMigrator) rollback(c *container.Container, data *transactionData) {
	if data.OracleTx != nil {
		if err := data.OracleTx.Rollback(); err != nil {
			// Fatalf below exits the process and skips the deferred unlock, so release the lock here;
			// otherwise the next start waits for the lock TTL to expire.
			_ = om.releaseLock(c, data.OwnerID)

			om.migrator.rollback(c, data)
			c.Fatalf("unable to rollback Oracle transaction: %v", err)

			return
		}

		// Fatalf below exits the process and skips the deferred unlock, so release the lock here;
		// otherwise the next start waits for the lock TTL to expire.
		_ = om.releaseLock(c, data.OwnerID)

		om.migrator.rollback(c, data)
		c.Fatalf("Oracle migration failed, transaction rolled back - exiting application")

		return
	}

	// Call the base migrator's rollback.
	om.migrator.rollback(c, data)
}

// Begin a new migration transaction.
func (om oracleMigrator) beginTransaction(c *container.Container) (transactionData, error) {
	// Begin a proper transaction
	tx, err := om.Oracle.Begin()
	if err != nil {
		return transactionData{}, fmt.Errorf("begin Oracle transaction: %w", err)
	}

	td, err := om.migrator.beginTransaction(c)
	if err != nil {
		// A migrator further in the chain failed after this transaction was opened: release it.
		if rbErr := tx.Rollback(); rbErr != nil {
			c.Errorf("unable to rollback Oracle transaction: %v", rbErr)
		}

		return transactionData{}, err
	}

	td.OracleTx = tx // Store the transaction in transactionData

	c.Debug("Oracle Transaction begin successful")

	return td, nil
}

func (om oracleMigrator) lock(ctx context.Context, cancel context.CancelFunc, c *container.Container, ownerID string) error {
	for i := 0; ; i++ {
		if err := om.Oracle.Exec(ctx, deleteExpiredOracleLocks, time.Now().UTC()); err != nil {
			c.Debugf("failed to clean up expired Oracle locks: %v", err)
		}

		expiresAt := time.Now().UTC().Add(defaultLockTTL)

		err := om.Oracle.Exec(ctx, insertOracleLock, lockKey, ownerID, expiresAt)
		if err == nil {
			c.Debug("Oracle lock acquired successfully")

			go om.startRefresh(ctx, cancel, c, ownerID)

			return om.migrator.lock(ctx, cancel, c, ownerID)
		}

		if !isOracleDuplicateKeyError(err) {
			c.Errorf("error while acquiring Oracle lock: %v", err)

			return errLockAcquisitionFailed
		}

		c.Debugf("Oracle lock already held, retrying in %v... (attempt %d)", defaultRetry, i+1)

		select {
		case <-time.After(defaultRetry):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (om oracleMigrator) startRefresh(ctx context.Context, cancel context.CancelFunc, c *container.Container, ownerID string) {
	ticker := time.NewTicker(defaultRefresh)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			expiresAt := time.Now().UTC().Add(defaultLockTTL)
			if err := om.Oracle.Exec(ctx, updateOracleLock, expiresAt, lockKey, ownerID); err != nil {
				c.Errorf("failed to refresh Oracle lock (lock may have been stolen): %v", err)
				cancel()

				return
			}

			c.Debugf("Oracle lock refreshed successfully")
		case <-ctx.Done():
			return
		}
	}
}

// isOracleDuplicateKeyError checks for Oracle unique constraint violation (ORA-00001) in addition
// to the generic patterns checked by isDuplicateKeyError, to avoid relying solely on driver-specific
// message formatting.
func isOracleDuplicateKeyError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "ora-00001") || isDuplicateKeyError(err)
}

// unlock always delegates to the next migrator, even when releasing the Oracle lock fails, so one
// failed release does not leave the other datasources' locks to expire on their TTL.
func (om oracleMigrator) unlock(c *container.Container, ownerID string) error {
	return joinUnlockErrors(om.releaseLock(c, ownerID), om.migrator.unlock(c, ownerID))
}

func (om oracleMigrator) releaseLock(c *container.Container, ownerID string) error {
	if err := om.Oracle.Exec(context.Background(), deleteOracleLock, lockKey, ownerID); err != nil {
		c.Errorf("unable to release Oracle lock: %v", err)
		return errLockReleaseFailed
	}

	c.Debug("Oracle lock released successfully")

	return nil
}

func (oracleMigrator) name() string {
	return "Oracle"
}

type oracleTransactionWrapper struct {
	tx container.OracleTx
}

func (otw *oracleTransactionWrapper) Exec(ctx context.Context, query string, args ...any) error {
	return otw.tx.ExecContext(ctx, query, args...)
}

func (otw *oracleTransactionWrapper) Select(ctx context.Context, dest any, query string, args ...any) error {
	return otw.tx.SelectContext(ctx, dest, query, args...)
}

func (*oracleTransactionWrapper) Begin() (container.OracleTx, error) {
	return nil, errNestedTransactionNotSupported
}

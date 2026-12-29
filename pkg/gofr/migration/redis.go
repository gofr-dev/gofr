package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr/container"
)

var errRedisLockRefreshFailed = errors.New("failed to refresh Redis lock: lock lost or stolen")

type redisDS struct {
	Redis
}

func (r redisDS) apply(m migrator) migrator {
	return redisMigrator{
		Redis:    r.Redis,
		migrator: m,
	}
}

type redisMigrator struct {
	Redis

	migrator
}

type redisData struct {
	Method    string    `json:"method"`
	StartTime time.Time `json:"startTime"`
	Duration  int64     `json:"duration"`
}

func (m redisMigrator) getAppliedMigrations(c *container.Container) (map[int64]struct{}, error) {
	table, err := c.Redis.HGetAll(context.Background(), "gofr_migrations").Result()
	if err != nil {
		return nil, fmt.Errorf("redis: %w", err)
	}

	versions := make([]int64, 0, len(table))

	for key, value := range table {
		integerValue, _ := strconv.ParseInt(key, 10, 64)
		versions = append(versions, integerValue)

		var data redisData

		err = json.Unmarshal([]byte(value), &data)
		if err != nil {
			return nil, fmt.Errorf("redis: %w", err)
		}
	}

	c.Debugf("Redis applied migrations fetched: %v", versions)

	applied, err := m.migrator.getAppliedMigrations(c)
	if err != nil {
		return nil, err
	}

	for _, v := range versions {
		applied[v] = struct{}{}
	}

	return applied, nil
}

func (m redisMigrator) beginTransaction(c *container.Container) (transactionData, error) {
	redisTx := c.Redis.TxPipeline()

	cmt, err := m.migrator.beginTransaction(c)
	if err != nil {
		return transactionData{}, err
	}

	cmt.RedisTx = redisTx

	c.Debug("Redis Transaction begin successful")

	return cmt, nil
}

func (m redisMigrator) commitMigration(c *container.Container, data *transactionData) error {
	migrationVersion := strconv.FormatInt(data.MigrationNumber, 10)

	// Run the migration's own commands first. Redis has no rollback: if a command fails inside EXEC the
	// others are still applied, so the record must not be part of this transaction.
	// An empty pipeline is a no-op, which also avoids leaving a dangling transaction.
	_, err := data.RedisTx.Exec(context.Background())
	if err != nil {
		c.Logger.Errorf("migration %v for Redis failed with err: %v", migrationVersion, err)

		return err
	}

	if data.UsedDatasources[dsRedis] {
		jsonData, err := json.Marshal(redisData{
			Method:    migrationMethodUP,
			StartTime: data.StartTime,
			Duration:  time.Since(data.StartTime).Milliseconds(),
		})
		if err != nil {
			c.Logger.Errorf("migration %v for Redis failed with err: %v", migrationVersion, err)

			return err
		}

		err = c.Redis.HSet(context.Background(), "gofr_migrations", map[string]string{migrationVersion: string(jsonData)}).Err()
		if err != nil {
			c.Logger.Errorf("migration %v for Redis failed with err: %v", migrationVersion, err)

			return err
		}
	}

	return m.migrator.commitMigration(c, data)
}

func (m redisMigrator) rollback(c *container.Container, data *transactionData) {
	data.RedisTx.Discard()

	// Fatalf below exits the process and skips the deferred unlock, so release the lock here;
	// otherwise the next start waits for the lock TTL to expire. Only a lock this run owns is deleted.
	_ = m.releaseLock(c, data.OwnerID)

	m.migrator.rollback(c, data)

	c.Fatalf("Migration %v for Redis failed and rolled back", data.MigrationNumber)
}

func (m redisMigrator) lock(ctx context.Context, cancel context.CancelFunc, c *container.Container, ownerID string) error {
	for i := 0; ; i++ {
		status, err := c.Redis.SetNX(ctx, lockKey, ownerID, defaultLockTTL).Result()
		if err == nil && status {
			c.Debug("Redis lock acquired successfully")

			go m.startRefresh(ctx, cancel, c, ownerID)

			return m.migrator.lock(ctx, cancel, c, ownerID)
		}

		if err != nil {
			c.Errorf("error while acquiring redis lock: %v", err)

			return errLockAcquisitionFailed
		}

		c.Debugf("Redis lock already held, retrying in %v... (attempt %d)", defaultRetry, i+1)

		select {
		case <-time.After(defaultRetry):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (redisMigrator) startRefresh(ctx context.Context, cancel context.CancelFunc, c *container.Container, ownerID string) {
	ticker := time.NewTicker(defaultRefresh)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// Use Lua script to ensure we only refresh the lock if we own it
			script := `
		if redis.call("get", KEYS[1]) == ARGV[1] then
			return redis.call("expire", KEYS[1], ARGV[2])
		else
			return 0
		end
	`

			val, err := c.Redis.Eval(ctx, script, []string{lockKey}, ownerID, int(defaultLockTTL.Seconds())).Result()
			if err != nil {
				c.Errorf("failed to refresh Redis lock: %v", err)

				cancel()

				return
			}

			if val == int64(0) {
				c.Errorf("%v", errRedisLockRefreshFailed)

				cancel()

				return
			}

			c.Debug("Redis lock refreshed successfully")
		case <-ctx.Done():
			return
		}
	}
}

// unlock always delegates to the next migrator, even when releasing the Redis lock fails, so one
// failed release does not leave the other datasources' locks to expire on their TTL.
func (m redisMigrator) unlock(c *container.Container, ownerID string) error {
	return joinUnlockErrors(m.releaseLock(c, ownerID), m.migrator.unlock(c, ownerID))
}

// releaseLock deletes the lock key only if ownerID still holds it.
func (redisMigrator) releaseLock(c *container.Container, ownerID string) error {
	// Use Lua script to ensure we only delete the lock if we own it
	script := `
		if redis.call("get", KEYS[1]) == ARGV[1] then
			return redis.call("del", KEYS[1])
		else
			return 0
		end
	`

	result, err := c.Redis.Eval(context.Background(), script, []string{lockKey}, ownerID).Result()
	if err != nil {
		c.Errorf("unable to release redis lock: %v", err)

		return errLockReleaseFailed
	}

	// Check if the lock was actually deleted (result should be 1)
	deleted, ok := result.(int64)
	if !ok || deleted == 0 {
		c.Errorf("failed to release Redis lock: lock was already released or stolen")
		return errLockReleaseFailed
	}

	c.Debug("Redis lock released successfully")

	return nil
}

func (redisMigrator) name() string {
	return "Redis"
}

package libsql

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
)

const initialMigrationVersion = "001_initial"

const nodeHealthMigrationVersion = "002_node_health"

const userCapacityMigrationVersion = "003_user_capacity"

const formalActivationMigrationVersion = "004_formal_activation"

const repeatFormalActivationMigrationVersion = "005_allow_repeat_formal_activation"

const capacityFoundationMigrationVersion = "006_capacity_foundation"

const legacyExtensionCodeKind = "extension"

const removeNodesMigrationVersion = "007_remove_nodes"

const mailMessagesMigrationVersion = "008_mail_messages"

const totpMigrationVersion = "009_user_totp"

const mailboxNicknameMigrationVersion = "010_mailbox_nickname"

const unitDayCapacityMigrationVersion = "011_unit_day_capacity"

const customCapacityMigrationVersion = "012_custom_capacity"

const dropUnitRedemptionsMigrationVersion = "013_drop_unit_redemptions"

const messageRetentionMigrationVersion = "014_message_retention"

//go:embed migrations/001_initial.sql
var initialMigration string

//go:embed migrations/002_node_health.sql
var nodeHealthMigration string

//go:embed migrations/003_user_capacity.sql
var userCapacityMigration string

//go:embed migrations/004_formal_activation.sql
var formalActivationMigration string

//go:embed migrations/005_allow_repeat_formal_activation.sql
var repeatFormalActivationMigration string

//go:embed migrations/006_capacity_foundation.sql
var capacityFoundationMigration string

//go:embed migrations/007_remove_nodes.sql
var removeNodesMigration string

//go:embed migrations/008_mail_messages.sql
var mailMessagesMigration string

//go:embed migrations/009_user_totp.sql
var totpMigration string

//go:embed migrations/010_mailbox_nickname.sql
var mailboxNicknameMigration string

//go:embed migrations/011_unit_day_capacity.sql
var unitDayCapacityMigration string

//go:embed migrations/012_custom_capacity.sql
var customCapacityMigration string

//go:embed migrations/013_drop_unit_redemptions.sql
var dropUnitRedemptionsMigration string

//go:embed migrations/014_message_retention.sql
var messageRetentionMigration string

type migration struct {
	version string
	sql     string
}

var migrations = []migration{
	{version: initialMigrationVersion, sql: initialMigration},
	{version: nodeHealthMigrationVersion, sql: nodeHealthMigration},
	{version: userCapacityMigrationVersion, sql: userCapacityMigration},
	{version: formalActivationMigrationVersion, sql: formalActivationMigration},
	{version: repeatFormalActivationMigrationVersion, sql: repeatFormalActivationMigration},
	{version: capacityFoundationMigrationVersion, sql: capacityFoundationMigration},
	{version: removeNodesMigrationVersion, sql: removeNodesMigration},
	{version: mailMessagesMigrationVersion, sql: mailMessagesMigration},
	{version: totpMigrationVersion, sql: totpMigration},
	{version: mailboxNicknameMigrationVersion, sql: mailboxNicknameMigration},
	{version: unitDayCapacityMigrationVersion, sql: unitDayCapacityMigration},
	{version: customCapacityMigrationVersion, sql: customCapacityMigration},
	{version: dropUnitRedemptionsMigrationVersion, sql: dropUnitRedemptionsMigration},
	{version: messageRetentionMigrationVersion, sql: messageRetentionMigration},
}

// Migrate 应用带版本号的控制面 schema。每次尝试在创建或读取迁移台账前先
// 获取 SQLite 立即写锁，因此并发控制面实例不会观察到未记录的 schema。
func Migrate(ctx context.Context, db *sql.DB, local bool) error {
	for attempt := 0; attempt < 5; attempt++ {
		err := migrateOnce(ctx, db, local)
		if err == nil {
			return nil
		}
		if !isBusy(err) || attempt == 4 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
		}
	}
	return nil
}

func migrateOnce(ctx context.Context, db *sql.DB, local bool) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open migration connection: %w", err)
	}
	defer conn.Close()
	if err := enableForeignKeys(ctx, conn, local); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("begin migration write lock: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create migration ledger: %w", err)
	}

	for _, migration := range migrations {
		var exists int
		err = conn.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = ?`, migration.version).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			if migration.version == capacityFoundationMigrationVersion {
				var incompatible int
				if err := conn.QueryRowContext(ctx, `
					SELECT EXISTS(SELECT 1 FROM activation_codes WHERE kind = ?)
				`, legacyExtensionCodeKind).Scan(&incompatible); err != nil {
					return fmt.Errorf("validate %s: %w", migration.version, err)
				}
				if incompatible != 0 {
					return fmt.Errorf("apply %s: incompatible legacy activation codes", migration.version)
				}
			}
			for _, statement := range strings.Split(migration.sql, ";") {
				if strings.TrimSpace(statement) == "" {
					continue
				}
				if _, err := conn.ExecContext(ctx, statement); err != nil {
					return fmt.Errorf("apply %s: %w", migration.version, err)
				}
			}
			if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, migration.version, time.Now().UTC().UnixNano()); err != nil {
				return fmt.Errorf("record %s: %w", migration.version, err)
			}
		} else if err != nil {
			return fmt.Errorf("read migration ledger: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	committed = true
	return nil
}

func enableForeignKeys(ctx context.Context, conn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, local bool) error {
	if !local {
		return nil
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = 5000`); err != nil {
		return fmt.Errorf("set busy timeout: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		return fmt.Errorf("enable foreign keys: %w", err)
	}
	var enabled int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&enabled); err != nil {
		return fmt.Errorf("verify foreign keys: %w", err)
	}
	if enabled != 1 {
		return fmt.Errorf("foreign keys are disabled")
	}
	return nil
}

func isBusy(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "sqlite_busy") || strings.Contains(message, "database is locked")
}

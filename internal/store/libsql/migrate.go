package libsql

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
	"time"
)

const initialMigrationVersion = "001_initial"

//go:embed migrations/001_initial.sql
var initialMigration string

// Migrate applies the versioned control-plane schema. The statements are
// deliberately executed individually so the same migration works with local
// SQLite and Turso's remote database/sql connector.
func Migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		return fmt.Errorf("enable foreign keys: %w", err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create migration ledger: %w", err)
	}

	var exists int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = ?`, initialMigrationVersion).Scan(&exists)
	if err == nil {
		return nil
	}
	if err != sql.ErrNoRows {
		return fmt.Errorf("read migration ledger: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer tx.Rollback()
	for _, statement := range strings.Split(initialMigration, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("apply %s: %w", initialMigrationVersion, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, initialMigrationVersion, time.Now().UTC().UnixNano()); err != nil {
		return fmt.Errorf("record %s: %w", initialMigrationVersion, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s: %w", initialMigrationVersion, err)
	}
	return nil
}

// Package libsql implements the store contract for Turso and local SQLite.
package libsql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
	client "github.com/tursodatabase/libsql-client-go/libsql"
)

// Store uses the official libSQL connector for remote Turso URLs and, in
// tests, a registered pure-Go SQLite driver for file: URLs.
type Store struct {
	db *sql.DB
}

var _ store.Store = (*Store)(nil)

// Open connects to databaseURL, applies all migrations, and returns a store.
// authToken is used only for remote Turso URLs; local file URLs use no token.
func Open(ctx context.Context, databaseURL, authToken string) (*Store, error) {
	options := make([]client.Option, 0, 1)
	if authToken != "" {
		options = append(options, client.WithAuthToken(authToken))
	}
	connector, err := client.NewConnector(databaseURL, options...)
	if err != nil {
		return nil, fmt.Errorf("create libsql connector: %w", err)
	}
	db := sql.OpenDB(foreignKeyConnector{Connector: connector})
	if err := Migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close releases database resources.
func (s *Store) Close() error {
	return s.db.Close()
}

// WithTx runs fn atomically. A returned callback error always rolls back.
func (s *Store) WithTx(ctx context.Context, fn func(store.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()
	if err := fn(transaction{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// GetUserByUsername finds an account using SQLite's case-insensitive username
// index. Callers normalize usernames before this boundary as well.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, COALESCE(home_node_id, ''), created_at
		FROM users WHERE username = ?
	`, username))
}

// GetUserByID finds the account associated with an authenticated session.
func (s *Store) GetUserByID(ctx context.Context, id string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, COALESCE(home_node_id, ''), created_at
		FROM users WHERE id = ?
	`, id))
}

// CreateUserIfAbsent atomically creates a bootstrap account by normalized
// username. A conflict returns the existing account without changing it.
func (s *Store) CreateUserIfAbsent(ctx context.Context, user domain.User) (domain.User, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, false, fmt.Errorf("begin bootstrap user transaction: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, role, home_node_id, created_at)
		VALUES (?, ?, ?, ?, NULLIF(?, ''), ?)
		ON CONFLICT(username) DO NOTHING
	`, user.ID, user.Username, user.PasswordHash, user.Role, user.HomeNodeID, unixNano(user.CreatedAt))
	if err != nil {
		return domain.User{}, false, fmt.Errorf("create bootstrap user: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.User{}, false, fmt.Errorf("read bootstrap insert result: %w", err)
	}
	persisted, err := scanUser(tx.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, COALESCE(home_node_id, ''), created_at
		FROM users WHERE username = ?
	`, user.Username))
	if err != nil {
		return domain.User{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return domain.User{}, false, fmt.Errorf("commit bootstrap user: %w", err)
	}
	return persisted, rows == 1, nil
}

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	_, err := s.db.ExecContext(ctx, query, databaseArgs(args)...)
	return err
}

type transaction struct {
	tx *sql.Tx
}

var _ store.Tx = transaction{}

func (t transaction) GetUserForUpdate(ctx context.Context, id string) (domain.User, error) {
	result, err := t.tx.ExecContext(ctx, `UPDATE users SET id = id WHERE id = ?`, id)
	if err != nil {
		return domain.User{}, fmt.Errorf("lock user: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.User{}, fmt.Errorf("read user lock result: %w", err)
	}
	if changed == 0 {
		return domain.User{}, store.ErrNotFound
	}
	return scanUser(t.tx.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, COALESCE(home_node_id, ''), created_at
		FROM users WHERE id = ?
	`, id))
}

type rowScanner interface {
	Scan(...any) error
}

func scanUser(row rowScanner) (domain.User, error) {
	var user domain.User
	var createdAt int64
	err := row.Scan(&user.ID, &user.Username, &user.PasswordHash, &user.Role, &user.HomeNodeID, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, store.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("get user: %w", err)
	}
	user.CreatedAt = fromUnixNano(createdAt)
	return user, nil
}

func (t transaction) GetActiveBatch(ctx context.Context, userID string, now time.Time) (*domain.Batch, error) {
	var batch domain.Batch
	var createdAt, expiresAt int64
	err := t.tx.QueryRowContext(ctx, `
		SELECT id, user_id, node_id, kind, created_at, expires_at, extension_count
		FROM batches
		WHERE user_id = ? AND cleaned_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC LIMIT 1
	`, userID, unixNano(now)).Scan(
		&batch.ID, &batch.UserID, &batch.NodeID, &batch.Kind,
		&createdAt, &expiresAt, &batch.ExtensionCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get active batch: %w", err)
	}
	batch.CreatedAt = fromUnixNano(createdAt)
	batch.ExpiresAt = fromUnixNano(expiresAt)
	return &batch, nil
}

func (t transaction) InsertBatch(ctx context.Context, batch domain.Batch) error {
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO batches (id, user_id, node_id, kind, created_at, expires_at, extension_count)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, batch.ID, batch.UserID, batch.NodeID, batch.Kind, unixNano(batch.CreatedAt), unixNano(batch.ExpiresAt), batch.ExtensionCount)
	if err != nil {
		return fmt.Errorf("insert batch: %w", err)
	}
	return nil
}

func (t transaction) ExpireBatch(ctx context.Context, batchID string, expiredAt time.Time) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE batches SET expires_at = ? WHERE id = ? AND cleaned_at IS NULL
	`, unixNano(expiredAt), batchID)
	if err != nil {
		return fmt.Errorf("expire batch: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read expire result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t transaction) InsertMailbox(ctx context.Context, mailbox domain.Mailbox) error {
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO mailboxes (id, batch_id, node_id, local_part, address, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, mailbox.ID, mailbox.BatchID, mailbox.NodeID, mailbox.LocalPart, mailbox.Address, mailbox.PasswordHash, unixNano(mailbox.CreatedAt))
	if err != nil {
		return fmt.Errorf("insert mailbox: %w", err)
	}
	return nil
}

func (t transaction) DeleteBatchData(ctx context.Context, batchID string) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM batches WHERE id = ?`, batchID)
	if err != nil {
		return fmt.Errorf("delete batch data: %w", err)
	}
	return nil
}

func (t transaction) ConsumeActivationCode(ctx context.Context, codeHash []byte, userID string, now time.Time) (domain.ActivationCode, error) {
	var code domain.ActivationCode
	var createdAt int64
	var expiresAt sql.NullInt64
	err := t.tx.QueryRowContext(ctx, `
		SELECT id, code_hash, kind, disabled, created_at, expires_at
		FROM activation_codes
		WHERE code_hash = ? AND disabled = 0 AND redeemed_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)
	`, codeHash, unixNano(now)).Scan(
		&code.ID, &code.CodeHash, &code.Kind, &code.Disabled, &createdAt,
		&expiresAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ActivationCode{}, store.ErrNotFound
	}
	if err != nil {
		return domain.ActivationCode{}, fmt.Errorf("get activation code: %w", err)
	}

	result, err := t.tx.ExecContext(ctx, `
		UPDATE activation_codes
		SET redeemed_by_user_id = ?, redeemed_at = ?
		WHERE id = ? AND disabled = 0 AND redeemed_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)
	`, userID, unixNano(now), code.ID, unixNano(now))
	if err != nil {
		return domain.ActivationCode{}, fmt.Errorf("consume activation code: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.ActivationCode{}, fmt.Errorf("read activation result: %w", err)
	}
	if changed == 0 {
		return domain.ActivationCode{}, store.ErrNotFound
	}
	code.CreatedAt = fromUnixNano(createdAt)
	redeemedBy := userID
	code.RedeemedByUserID = &redeemedBy
	redeemedAtValue := fromUnixNano(unixNano(now))
	code.RedeemedAt = &redeemedAtValue
	if expiresAt.Valid {
		value := fromUnixNano(expiresAt.Int64)
		code.ExpiresAt = &value
	}
	return code, nil
}

// foreignKeyConnector initializes every newly opened physical connection.
// Turso's driver exposes a database/sql driver.Connector, so this wrapper is
// the connection hook that makes the SQLite PRAGMA connection-scoped rather
// than relying on one pooled connection remaining alive.
type foreignKeyConnector struct {
	driver.Connector
}

func (c foreignKeyConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := initializeConnection(ctx, conn); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func initializeConnection(ctx context.Context, conn driver.Conn) error {
	if err := executeDriverStatement(ctx, conn, `PRAGMA busy_timeout = 5000`); err != nil {
		return fmt.Errorf("set busy timeout: %w", err)
	}
	if err := executeDriverStatement(ctx, conn, `PRAGMA foreign_keys = ON`); err != nil {
		return fmt.Errorf("enable foreign keys: %w", err)
	}
	query, ok := conn.(driver.QueryerContext)
	if !ok {
		return fmt.Errorf("driver does not support foreign key verification")
	}
	rows, err := query.QueryContext(ctx, `PRAGMA foreign_keys`, nil)
	if err != nil {
		return fmt.Errorf("verify foreign keys: %w", err)
	}
	defer rows.Close()
	values := make([]driver.Value, 1)
	if err := rows.Next(values); err != nil {
		return fmt.Errorf("read foreign key state: %w", err)
	}
	enabled, err := strconv.ParseInt(fmt.Sprint(values[0]), 10, 64)
	if err != nil || enabled != 1 {
		return fmt.Errorf("foreign keys are disabled")
	}
	return nil
}

func executeDriverStatement(ctx context.Context, conn driver.Conn, statement string) error {
	if executor, ok := conn.(driver.ExecerContext); ok {
		_, err := executor.ExecContext(ctx, statement, nil)
		return err
	}
	statementHandle, err := conn.Prepare(statement)
	if err != nil {
		return err
	}
	defer statementHandle.Close()
	_, err = statementHandle.Exec(nil)
	return err
}

func databaseArgs(args []any) []any {
	converted := make([]any, len(args))
	for i, argument := range args {
		if value, ok := argument.(time.Time); ok {
			converted[i] = unixNano(value)
			continue
		}
		converted[i] = argument
	}
	return converted
}

func unixNano(value time.Time) int64 {
	return value.UTC().UnixNano()
}

func fromUnixNano(value int64) time.Time {
	return time.Unix(0, value).UTC()
}

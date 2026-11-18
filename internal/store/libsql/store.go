// Package libsql 实现 Turso 与本地 SQLite 的存储契约。
package libsql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
	client "github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

// 连接池上限是并发上限，不是预打开数量。单用户空闲时通常只有 1 条连接；
// 最多保留 4 条空闲连接，高并发时最多打开 16 条。
const (
	maxOpenConnections = 16
	maxIdleConnections = 4
)

var _ store.Store = (*Store)(nil)

// Open 连接 databaseURL，应用全部迁移后返回存储实例。authToken 仅用于远程
// Turso URL；本地 file URL 不使用令牌。
func Open(ctx context.Context, databaseURL, authToken string) (*Store, error) {
	options := make([]client.Option, 0, 1)
	if authToken != "" {
		options = append(options, client.WithAuthToken(authToken))
	}
	connector, err := client.NewConnector(databaseURL, options...)
	if err != nil {
		return nil, fmt.Errorf("create libsql connector: %w", err)
	}
	local := strings.HasPrefix(databaseURL, "file:")
	db := sql.OpenDB(foreignKeyConnector{Connector: connector, local: local})
	db.SetMaxOpenConns(maxOpenConnections)
	db.SetMaxIdleConns(maxIdleConnections)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := Migrate(ctx, db, local); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close 释放数据库资源。
func (s *Store) Close() error {
	return s.db.Close()
}

// Ping 检查本地 libSQL 或远程 Turso 依赖能否执行请求。返回的错误刻意不
// 包含端点细节。
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		if contextError := ctx.Err(); contextError != nil {
			return contextError
		}
		return errors.New("libsql readiness failed")
	}
	return nil
}

// WithTx 原子地运行 fn。回调返回错误时一律回滚。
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

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	_, err := s.db.ExecContext(ctx, query, databaseArgs(args)...)
	return err
}

type transaction struct {
	tx *sql.Tx
}

var _ store.Tx = transaction{}

type rowScanner interface {
	Scan(...any) error
}

func scanUser(row rowScanner) (domain.User, error) {
	var user domain.User
	var createdAt int64
	err := row.Scan(&user.ID, &user.Username, &user.PasswordHash, &user.Role, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, store.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("get user: %w", err)
	}
	user.CreatedAt = fromUnixNano(createdAt)
	return user, nil
}

// foreignKeyConnector 在每次新建物理连接时执行初始化。Turso 驱动暴露的是
// database/sql 的 driver.Connector，因此这个包装层作为连接钩子，让 SQLite
// PRAGMA 只作用于当前连接，而不是依赖某条池化连接一直存活。
type foreignKeyConnector struct {
	driver.Connector
	local bool
}

func (c foreignKeyConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := initializeConnection(ctx, conn, c.local); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func initializeConnection(ctx context.Context, conn driver.Conn, local bool) error {
	if !local {
		return nil
	}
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

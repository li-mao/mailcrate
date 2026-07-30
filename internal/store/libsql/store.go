// Package libsql implements the store contract for Turso and local SQLite.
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

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
	client "github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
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

// Ping checks that the local libSQL or remote Turso dependency can execute a
// request. The returned error deliberately excludes endpoint details.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		if contextError := ctx.Err(); contextError != nil {
			return contextError
		}
		return errors.New("libsql readiness failed")
	}
	return nil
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

// ListAdminUsers returns only account and current batch runtime metadata.
func (s *Store) ListAdminUsers(ctx context.Context) ([]store.AdminUserMetadata, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.username, u.role, COALESCE(u.home_node_id, ''), u.created_at,
		       b.kind, b.created_at, b.expires_at, b.extension_count
		FROM users u
		LEFT JOIN batches b ON b.id = (
			SELECT candidate.id FROM batches candidate
			WHERE candidate.user_id = u.id AND candidate.cleaned_at IS NULL
			ORDER BY candidate.created_at DESC LIMIT 1
		)
		ORDER BY u.id
	`)
	if err != nil {
		return nil, fmt.Errorf("list admin users: %w", err)
	}
	defer rows.Close()
	result := make([]store.AdminUserMetadata, 0)
	for rows.Next() {
		var metadata store.AdminUserMetadata
		var userCreatedAt int64
		var kind sql.NullString
		var batchCreatedAt, expiresAt, extensionCount sql.NullInt64
		if err := rows.Scan(
			&metadata.ID, &metadata.Username, &metadata.Role, &metadata.HomeNodeID, &userCreatedAt,
			&kind, &batchCreatedAt, &expiresAt, &extensionCount,
		); err != nil {
			return nil, fmt.Errorf("scan admin user: %w", err)
		}
		metadata.CreatedAt = fromUnixNano(userCreatedAt)
		if kind.Valid {
			metadata.Batch = &store.AdminBatchMetadata{
				Kind: domain.BatchKind(kind.String), CreatedAt: fromUnixNano(batchCreatedAt.Int64),
				ExpiresAt: fromUnixNano(expiresAt.Int64), ExtensionCount: int(extensionCount.Int64),
			}
		}
		result = append(result, metadata)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list admin users: %w", err)
	}
	return result, nil
}

// CreateNode inserts a globally unique node and its non-reversible credential
// digest. Newly registered nodes remain unhealthy until authenticated health
// reporting succeeds.
func (s *Store) CreateNode(ctx context.Context, node domain.Node, secretHash []byte) error {
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO nodes (
			id, smtp_hostname, imap_hostname, user_capacity,
			accepting_assignments, healthy, secret_hash, created_at
		) VALUES (?, ?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(id) DO NOTHING
	`, node.ID, node.SMTPHostname, node.IMAPHostname, node.UserCapacity,
		node.AcceptingAssignments, secretHash, unixNano(node.CreatedAt))
	if err != nil {
		return fmt.Errorf("create node: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read node insert result: %w", err)
	}
	if changed == 0 {
		return store.ErrAlreadyExists
	}
	return nil
}

// GetNode returns a node together with its current assigned-user count.
func (s *Store) GetNode(ctx context.Context, id string) (domain.Node, error) {
	return scanNode(s.db.QueryRowContext(ctx, nodeSelect+`
		WHERE n.id = ? GROUP BY n.id
	`, id))
}

// GetNodeSecretHash returns the persisted digest. A legacy NULL digest is
// returned as nil so the service can execute its fixed-length dummy compare.
func (s *Store) GetNodeSecretHash(ctx context.Context, id string) ([]byte, error) {
	var digest []byte
	err := s.db.QueryRowContext(ctx, `SELECT secret_hash FROM nodes WHERE id = ?`, id).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get node secret hash: %w", err)
	}
	return digest, nil
}

// ListNodes returns nodes in stable identifier order.
func (s *Store) ListNodes(ctx context.Context) ([]domain.Node, error) {
	rows, err := s.db.QueryContext(ctx, nodeSelect+` GROUP BY n.id ORDER BY n.id`)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	defer rows.Close()
	nodes := make([]domain.Node, 0)
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	return nodes, nil
}

// UpdateNode changes administrator-managed node metadata without changing its
// identifier, health, credential, or existing user assignments.
func (s *Store) UpdateNode(ctx context.Context, id string, patch store.NodePatch) (domain.Node, error) {
	smtpHostname := optionalString(patch.SMTPHostname)
	imapHostname := optionalString(patch.IMAPHostname)
	userCapacity := optionalInt(patch.UserCapacity)
	acceptingAssignments := optionalBool(patch.AcceptingAssignments)
	result, err := s.db.ExecContext(ctx, `
		UPDATE nodes SET
			smtp_hostname = COALESCE(?, smtp_hostname),
			imap_hostname = COALESCE(?, imap_hostname),
			user_capacity = COALESCE(?, user_capacity),
			accepting_assignments = COALESCE(?, accepting_assignments)
		WHERE id = ?
		  AND (? IS NULL OR ? >= (SELECT COUNT(*) FROM users WHERE home_node_id = nodes.id))
	`, smtpHostname, imapHostname, userCapacity, acceptingAssignments, id,
		userCapacity, userCapacity)
	if err != nil {
		return domain.Node{}, fmt.Errorf("update node: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.Node{}, fmt.Errorf("read node update result: %w", err)
	}
	if changed == 0 {
		node, getErr := s.GetNode(ctx, id)
		if errors.Is(getErr, store.ErrNotFound) {
			return domain.Node{}, store.ErrNotFound
		}
		if getErr != nil {
			return domain.Node{}, getErr
		}
		if patch.UserCapacity != nil && *patch.UserCapacity < node.AssignedUsers {
			return domain.Node{}, store.ErrConflict
		}
		return domain.Node{}, fmt.Errorf("update node changed no rows")
	}
	return s.GetNode(ctx, id)
}

// ResetNodeSecret atomically replaces a node credential digest. A nil digest
// is accepted only to support migration tests that model pre-credential rows.
func (s *Store) ResetNodeSecret(ctx context.Context, id string, secretHash []byte) (domain.Node, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE nodes SET secret_hash = ? WHERE id = ?`, secretHash, id)
	if err != nil {
		return domain.Node{}, fmt.Errorf("reset node secret: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.Node{}, fmt.Errorf("read node secret reset result: %w", err)
	}
	if changed == 0 {
		return domain.Node{}, store.ErrNotFound
	}
	return s.GetNode(ctx, id)
}

func optionalString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func optionalInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func optionalBool(value *bool) any {
	if value == nil {
		return nil
	}
	return *value
}

// SetNodeHealth authenticates with the stored digest and updates only health.
func (s *Store) SetNodeHealth(ctx context.Context, id string, secretHash []byte, healthy bool) (domain.Node, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE nodes SET healthy = ? WHERE id = ? AND secret_hash = ?
	`, healthy, id, secretHash)
	if err != nil {
		return domain.Node{}, fmt.Errorf("set node health: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.Node{}, fmt.Errorf("read node health result: %w", err)
	}
	if changed == 0 {
		return domain.Node{}, store.ErrNotFound
	}
	return s.GetNode(ctx, id)
}

const nodeSelect = `
	SELECT n.id, n.smtp_hostname, n.imap_hostname, n.user_capacity,
		n.accepting_assignments, n.healthy, COUNT(u.id), n.created_at
	FROM nodes n LEFT JOIN users u ON u.home_node_id = n.id
`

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

func (t transaction) GetNode(ctx context.Context, id string) (domain.Node, error) {
	return scanNode(t.tx.QueryRowContext(ctx, nodeSelect+`
		WHERE n.id = ? GROUP BY n.id
	`, id))
}

func (t transaction) SelectNodeForAssignment(ctx context.Context) (domain.Node, error) {
	return scanNode(t.tx.QueryRowContext(ctx, nodeSelect+`
		WHERE n.accepting_assignments = 1 AND n.healthy = 1
		GROUP BY n.id
		HAVING COUNT(u.id) < n.user_capacity
		ORDER BY COUNT(u.id), n.id
		LIMIT 1
	`))
}

func (t transaction) SetUserHomeNode(ctx context.Context, userID, nodeID string) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE users SET home_node_id = ? WHERE id = ? AND home_node_id IS NULL
	`, nodeID, userID)
	if err != nil {
		return fmt.Errorf("set user home node: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read home node update result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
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

func scanNode(row rowScanner) (domain.Node, error) {
	var node domain.Node
	var createdAt int64
	err := row.Scan(
		&node.ID, &node.SMTPHostname, &node.IMAPHostname, &node.UserCapacity,
		&node.AcceptingAssignments, &node.Healthy, &node.AssignedUsers, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Node{}, store.ErrNotFound
	}
	if err != nil {
		return domain.Node{}, fmt.Errorf("get node: %w", err)
	}
	node.CreatedAt = fromUnixNano(createdAt)
	return node, nil
}

func (t transaction) GetUncleanedBatch(ctx context.Context, userID string) (*domain.Batch, error) {
	return scanOptionalBatch(t.tx.QueryRowContext(ctx, `
		SELECT id, user_id, node_id, kind, created_at, expires_at, extension_count
		FROM batches
		WHERE user_id = ? AND cleaned_at IS NULL
		ORDER BY created_at DESC LIMIT 1
	`, userID), "get uncleaned batch")
}

func (t transaction) GetActiveBatch(ctx context.Context, userID string, now time.Time) (*domain.Batch, error) {
	return scanOptionalBatch(t.tx.QueryRowContext(ctx, `
		SELECT id, user_id, node_id, kind, created_at, expires_at, extension_count
		FROM batches
		WHERE user_id = ? AND cleaned_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC LIMIT 1
	`, userID, unixNano(now)), "get active batch")
}

func scanOptionalBatch(row rowScanner, operation string) (*domain.Batch, error) {
	var batch domain.Batch
	var createdAt, expiresAt int64
	err := row.Scan(
		&batch.ID, &batch.UserID, &batch.NodeID, &batch.Kind,
		&createdAt, &expiresAt, &batch.ExtensionCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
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
		INSERT INTO mailboxes (
			id, batch_id, node_id, local_part, address, password_hash,
			password_plaintext, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, mailbox.ID, mailbox.BatchID, mailbox.NodeID, mailbox.LocalPart, mailbox.Address,
		mailbox.PasswordHash, optionalString(mailbox.PasswordPlaintext), unixNano(mailbox.CreatedAt))
	if err != nil {
		return fmt.Errorf("insert mailbox: %w", err)
	}
	return nil
}

func (t transaction) ListMailboxes(ctx context.Context, batchID string) ([]domain.Mailbox, error) {
	rows, err := t.tx.QueryContext(ctx, `
		SELECT id, batch_id, node_id, local_part, address, password_hash, password_plaintext, created_at
		FROM mailboxes WHERE batch_id = ? ORDER BY address, id
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list mailboxes: %w", err)
	}
	defer rows.Close()
	mailboxes := make([]domain.Mailbox, 0)
	for rows.Next() {
		mailbox, err := scanMailbox(rows)
		if err != nil {
			return nil, err
		}
		mailboxes = append(mailboxes, mailbox)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mailboxes: %w", err)
	}
	return mailboxes, nil
}

func (t transaction) GetMailboxForUpdate(ctx context.Context, userID, mailboxID string, now time.Time) (domain.Mailbox, error) {
	return scanMailbox(t.tx.QueryRowContext(ctx, `
		SELECT m.id, m.batch_id, m.node_id, m.local_part, m.address, m.password_hash,
		       m.password_plaintext, m.created_at
		FROM mailboxes m
		JOIN batches b ON b.id = m.batch_id
		WHERE m.id = ? AND b.user_id = ? AND b.cleaned_at IS NULL AND b.expires_at > ?
	`, mailboxID, userID, unixNano(now)))
}

func (t transaction) UpdateMailboxPassword(ctx context.Context, mailboxID, passwordHash, passwordPlaintext string) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE mailboxes SET password_hash = ?, password_plaintext = ? WHERE id = ?
	`, passwordHash, passwordPlaintext, mailboxID)
	if err != nil {
		return fmt.Errorf("update mailbox password: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read mailbox password update result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}

func scanMailbox(row rowScanner) (domain.Mailbox, error) {
	var mailbox domain.Mailbox
	var createdAt int64
	err := row.Scan(
		&mailbox.ID, &mailbox.BatchID, &mailbox.NodeID, &mailbox.LocalPart,
		&mailbox.Address, &mailbox.PasswordHash, &mailbox.PasswordPlaintext, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Mailbox{}, store.ErrNotFound
	}
	if err != nil {
		return domain.Mailbox{}, fmt.Errorf("get mailbox: %w", err)
	}
	mailbox.CreatedAt = fromUnixNano(createdAt)
	return mailbox, nil
}

func (t transaction) DeleteBatchData(ctx context.Context, batchID string) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM batches WHERE id = ?`, batchID)
	if err != nil {
		return fmt.Errorf("delete batch data: %w", err)
	}
	return nil
}

func (t transaction) InsertActivationCode(ctx context.Context, code domain.ActivationCode) error {
	var expiresAt any
	if code.ExpiresAt != nil {
		expiresAt = unixNano(*code.ExpiresAt)
	}
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO activation_codes (
			id, code_hash, kind, disabled, created_at, expires_at,
			redeemed_by_user_id, redeemed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, code.ID, code.CodeHash, code.Kind, code.Disabled, unixNano(code.CreatedAt), expiresAt,
		optionalString(code.RedeemedByUserID), optionalTime(code.RedeemedAt))
	if err != nil {
		return fmt.Errorf("insert activation code: %w", err)
	}
	return nil
}

func (t transaction) DisableActivationCode(ctx context.Context, codeID string) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE activation_codes SET disabled = 1
		WHERE id = ? AND disabled = 0 AND redeemed_at IS NULL
	`, codeID)
	if err != nil {
		return fmt.Errorf("disable activation code: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read activation code disable result: %w", err)
	}
	if changed == 1 {
		return nil
	}

	var disabled bool
	var redeemedAt sql.NullInt64
	err = t.tx.QueryRowContext(ctx, `
		SELECT disabled, redeemed_at FROM activation_codes WHERE id = ?
	`, codeID).Scan(&disabled, &redeemedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read activation code state: %w", err)
	}
	if disabled || redeemedAt.Valid {
		return store.ErrConflict
	}
	return fmt.Errorf("disable activation code changed no rows")
}

func (t transaction) ConsumeActivationCode(ctx context.Context, codeHash []byte, userID string, now time.Time) (domain.ActivationCode, error) {
	codes, err := t.ConsumeCodes(ctx, [][]byte{codeHash}, domain.ActivationCodeFormal, userID, now)
	if err != nil {
		return domain.ActivationCode{}, err
	}
	return codes[0], nil
}

func (t transaction) ConsumeUnitCodes(ctx context.Context, hashes [][]byte, userID string, now time.Time) ([]domain.ActivationCode, error) {
	return t.ConsumeCodes(ctx, hashes, domain.ActivationCodeUnit, userID, now)
}

const maxCodesPerConsumption = 100

// ConsumeCodes redeems every requested code and returns them in input order.
// A savepoint keeps the operation atomic even when its caller handles a
// rejection and continues the surrounding transaction.
func (t transaction) ConsumeCodes(ctx context.Context, hashes [][]byte, kind domain.ActivationCodeKind, userID string, now time.Time) ([]domain.ActivationCode, error) {
	if len(hashes) == 0 || len(hashes) > maxCodesPerConsumption {
		return nil, store.ErrConflict
	}
	seen := make(map[string]struct{}, len(hashes))
	for _, hash := range hashes {
		key := string(hash)
		if _, duplicate := seen[key]; duplicate {
			return nil, store.ErrConflict
		}
		seen[key] = struct{}{}
	}
	if _, err := t.tx.ExecContext(ctx, `SAVEPOINT consume_codes`); err != nil {
		return nil, fmt.Errorf("begin consume activation codes savepoint: %w", err)
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(hashes)), ",")
	args := make([]any, 0, len(hashes)+4)
	args = append(args, userID, unixNano(now))
	for _, hash := range hashes {
		args = append(args, hash)
	}
	args = append(args, kind, unixNano(now))
	result, err := t.tx.ExecContext(ctx, `
		UPDATE activation_codes
		SET redeemed_by_user_id = ?, redeemed_at = ?
		WHERE code_hash IN (`+placeholders+`) AND kind = ? AND disabled = 0 AND redeemed_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)
	`, args...)
	if err != nil {
		return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("consume activation codes: %w", err))
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("read activation result: %w", err))
	}
	if changed != int64(len(hashes)) {
		return nil, t.rollbackConsumeCodes(ctx, store.ErrNotFound)
	}

	codes := make([]domain.ActivationCode, 0, len(hashes))
	for _, hash := range hashes {
		var code domain.ActivationCode
		var createdAt int64
		var expiresAt sql.NullInt64
		var redeemedAt int64
		if err := t.tx.QueryRowContext(ctx, `
			SELECT id, code_hash, kind, disabled, created_at, expires_at, redeemed_at
			FROM activation_codes
			WHERE code_hash = ? AND kind = ? AND redeemed_by_user_id = ? AND redeemed_at = ?
		`, hash, kind, userID, unixNano(now)).Scan(
			&code.ID, &code.CodeHash, &code.Kind, &code.Disabled, &createdAt,
			&expiresAt, &redeemedAt,
		); err != nil {
			return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("read consumed activation code: %w", err))
		}
		code.CreatedAt = fromUnixNano(createdAt)
		if expiresAt.Valid {
			value := fromUnixNano(expiresAt.Int64)
			code.ExpiresAt = &value
		}
		redeemedBy := userID
		code.RedeemedByUserID = &redeemedBy
		redeemedAtValue := fromUnixNano(redeemedAt)
		code.RedeemedAt = &redeemedAtValue
		codes = append(codes, code)
	}
	if _, err := t.tx.ExecContext(ctx, `RELEASE SAVEPOINT consume_codes`); err != nil {
		return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("release consume activation codes savepoint: %w", err))
	}
	return codes, nil
}

func (t transaction) rollbackConsumeCodes(ctx context.Context, cause error) error {
	var rollbackErr error
	if _, err := t.tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT consume_codes`); err != nil {
		rollbackErr = fmt.Errorf("rollback consume activation codes savepoint: %w", err)
	}
	var releaseErr error
	if _, err := t.tx.ExecContext(ctx, `RELEASE SAVEPOINT consume_codes`); err != nil {
		releaseErr = fmt.Errorf("release consume activation codes savepoint after rollback: %w", err)
	}
	return errors.Join(cause, rollbackErr, releaseErr)
}

func (t transaction) CountMailboxUnits(ctx context.Context, batchID string) (int, error) {
	var count int
	if err := t.tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM unit_redemptions WHERE batch_id = ? AND purpose = 'mailbox'
	`, batchID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count mailbox unit redemptions: %w", err)
	}
	return count, nil
}

func (t transaction) InsertMailboxUnitRedemption(ctx context.Context, redemption domain.UnitRedemption) error {
	if redemption.Purpose != domain.UnitPurposeMailbox || redemption.TargetDate != nil {
		return store.ErrConflict
	}
	return t.insertUnitRedemption(ctx, redemption, "insert mailbox unit redemption")
}

func (t transaction) SendingLayers(ctx context.Context, batchID string) (map[string]int, error) {
	rows, err := t.tx.QueryContext(ctx, `
		SELECT target_date, COUNT(*)
		FROM unit_redemptions
		WHERE batch_id = ? AND purpose = 'sending'
		GROUP BY target_date
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("query sending layers: %w", err)
	}
	defer rows.Close()
	layers := make(map[string]int)
	for rows.Next() {
		var targetDate string
		var count int
		if err := rows.Scan(&targetDate, &count); err != nil {
			return nil, fmt.Errorf("scan sending layers: %w", err)
		}
		layers[targetDate] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query sending layers: %w", err)
	}
	return layers, nil
}

func (t transaction) InsertSendingRedemption(ctx context.Context, redemption domain.UnitRedemption) error {
	if redemption.Purpose != domain.UnitPurposeSending || !canonicalTargetDate(redemption.TargetDate) {
		return store.ErrConflict
	}
	return t.insertUnitRedemption(ctx, redemption, "insert sending redemption")
}

func (t transaction) insertUnitRedemption(ctx context.Context, redemption domain.UnitRedemption, operation string) error {
	result, err := t.tx.ExecContext(ctx, `
		INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, target_date, redeemed_at)
		SELECT ?, ?, ?, ?, ?, ?
		FROM activation_codes
		WHERE id = ? AND kind = 'unit' AND redeemed_by_user_id = ? AND redeemed_at IS NOT NULL
	`, redemption.CodeID, redemption.UserID, redemption.BatchID, redemption.Purpose,
		optionalString(redemption.TargetDate), unixNano(redemption.RedeemedAt),
		redemption.CodeID, redemption.UserID)
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read %s result: %w", operation, err)
	}
	if changed != 1 {
		return store.ErrNotFound
	}
	return nil
}

func canonicalTargetDate(value *string) bool {
	if value == nil {
		return false
	}
	parsed, err := time.Parse("2006-01-02", *value)
	return err == nil && parsed.Format("2006-01-02") == *value
}

func optionalTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return unixNano(*value)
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

// Package interop 像 Thunderbird 一样驱动真实 SMTP 与 IMAP 协议会话，
// 针对真实存储、Redis 配额与协议服务器运行。
package interop

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/smtp"
	"path/filepath"
	"strings"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	rediscache "github.com/limao/mailcrate/internal/cache/redis"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/mail"
	imapserver "github.com/limao/mailcrate/internal/protocol/imapserver"
	smtpserver "github.com/limao/mailcrate/internal/protocol/smtpserver"
	"github.com/limao/mailcrate/internal/store/libsql"
	_ "modernc.org/sqlite"
)

const (
	interopPassword  = "interop-mailbox-pass"
	senderAddress    = "sender@interop.test"
	recipientAddress = "recipient@interop.test"
)

func TestThunderbirdStyleProtocolSession(t *testing.T) {
	_, smtpAddr, imapAddr := startInteropServices(t)

	sendInteropMail(t, smtpAddr, recipientAddress)

	c := loginInteropIMAP(t, imapAddr, recipientAddress)

	mailboxes := listInteropMailboxes(t, c)
	if len(mailboxes) != 3 {
		t.Fatalf("mailboxes = %v, want INBOX/Sent/Trash", mailboxes)
	}

	status, err := c.Select("INBOX", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if status.NumMessages != 1 {
		t.Fatalf("INBOX messages = %d, want 1", status.NumMessages)
	}

	headerSection := &imap.FetchItemBodySection{
		Specifier:    imap.PartSpecifierHeader,
		Peek:         true,
		HeaderFields: []string{"Subject"},
	}
	seqSet := imap.SeqSet{}
	seqSet.AddRange(1, 0)
	messages, err := c.Fetch(seqSet, &imap.FetchOptions{
		Envelope:      true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		RFC822Size:    true,
		BodySection:   []*imap.FetchItemBodySection{headerSection},
	}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("fetched messages = %d, want 1", len(messages))
	}
	fetched := messages[0]
	if fetched.Envelope == nil || fetched.Envelope.Subject != "Hello from Thunderbird" {
		t.Fatalf("fetched envelope = %#v", fetched.Envelope)
	}
	if fetched.BodyStructure == nil {
		t.Fatal("body structure missing")
	}
	header := string(fetched.FindBodySection(headerSection))
	if !strings.Contains(header, "Hello from Thunderbird") {
		t.Fatalf("header section = %q", header)
	}

	storeCommand := c.Store(seqSet, &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen},
	}, nil)
	if err := storeCommand.Close(); err != nil {
		t.Fatal(err)
	}
	flags := fetchInteropFlags(t, c, seqSet)
	if len(flags) != 1 || flags[0] != imap.FlagSeen {
		t.Fatalf("flags after STORE = %v", flags)
	}

	if _, err := c.Copy(seqSet, "Sent").Wait(); err != nil {
		t.Fatal(err)
	}
	sent, err := c.Select("Sent", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if sent.NumMessages != 1 {
		t.Fatalf("Sent after COPY = %d, want 1", sent.NumMessages)
	}

	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Move(seqSet, "Trash").Wait(); err != nil {
		t.Fatal(err)
	}
	trash, err := c.Select("Trash", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if trash.NumMessages != 1 {
		t.Fatalf("Trash after MOVE = %d, want 1", trash.NumMessages)
	}

	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	deleteCommand := c.Store(seqSet, &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted},
	}, nil)
	if err := deleteCommand.Close(); err != nil {
		t.Fatal(err)
	}
	expungeCommand := c.Expunge()
	if err := expungeCommand.Close(); err != nil {
		t.Fatal(err)
	}

	sentCopy := []byte("Subject: Sent copy\r\n\r\nappended body")
	appendCommand := c.Append("Sent", int64(len(sentCopy)), &imap.AppendOptions{
		Flags: []imap.Flag{imap.FlagSeen},
		Time:  time.Now(),
	})
	if _, err := appendCommand.Write(sentCopy); err != nil {
		t.Fatal(err)
	}
	if err := appendCommand.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := appendCommand.Wait(); err != nil {
		t.Fatal(err)
	}
	sent, err = c.Select("Sent", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if sent.NumMessages != 2 {
		t.Fatalf("Sent after APPEND = %d, want 2", sent.NumMessages)
	}
}

func TestSmtpAcceptsManySameBatchRecipients(t *testing.T) {
	store, smtpAddr, _ := startInteropServices(t)
	recipients := []string{
		recipientAddress, "r2@interop.test", "r3@interop.test", "r4@interop.test", "r5@interop.test",
	}
	sendInteropMail(t, smtpAddr, recipients...)

	for _, mailbox := range []string{"recipient-box", "r2-box", "r3-box", "r4-box", "r5-box"} {
		messages, err := store.ListMailboxMessages(context.Background(), mailbox, "INBOX",
			imapserver.MessageFields{UID: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) != 1 {
			t.Fatalf("mailbox %s INBOX messages = %d, want 1", mailbox, len(messages))
		}
	}
}

func startInteropServices(t *testing.T) (*libsql.Store, string, string) {
	t.Helper()
	store, dbPath := openInteropStore(t)
	seedInteropData(t, dbPath)
	redisCache, _ := openInteropRedis(t)
	t.Cleanup(func() { _ = redisCache.Close() })

	mailService := mail.NewService(store, redisCache, time.Now,
		domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3})
	smtpAddr, imapAddr := serveInteropProtocols(t, mailService, store)
	return store, smtpAddr, imapAddr
}

func sendInteropMail(t *testing.T, addr string, recipients ...string) {
	t.Helper()
	conn, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Auth(smtp.PlainAuth("", senderAddress, interopPassword, "127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if err := conn.Mail(senderAddress); err != nil {
		t.Fatal(err)
	}
	for _, recipient := range recipients {
		if err := conn.Rcpt(recipient); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := conn.Data()
	if err != nil {
		t.Fatal(err)
	}
	raw := "Subject: Hello from Thunderbird\r\n" +
		"Content-Type: multipart/alternative; boundary=alt\r\n\r\n" +
		"--alt\r\nContent-Type: text/plain\r\n\r\nHello from Thunderbird\r\n" +
		"--alt\r\nContent-Type: text/html\r\n\r\n<p>Hello from Thunderbird</p>\r\n" +
		"--alt--\r\n"
	if _, err := io.WriteString(writer, raw); err != nil {
		t.Fatal(err)
	}
	err = writer.Close()
	if err != nil {
		t.Fatalf("message delivery failed: %v", err)
	}
}

func loginInteropIMAP(t *testing.T, addr, address string) *imapclient.Client {
	t.Helper()
	c, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Login(address, interopPassword).Wait(); err != nil {
		t.Fatal(err)
	}
	return c
}

func listInteropMailboxes(t *testing.T, c *imapclient.Client) []string {
	t.Helper()
	mailboxes, err := c.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	result := make([]string, 0)
	for _, mailbox := range mailboxes {
		result = append(result, mailbox.Mailbox)
	}
	return result
}

func fetchInteropFlags(t *testing.T, c *imapclient.Client, seqSet imap.SeqSet) []imap.Flag {
	t.Helper()
	messages, err := c.Fetch(seqSet, &imap.FetchOptions{Flags: true}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) == 0 {
		return nil
	}
	return messages[0].Flags
}

func openInteropStore(t *testing.T) (*libsql.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "interop.db")
	store, err := libsql.Open(context.Background(), "file:"+path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, path
}

func seedInteropData(t *testing.T, dbPath string) {
	t.Helper()
	hash, err := domain.Hash(interopPassword)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC().Add(-time.Hour)
	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, username, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{"interop-user", "interop-user", "hash", domain.RoleUser, createdAt.UnixNano()}},
		{`INSERT INTO batches (id, user_id, kind, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{"interop-batch", "interop-user", domain.BatchTrial, createdAt.UnixNano(), expiresAt.UnixNano()}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"sender-box", "interop-batch", "sender", senderAddress, hash, interopPassword, createdAt.UnixNano(), expiresAt.UnixNano()}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"recipient-box", "interop-batch", "recipient", recipientAddress, hash, interopPassword, createdAt.UnixNano(), expiresAt.UnixNano()}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"r2-box", "interop-batch", "r2", "r2@interop.test", hash, interopPassword, createdAt.UnixNano(), expiresAt.UnixNano()}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"r3-box", "interop-batch", "r3", "r3@interop.test", hash, interopPassword, createdAt.UnixNano(), expiresAt.UnixNano()}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"r4-box", "interop-batch", "r4", "r4@interop.test", hash, interopPassword, createdAt.UnixNano(), expiresAt.UnixNano()}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{"r5-box", "interop-batch", "r5", "r5@interop.test", hash, interopPassword, createdAt.UnixNano(), expiresAt.UnixNano()}},
	}
	for _, statement := range statements {
		if _, err := raw.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("seed %s: %v", statement.query, err)
		}
	}
}

func openInteropRedis(t *testing.T) (*rediscache.Cache, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	cache, err := rediscache.New("redis://" + server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	return cache, server
}

func serveInteropProtocols(t *testing.T, mailService *mail.Service, store *libsql.Store) (string, string) {
	t.Helper()
	smtpServer := smtpserver.NewServer(mailService)
	smtpServer.AllowInsecureAuth = true
	smtpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = smtpServer.Serve(smtpListener) }()
	t.Cleanup(func() { _ = smtpServer.Close() })

	imapServer := imapserver.NewServer(mailService, store, nil)
	imapListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = imapServer.Serve(imapListener) }()
	t.Cleanup(func() { _ = imapServer.Close() })
	return smtpListener.Addr().String(), imapListener.Addr().String()
}

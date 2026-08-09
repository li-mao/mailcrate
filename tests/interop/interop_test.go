// Package interop drives real SMTP and IMAP protocol sessions the way
// Thunderbird does, against the real store, Redis quota, and protocol servers.
package interop

import (
	"bytes"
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
	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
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
	store, dbPath := openInteropStore(t)
	seedInteropData(t, dbPath)
	redisCache, _ := openInteropRedis(t)
	defer redisCache.Close()

	mailService := mail.NewService(store, redisCache, time.Now,
		domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3})
	smtpAddr, imapAddr := serveInteropProtocols(t, mailService, store)

	sendInteropMail(t, smtpAddr, true)
	sendInteropMail(t, smtpAddr, false)

	c := loginInteropIMAP(t, imapAddr, recipientAddress)
	defer c.Logout()

	mailboxes := listInteropMailboxes(t, c)
	if len(mailboxes) != 3 {
		t.Fatalf("mailboxes = %v, want INBOX/Sent/Trash", mailboxes)
	}

	status, err := c.Select("INBOX", false)
	if err != nil {
		t.Fatal(err)
	}
	if status.Messages != 1 {
		t.Fatalf("INBOX messages = %d, want 1", status.Messages)
	}

	headerSection := &imap.BodySectionName{
		Peek:         true,
		BodyPartName: imap.BodyPartName{Specifier: imap.HeaderSpecifier, Fields: []string{"Subject"}},
	}
	items := []imap.FetchItem{imap.FetchEnvelope, imap.FetchBodyStructure, imap.FetchRFC822Size, headerSection.FetchItem()}
	seqset := &imap.SeqSet{}
	seqset.AddRange(1, 0)
	messages := make(chan *imap.Message, 2)
	done := make(chan error, 1)
	go func() { done <- c.Fetch(seqset, items, messages) }()
	var fetched *imap.Message
	for message := range messages {
		fetched = message
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if fetched == nil || fetched.Envelope == nil || fetched.Envelope.Subject != "Hello from Thunderbird" {
		t.Fatalf("fetched envelope = %#v", fetched)
	}
	if fetched.BodyStructure == nil {
		t.Fatal("body structure missing")
	}
	header := fetchBodySections(t, c, seqset, []imap.FetchItem{headerSection.FetchItem()})
	if !strings.Contains(header, "Hello from Thunderbird") {
		t.Fatalf("header section = %q", header)
	}

	if err := c.Store(seqset, imap.FormatFlagsOp(imap.AddFlags, false), []interface{}{imap.SeenFlag}, nil); err != nil {
		t.Fatal(err)
	}
	flags := fetchInteropFlags(t, c, seqset)
	if len(flags) != 1 || flags[0] != imap.SeenFlag {
		t.Fatalf("flags after STORE = %v", flags)
	}

	if err := c.Copy(seqset, "Sent"); err != nil {
		t.Fatal(err)
	}
	sent, err := c.Select("Sent", false)
	if err != nil {
		t.Fatal(err)
	}
	if sent.Messages != 1 {
		t.Fatalf("Sent after COPY = %d, want 1", sent.Messages)
	}

	if _, err := c.Select("INBOX", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Move(seqset, "Trash"); err != nil {
		t.Fatal(err)
	}
	trash, err := c.Select("Trash", false)
	if err != nil {
		t.Fatal(err)
	}
	if trash.Messages != 1 {
		t.Fatalf("Trash after MOVE = %d, want 1", trash.Messages)
	}

	if _, err := c.Select("INBOX", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(seqset, imap.FormatFlagsOp(imap.AddFlags, false), []interface{}{imap.DeletedFlag}, nil); err != nil {
		t.Fatal(err)
	}
	expunged := make(chan uint32, 2)
	go func() {
		for range expunged {
		}
	}()
	if err := c.Expunge(expunged); err != nil {
		t.Fatal(err)
	}

	sentCopy := []byte("Subject: Sent copy\r\n\r\nappended body")
	if err := c.Append("Sent", []string{imap.SeenFlag}, time.Now(), bytes.NewReader(sentCopy)); err != nil {
		t.Fatal(err)
	}
	sent, err = c.Select("Sent", false)
	if err != nil {
		t.Fatal(err)
	}
	if sent.Messages != 2 {
		t.Fatalf("Sent after APPEND = %d, want 2", sent.Messages)
	}

}

func sendInteropMail(t *testing.T, addr string, expectSuccess bool) {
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
	if err := conn.Rcpt(recipientAddress); err != nil {
		t.Fatal(err)
	}
	writer, err := conn.Data()
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if expectSuccess {
		raw = "Subject: Hello from Thunderbird\r\n" +
			"Content-Type: multipart/alternative; boundary=alt\r\n\r\n" +
			"--alt\r\nContent-Type: text/plain\r\n\r\nHello from Thunderbird\r\n" +
			"--alt\r\nContent-Type: text/html\r\n\r\n<p>Hello from Thunderbird</p>\r\n" +
			"--alt--\r\n"
	} else {
		raw = "Subject: With attachment\r\n" +
			"Content-Type: multipart/mixed; boundary=mix\r\n\r\n" +
			"--mix\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
			"--mix\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"doc.pdf\"\r\n\r\nPDF\r\n" +
			"--mix--\r\n"
	}
	if _, err := io.WriteString(writer, raw); err != nil {
		t.Fatal(err)
	}
	err = writer.Close()
	if expectSuccess && err != nil {
		t.Fatalf("valid message rejected: %v", err)
	}
	if !expectSuccess && err == nil {
		t.Fatal("message with attachment was accepted")
	}
}

func loginInteropIMAP(t *testing.T, addr, address string) *client.Client {
	t.Helper()
	c, err := client.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Login(address, interopPassword); err != nil {
		t.Fatal(err)
	}
	return c
}

func listInteropMailboxes(t *testing.T, c *client.Client) []string {
	t.Helper()
	ch := make(chan *imap.MailboxInfo, 4)
	if err := c.List("", "*", ch); err != nil {
		t.Fatal(err)
	}
	result := make([]string, 0)
	for info := range ch {
		result = append(result, info.Name)
	}
	return result
}

func fetchBodySections(t *testing.T, c *client.Client, seqset *imap.SeqSet, items []imap.FetchItem) string {
	t.Helper()
	messages := make(chan *imap.Message, 2)
	done := make(chan error, 1)
	go func() { done <- c.Fetch(seqset, items, messages) }()
	var builder strings.Builder
	for message := range messages {
		for _, literal := range message.Body {
			raw, err := io.ReadAll(literal)
			if err != nil {
				t.Fatal(err)
			}
			builder.Write(raw)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return builder.String()
}

func fetchInteropFlags(t *testing.T, c *client.Client, seqset *imap.SeqSet) []string {
	t.Helper()
	messages := make(chan *imap.Message, 2)
	done := make(chan error, 1)
	go func() { done <- c.Fetch(seqset, []imap.FetchItem{imap.FetchFlags}, messages) }()
	var flags []string
	for message := range messages {
		flags = message.Flags
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return flags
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

	imapServer := imapserver.NewServer(mailService, store)
	imapServer.AllowInsecureAuth = true
	imapListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = imapServer.Serve(imapListener) }()
	t.Cleanup(func() { _ = imapServer.Close() })
	return smtpListener.Addr().String(), imapListener.Addr().String()
}

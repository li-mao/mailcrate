package imapserver

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/mail"
)

const wirePassword = "wire-test-pass"

type flagCall struct {
	mailboxID string
	folder    string
	uids      []uint32
	op        FlagsOp
	flags     []string
}

type copyCall struct {
	mailboxID string
	source    string
	dest      string
	uids      []uint32
}

type appendCall struct {
	mailboxID string
	folder    string
	flags     []string
	date      time.Time
}

type fakeRepository struct {
	messages  map[string][]Message
	flagCalls []flagCall
	copyCalls []copyCall
	moveCalls []copyCall
	expunges  []string
	appends   []appendCall
	appendUID uint32
}

func (r *fakeRepository) ListMailboxMessages(_ context.Context, mailboxID, folder string, _ MessageFields) ([]Message, error) {
	return r.messages[mailboxID+"|"+folder], nil
}

func (r *fakeRepository) AppendMailboxMessage(_ context.Context, mailboxID, folder string, _ []byte, flags []string, date time.Time) (uint32, error) {
	r.appendUID++
	r.appends = append(r.appends, appendCall{mailboxID: mailboxID, folder: folder, flags: flags, date: date})
	return r.appendUID, nil
}

func (r *fakeRepository) UpdateMailboxMessageFlags(_ context.Context, mailboxID, folder string, uids []uint32, op FlagsOp, flags []string, _ time.Time) error {
	r.flagCalls = append(r.flagCalls, flagCall{mailboxID: mailboxID, folder: folder, uids: uids, op: op, flags: flags})
	return nil
}

func (r *fakeRepository) CopyMailboxMessages(_ context.Context, mailboxID, source string, uids []uint32, dest string, _ time.Time) ([]uint32, error) {
	r.copyCalls = append(r.copyCalls, copyCall{mailboxID: mailboxID, source: source, dest: dest, uids: uids})
	return uids, nil
}

func (r *fakeRepository) MoveMailboxMessages(_ context.Context, mailboxID, source string, uids []uint32, dest string, _ time.Time) ([]uint32, error) {
	r.moveCalls = append(r.moveCalls, copyCall{mailboxID: mailboxID, source: source, dest: dest, uids: uids})
	return uids, nil
}

func (r *fakeRepository) ExpungeMailboxMessages(_ context.Context, mailboxID, folder string, uids []uint32, _ time.Time) error {
	r.expunges = append(r.expunges, folder)
	return nil
}

type fakeMailRepository struct {
	hash string
}

func (r fakeMailRepository) LookupMailbox(_ context.Context, address string, _ time.Time) (mail.Account, error) {
	return mail.Account{MailboxID: "mailbox-1", BatchID: "batch-1", Address: address, PasswordHash: r.hash}, nil
}

func (fakeMailRepository) StoreDelivery(context.Context, mail.Delivery) error { return nil }

func (fakeMailRepository) BatchQuota(context.Context, string, time.Time) (mail.BatchQuota, error) {
	return mail.BatchQuota{}, nil
}

func (fakeMailRepository) ListLiveBatches(context.Context, time.Time) ([]mail.BatchQuota, error) {
	return nil, nil
}

func (fakeMailRepository) QuotaUsage(context.Context, string, time.Time) (int, int, error) {
	return 0, 0, nil
}

// startTestServer 启动真实 v2 IMAP 服务器（fake 仓库）并返回地址。
func startTestServer(t *testing.T, repository Repository) string {
	t.Helper()
	hash, err := domain.Hash(wirePassword)
	if err != nil {
		t.Fatal(err)
	}
	service := mail.NewService(fakeMailRepository{hash: hash}, nil, time.Now, domain.QuotaPolicy{})
	server := NewServer(service, repository, nil)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String()
}

func connectAndLogin(t *testing.T, addr string) *imapclient.Client {
	t.Helper()
	client, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Login("sender@wire.test", wirePassword).Wait(); err != nil {
		t.Fatalf("login: %v", err)
	}
	return client
}

func inboxMessages() map[string][]Message {
	return map[string][]Message{
		"mailbox-1|INBOX": {
			{UID: 1, Raw: []byte("Subject: first\r\n\r\nbody one"), Flags: []string{"\\Seen"}, InternalDate: time.Now().UTC()},
			{UID: 5, Raw: []byte("Subject: second\r\n\r\nbody two"), Flags: nil, InternalDate: time.Now().UTC()},
		},
	}
}

package imapserver

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/limao/mailcrate/internal/mail"
)

type fakeRepository struct {
	messages  map[string][]Message
	flagCalls []flagCall
	copyCalls []copyCall
	moveCalls []copyCall
	expunges  []string
	appends   []appendCall
}

func (r *fakeRepository) ListMailboxMessages(_ context.Context, mailboxID, folder string, _ MessageFields) ([]Message, error) {
	return r.messages[mailboxID+"|"+folder], nil
}

func (r *fakeRepository) AppendMailboxMessage(_ context.Context, mailboxID, folder string, _ []byte, flags []string, date time.Time) error {
	r.appends = append(r.appends, appendCall{mailboxID: mailboxID, folder: folder, flags: flags, date: date})
	return nil
}

type appendCall struct {
	mailboxID string
	folder    string
	flags     []string
	date      time.Time
}

func TestMailboxCreateMessageDefaultsZeroDateToNow(t *testing.T) {
	before := time.Now().UTC()
	repository := &fakeRepository{}
	mbox := newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "Sent")
	raw := []byte("Subject: test\r\n\r\nbody")
	if err := mbox.CreateMessage(nil, time.Time{}, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if len(repository.appends) != 1 {
		t.Fatalf("appends = %d, want 1", len(repository.appends))
	}
	call := repository.appends[0]
	if call.mailboxID != "mailbox-1" || call.folder != "Sent" {
		t.Fatalf("append target = %s/%s, want mailbox-1/Sent", call.mailboxID, call.folder)
	}
	after := time.Now().UTC()
	if call.date.IsZero() || call.date.Before(before.Add(-time.Second)) || call.date.After(after.Add(time.Second)) {
		t.Fatalf("append date = %v, want now between %v and %v", call.date, before, after)
	}
}

func TestMailboxStatusReportsRequestedItems(t *testing.T) {
	now := time.Now().UTC()
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {
			{UID: 1, Raw: []byte("one"), Flags: []string{imap.SeenFlag}, InternalDate: now},
			{UID: 2, Raw: []byte("two"), Flags: nil, InternalDate: now},
		},
	}}
	mbox := newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "INBOX")

	items := []imap.StatusItem{
		imap.StatusMessages, imap.StatusRecent, imap.StatusUnseen,
		imap.StatusUidNext, imap.StatusUidValidity,
	}
	status, err := mbox.Status(items)
	if err != nil {
		t.Fatal(err)
	}
	if status.Messages != 2 || status.Recent != 2 || status.Unseen != 1 || status.UidNext != 3 || status.UidValidity != 1 {
		t.Fatalf("Status = messages=%d recent=%d unseen=%d uidnext=%d uidvalidity=%d, want 2/2/1/3/1",
			status.Messages, status.Recent, status.Unseen, status.UidNext, status.UidValidity)
	}
	for _, item := range items {
		if _, ok := status.Items[item]; !ok {
			t.Fatalf("Status.Items missing requested item %q", item)
		}
	}
}

func TestMailboxStatusUidNextUsesMaxUID(t *testing.T) {
	now := time.Now().UTC()
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {
			{UID: 1, Flags: []string{imap.SeenFlag}, InternalDate: now},
			{UID: 5, InternalDate: now},
		},
	}}
	mbox := newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "INBOX")

	status, err := mbox.Status([]imap.StatusItem{imap.StatusMessages, imap.StatusUnseen, imap.StatusUidNext})
	if err != nil {
		t.Fatal(err)
	}
	if status.Messages != 2 || status.Unseen != 1 || status.UidNext != 6 {
		t.Fatalf("Status = messages=%d unseen=%d uidnext=%d, want 2/1/6", status.Messages, status.Unseen, status.UidNext)
	}
}

func TestMailboxStatusHonorsOnlyRequestedItems(t *testing.T) {
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {{UID: 1, Raw: []byte("one"), InternalDate: time.Now()}},
	}}
	mbox := newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "INBOX")

	status, err := mbox.Status([]imap.StatusItem{imap.StatusMessages})
	if err != nil {
		t.Fatal(err)
	}
	if status.Messages != 1 || status.UidNext != 0 {
		t.Fatalf("Status = messages=%d uidnext=%d, want 1/0", status.Messages, status.UidNext)
	}
	if _, ok := status.Items[imap.StatusMessages]; !ok {
		t.Fatal("Status.Items missing requested Messages item")
	}
	if _, ok := status.Items[imap.StatusUidNext]; ok {
		t.Fatal("Status.Items contains unrequested UidNext item")
	}
}

func TestMailboxListMessagesReturnsStoredMessages(t *testing.T) {
	now := time.Now().UTC()
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {
			{UID: 7, Raw: []byte("Subject: first\r\n\r\nbody"), Flags: []string{imap.SeenFlag}, InternalDate: now},
			{UID: 9, Raw: []byte("Subject: second\r\n\r\nbody"), Flags: nil, InternalDate: now},
		},
	}}
	mbox := newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "INBOX")

	seqset := &imap.SeqSet{}
	seqset.AddRange(1, 0)
	ch := make(chan *imap.Message, 4)
	if err := mbox.ListMessages(false, seqset, []imap.FetchItem{imap.FetchFlags, imap.FetchUid}, ch); err != nil {
		t.Fatal(err)
	}
	var got []*imap.Message
	for message := range ch {
		got = append(got, message)
	}
	if len(got) != 2 || got[0].Uid != 7 || got[1].Uid != 9 {
		t.Fatalf("ListMessages = %d messages with uids %d/%d, want 2 with 7/9", len(got), got[0].Uid, got[1].Uid)
	}
}

func TestMailboxListMessagesServesRequestedFetchItems(t *testing.T) {
	raw := []byte("Subject: hello\r\nFrom: sender@mail.test\r\nTo: rcpt@mail.test\r\nContent-Type: text/plain\r\n\r\nhello body")
	now := time.Now().UTC()
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {{UID: 7, Raw: raw, Flags: []string{imap.SeenFlag}, InternalDate: now}},
	}}
	mbox := newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "INBOX")

	seqset := &imap.SeqSet{}
	seqset.AddRange(1, 0)
	items := []imap.FetchItem{imap.FetchEnvelope, imap.FetchBodyStructure, imap.FetchFlags, imap.FetchUid, imap.FetchRFC822Size, imap.FetchRFC822}
	ch := make(chan *imap.Message, 2)
	if err := mbox.ListMessages(false, seqset, items, ch); err != nil {
		t.Fatal(err)
	}
	var got []*imap.Message
	for message := range ch {
		got = append(got, message)
	}
	if len(got) != 1 {
		t.Fatalf("ListMessages returned %d messages, want 1", len(got))
	}
	message := got[0]
	if message.Uid != 7 || message.Size != uint32(len(raw)) || len(message.Flags) != 1 {
		t.Fatalf("fetch fields = uid %d size %d flags %v", message.Uid, message.Size, message.Flags)
	}
	if message.Envelope == nil || message.Envelope.Subject != "hello" {
		t.Fatalf("envelope = %#v, want subject hello", message.Envelope)
	}
	if message.BodyStructure == nil {
		t.Fatal("body structure missing")
	}
	var body imap.Literal
	for section, literal := range message.Body {
		if section.FetchItem() == imap.FetchRFC822 {
			body = literal
			break
		}
	}
	if body == nil {
		t.Fatal("RFC822 body section missing")
	}
	content, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != string(raw) {
		t.Fatalf("RFC822 body = %q, want %q", content, raw)
	}
}

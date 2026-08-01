package imapserver

import (
	"context"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/limao/mailsendbox/internal/mail"
)

type fakeRepository struct {
	messages map[string][]Message
}

func (r *fakeRepository) ListMailboxMessages(_ context.Context, mailboxID, folder string) ([]Message, error) {
	return r.messages[mailboxID+"|"+folder], nil
}

func (r *fakeRepository) AppendMailboxMessage(_ context.Context, _ string, _ string, _ []byte, _ []string, _ time.Time) error {
	return nil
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
			{UID: 7, Raw: []byte("first"), Flags: []string{imap.SeenFlag}, InternalDate: now},
			{UID: 9, Raw: []byte("second"), Flags: nil, InternalDate: now},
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

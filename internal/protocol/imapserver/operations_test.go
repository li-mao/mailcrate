package imapserver

import (
	"context"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/limao/mailsendbox/internal/mail"
)

type flagCall struct {
	mailboxID string
	folder    string
	uids      []uint32
	op        imap.FlagsOp
	flags     []string
}

type copyCall struct {
	mailboxID string
	source    string
	dest      string
	uids      []uint32
}

var _ backend.MoveMailbox = (*mailbox)(nil)

func (r *fakeRepository) UpdateMailboxMessageFlags(_ context.Context, mailboxID, folder string, uids []uint32, op imap.FlagsOp, flags []string, _ time.Time) error {
	r.flagCalls = append(r.flagCalls, flagCall{mailboxID: mailboxID, folder: folder, uids: append([]uint32(nil), uids...), op: op, flags: append([]string(nil), flags...)})
	return nil
}

func (r *fakeRepository) CopyMailboxMessages(_ context.Context, mailboxID, source string, uids []uint32, dest string, _ time.Time) error {
	r.copyCalls = append(r.copyCalls, copyCall{mailboxID: mailboxID, source: source, dest: dest, uids: append([]uint32(nil), uids...)})
	return nil
}

func (r *fakeRepository) MoveMailboxMessages(_ context.Context, mailboxID, source string, uids []uint32, dest string, _ time.Time) error {
	r.moveCalls = append(r.moveCalls, copyCall{mailboxID: mailboxID, source: source, dest: dest, uids: append([]uint32(nil), uids...)})
	return nil
}

func (r *fakeRepository) ExpungeMailboxMessages(_ context.Context, mailboxID, folder string, _ time.Time) error {
	r.expunges = append(r.expunges, mailboxID+"|"+folder)
	return nil
}

func newTestMailbox(messages []Message) *mailbox {
	repository := &fakeRepository{messages: map[string][]Message{"mailbox-1|INBOX": messages}}
	return newMailbox(&user{account: mail.Account{MailboxID: "mailbox-1"}, repository: repository}, "INBOX")
}

func TestMailboxUpdateMessagesFlagsAddsFlags(t *testing.T) {
	mbox := newTestMailbox([]Message{
		{UID: 1, Raw: []byte("Subject: a\r\n\r\nbody")},
		{UID: 2, Raw: []byte("Subject: b\r\n\r\nbody")},
	})
	seqset := &imap.SeqSet{}
	seqset.AddRange(1, 0)

	if err := mbox.UpdateMessagesFlags(false, seqset, imap.AddFlags, []string{imap.SeenFlag}); err != nil {
		t.Fatal(err)
	}
	calls := mbox.user.repository.(*fakeRepository).flagCalls
	if len(calls) != 1 {
		t.Fatalf("flag calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.mailboxID != "mailbox-1" || call.folder != "INBOX" || call.op != imap.AddFlags || len(call.flags) != 1 || call.flags[0] != imap.SeenFlag {
		t.Fatalf("flag call = %#v", call)
	}
	if len(call.uids) != 2 || call.uids[0] != 1 || call.uids[1] != 2 {
		t.Fatalf("flag uids = %v, want [1 2]", call.uids)
	}
}

func TestMailboxUpdateMessagesFlagsResolvesUIDs(t *testing.T) {
	mbox := newTestMailbox([]Message{
		{UID: 7, Raw: []byte("Subject: a\r\n\r\nbody")},
		{UID: 9, Raw: []byte("Subject: b\r\n\r\nbody")},
	})
	seqset := &imap.SeqSet{}
	seqset.AddRange(9, 9)

	if err := mbox.UpdateMessagesFlags(true, seqset, imap.RemoveFlags, []string{imap.SeenFlag}); err != nil {
		t.Fatal(err)
	}
	call := mbox.user.repository.(*fakeRepository).flagCalls[0]
	if len(call.uids) != 1 || call.uids[0] != 9 || call.op != imap.RemoveFlags {
		t.Fatalf("flag call = %#v", call)
	}
}

func TestMailboxCopyMessagesRejectsUnknownDestination(t *testing.T) {
	mbox := newTestMailbox([]Message{{UID: 1, Raw: []byte("Subject: a\r\n\r\nbody")}})
	seqset := &imap.SeqSet{}
	seqset.AddRange(1, 1)

	err := mbox.CopyMessages(true, seqset, "Drafts")
	if err != backend.ErrNoSuchMailbox {
		t.Fatalf("CopyMessages error = %v, want ErrNoSuchMailbox", err)
	}
	if calls := mbox.user.repository.(*fakeRepository).copyCalls; len(calls) != 0 {
		t.Fatalf("copy calls = %d, want 0", len(calls))
	}
}

func TestMailboxCopyMessagesCopiesToDestination(t *testing.T) {
	mbox := newTestMailbox([]Message{{UID: 7, Raw: []byte("Subject: a\r\n\r\nbody")}})
	seqset := &imap.SeqSet{}
	seqset.AddRange(7, 7)

	if err := mbox.CopyMessages(true, seqset, "Sent"); err != nil {
		t.Fatal(err)
	}
	calls := mbox.user.repository.(*fakeRepository).copyCalls
	if len(calls) != 1 || calls[0].source != "INBOX" || calls[0].dest != "Sent" || calls[0].uids[0] != 7 {
		t.Fatalf("copy calls = %#v", calls)
	}
}

func TestMailboxMoveMessagesMovesToDestination(t *testing.T) {
	mbox := newTestMailbox([]Message{{UID: 7, Raw: []byte("Subject: a\r\n\r\nbody")}})
	seqset := &imap.SeqSet{}
	seqset.AddRange(7, 7)

	if err := mbox.MoveMessages(true, seqset, "Trash"); err != nil {
		t.Fatal(err)
	}
	calls := mbox.user.repository.(*fakeRepository).moveCalls
	if len(calls) != 1 || calls[0].source != "INBOX" || calls[0].dest != "Trash" || calls[0].uids[0] != 7 {
		t.Fatalf("move calls = %#v", calls)
	}
}

func TestMailboxExpungePermanentlyDeletesDeletedMessages(t *testing.T) {
	mbox := newTestMailbox([]Message{{UID: 1, Raw: []byte("Subject: a\r\n\r\nbody")}})

	if err := mbox.Expunge(); err != nil {
		t.Fatal(err)
	}
	expunges := mbox.user.repository.(*fakeRepository).expunges
	if len(expunges) != 1 || expunges[0] != "mailbox-1|INBOX" {
		t.Fatalf("expunges = %v", expunges)
	}
}

func TestMailboxSearchMessagesHonorsCriteria(t *testing.T) {
	mbox := newTestMailbox([]Message{
		{UID: 7, Raw: []byte("Subject: a\r\n\r\nbody"), Flags: []string{imap.SeenFlag}},
		{UID: 9, Raw: []byte("Subject: b\r\n\r\nbody"), Flags: []string{imap.DeletedFlag}},
		{UID: 11, Raw: []byte("Subject: c\r\n\r\nbody"), Flags: nil},
	})

	deleted := imap.NewSearchCriteria()
	deleted.WithFlags = []string{imap.DeletedFlag}
	if ids, err := mbox.SearchMessages(true, deleted); err != nil || len(ids) != 1 || ids[0] != 9 {
		t.Fatalf("search \\Deleted = %v, %v", ids, err)
	}

	unseen := imap.NewSearchCriteria()
	unseen.WithoutFlags = []string{imap.SeenFlag}
	if ids, err := mbox.SearchMessages(true, unseen); err != nil || len(ids) != 2 || ids[0] != 9 || ids[1] != 11 {
		t.Fatalf("search without \\Seen = %v, %v", ids, err)
	}

	notDeleted := imap.NewSearchCriteria()
	notDeleted.Not = []*imap.SearchCriteria{deleted}
	if ids, err := mbox.SearchMessages(true, notDeleted); err != nil || len(ids) != 2 || ids[0] != 7 || ids[1] != 11 {
		t.Fatalf("search NOT \\Deleted = %v, %v", ids, err)
	}

	seen := imap.NewSearchCriteria()
	seen.WithFlags = []string{imap.SeenFlag}
	if ids, err := mbox.SearchMessages(false, seen); err != nil || len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("search SEEN sequence = %v, %v", ids, err)
	}

	if ids, err := mbox.SearchMessages(true, nil); err != nil || len(ids) != 3 {
		t.Fatalf("search all = %v, %v", ids, err)
	}
}

package imapserver

import (
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestLoginRejectsWrongPassword(t *testing.T) {
	addr := startTestServer(t, &fakeRepository{})
	client, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Login("sender@wire.test", "wrong-password").Wait(); err == nil {
		t.Fatal("login with wrong password succeeded")
	}
}

func TestListReturnsThreeMailboxes(t *testing.T) {
	addr := startTestServer(t, &fakeRepository{})
	client := connectAndLogin(t, addr)

	mailboxes, err := client.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, mailbox := range mailboxes {
		names = append(names, mailbox.Mailbox)
	}
	if len(names) != 3 || names[0] != "INBOX" || names[1] != "Sent" || names[2] != "Trash" {
		t.Fatalf("mailboxes = %v, want INBOX/Sent/Trash", names)
	}
}

func TestSelectReportsMessagesAndUIDNext(t *testing.T) {
	addr := startTestServer(t, &fakeRepository{messages: inboxMessages()})
	client := connectAndLogin(t, addr)

	data, err := client.Select("INBOX", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if data.NumMessages != 2 || data.UIDNext != 6 || data.UIDValidity != 1 {
		t.Fatalf("Select = messages=%d uidnext=%d uidvalidity=%d, want 2/6/1",
			data.NumMessages, data.UIDNext, data.UIDValidity)
	}
}

func TestStatusReportsRequestedItems(t *testing.T) {
	addr := startTestServer(t, &fakeRepository{messages: inboxMessages()})
	client := connectAndLogin(t, addr)

	data, err := client.Status("INBOX", &imap.StatusOptions{
		NumMessages: true, NumUnseen: true, UIDNext: true,
	}).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if data.NumMessages == nil || *data.NumMessages != 2 {
		t.Fatalf("NumMessages = %v, want 2", data.NumMessages)
	}
	if data.NumUnseen == nil || *data.NumUnseen != 1 {
		t.Fatalf("NumUnseen = %v, want 1", data.NumUnseen)
	}
	if data.UIDNext != 6 {
		t.Fatalf("UIDNext = %d, want 6", data.UIDNext)
	}
}

func TestFetchServesRequestedFields(t *testing.T) {
	raw := []byte("Subject: hello\r\nFrom: sender@mail.test\r\nTo: rcpt@mail.test\r\nContent-Type: text/plain\r\n\r\nhello body")
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {{UID: 7, Raw: raw, Flags: []string{"\\Seen"}, InternalDate: time.Now().UTC()}},
	}}
	addr := startTestServer(t, repository)
	client := connectAndLogin(t, addr)
	if _, err := client.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}

	headerSection := &imap.FetchItemBodySection{
		Specifier:    imap.PartSpecifierHeader,
		Peek:         true,
		HeaderFields: []string{"Subject"},
	}
	options := &imap.FetchOptions{
		Envelope:      true,
		Flags:         true,
		RFC822Size:    true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		BodySection:   []*imap.FetchItemBodySection{headerSection},
	}
	messages, err := client.Fetch(imap.SeqSetNum(1), options).Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("fetched messages = %d, want 1", len(messages))
	}
	message := messages[0]
	if message.UID != 7 || message.RFC822Size != int64(len(raw)) || len(message.Flags) != 1 {
		t.Fatalf("fetch fields = uid %d size %d flags %v", message.UID, message.RFC822Size, message.Flags)
	}
	if message.Envelope == nil || message.Envelope.Subject != "hello" {
		t.Fatalf("envelope = %#v, want subject hello", message.Envelope)
	}
	if message.BodyStructure == nil {
		t.Fatal("body structure missing")
	}
	header := string(message.FindBodySection(headerSection))
	if !strings.Contains(header, "Subject: hello") {
		t.Fatalf("header section = %q, want Subject header", header)
	}
}

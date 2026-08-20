package imapserver

import (
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func TestStoreAddsFlagsResolvingUIDs(t *testing.T) {
	repository := &fakeRepository{messages: inboxMessages()}
	addr := startTestServer(t, repository)
	client := connectAndLogin(t, addr)
	if _, err := client.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}

	command := client.Store(imap.UIDSetNum(5), &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen},
	}, nil)
	if err := command.Close(); err != nil {
		t.Fatal(err)
	}
	if len(repository.flagCalls) != 1 {
		t.Fatalf("flag calls = %d, want 1", len(repository.flagCalls))
	}
	call := repository.flagCalls[0]
	if len(call.uids) != 1 || call.uids[0] != 5 || call.op != FlagsOpAdd || call.flags[0] != "\\Seen" {
		t.Fatalf("flag call = %#v, want uid 5 add \\Seen", call)
	}
}

func TestCopyAndMoveResolveUIDs(t *testing.T) {
	repository := &fakeRepository{messages: inboxMessages()}
	addr := startTestServer(t, repository)
	client := connectAndLogin(t, addr)
	if _, err := client.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}

	if _, err := client.Copy(imap.SeqSetNum(1, 2), "Sent").Wait(); err != nil {
		t.Fatal(err)
	}
	if len(repository.copyCalls) != 1 || repository.copyCalls[0].dest != "Sent" ||
		len(repository.copyCalls[0].uids) != 2 {
		t.Fatalf("copy calls = %#v, want two uids to Sent", repository.copyCalls)
	}

	if _, err := client.Move(imap.SeqSetNum(2), "Trash").Wait(); err != nil {
		t.Fatal(err)
	}
	if len(repository.moveCalls) != 1 || repository.moveCalls[0].dest != "Trash" ||
		len(repository.moveCalls[0].uids) != 1 || repository.moveCalls[0].uids[0] != 5 {
		t.Fatalf("move calls = %#v, want uid 5 to Trash", repository.moveCalls)
	}
}

func TestExpungeDeletesFlaggedMessages(t *testing.T) {
	repository := &fakeRepository{messages: map[string][]Message{
		"mailbox-1|INBOX": {
			{UID: 1, Flags: []string{"\\Deleted"}},
			{UID: 2, Flags: nil},
		},
	}}
	addr := startTestServer(t, repository)
	client := connectAndLogin(t, addr)
	if _, err := client.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}

	command := client.Expunge()
	if err := command.Close(); err != nil {
		t.Fatal(err)
	}
	if len(repository.expunges) != 1 || repository.expunges[0] != "INBOX" {
		t.Fatalf("expunges = %v, want [INBOX]", repository.expunges)
	}
}

func TestAppendStoresMessageAndReturnsUID(t *testing.T) {
	repository := &fakeRepository{messages: inboxMessages()}
	addr := startTestServer(t, repository)
	client := connectAndLogin(t, addr)

	raw := []byte("Subject: appended\r\n\r\nbody")
	command := client.Append("Sent", int64(len(raw)), &imap.AppendOptions{
		Flags: []imap.Flag{imap.FlagSeen},
		Time:  time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC),
	})
	if _, err := command.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := command.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := command.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if data.UID != 1 || data.UIDValidity != 1 {
		t.Fatalf("AppendData = uid %d validity %d, want 1/1", data.UID, data.UIDValidity)
	}
	if len(repository.appends) != 1 || repository.appends[0].folder != "Sent" ||
		len(repository.appends[0].flags) != 1 || repository.appends[0].flags[0] != "\\Seen" {
		t.Fatalf("appends = %#v, want Sent with \\Seen", repository.appends)
	}
}

func TestAppendRejectsOversizeMessage(t *testing.T) {
	addr := startTestServer(t, &fakeRepository{messages: inboxMessages()})
	client := connectAndLogin(t, addr)

	raw := make([]byte, 16*1024+1)
	command := client.Append("Sent", int64(len(raw)), nil)
	if _, err := command.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := command.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := command.Wait(); err == nil {
		t.Fatal("oversize APPEND accepted")
	}
}

func TestSearchHonorsFlags(t *testing.T) {
	addr := startTestServer(t, &fakeRepository{messages: inboxMessages()})
	client := connectAndLogin(t, addr)
	if _, err := client.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}

	data, err := client.Search(&imap.SearchCriteria{
		NotFlag: []imap.Flag{imap.FlagSeen},
	}, nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	seqs := data.AllSeqNums()
	if len(seqs) != 1 || seqs[0] != 2 {
		t.Fatalf("search seqs = %v, want [2]", seqs)
	}
}

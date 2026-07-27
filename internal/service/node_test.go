package service

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store/libsql"
	_ "modernc.org/sqlite"
)

func TestAssignHomeNodeNeverMovesExistingUser(t *testing.T) {
	svc, database := newNodeService(t)
	createNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp-01.mail.test", IMAPHostname: "imap-01.mail.test", MailboxCapacity: 1, AcceptingAssignments: true})
	createNode(t, svc, RegisterNodeInput{ID: "node-02", SMTPHostname: "smtp-02.mail.test", IMAPHostname: "imap-02.mail.test", MailboxCapacity: 10, AcceptingAssignments: true})
	createUser(t, database, "user-1")

	first, err := svc.AssignHomeNode(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.AssignHomeNode(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != "node-01" || second.ID != first.ID {
		t.Fatalf("home node changed: first=%q second=%q", first.ID, second.ID)
	}
}

func TestDuplicateNodeIDIsRejected(t *testing.T) {
	svc, _ := newNodeService(t)
	input := RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test", MailboxCapacity: 10, AcceptingAssignments: true}
	createNode(t, svc, input)

	if _, err := svc.Register(context.Background(), input); !errors.Is(err, ErrNodeAlreadyExists) {
		t.Fatalf("duplicate Register error = %v, want ErrNodeAlreadyExists", err)
	}
}

func TestRegisterRejectsNodeIDThatCannotBeAddressed(t *testing.T) {
	svc, _ := newNodeService(t)
	input := RegisterNodeInput{
		ID: "rack/node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		MailboxCapacity: 10, AcceptingAssignments: true,
	}
	if _, err := svc.Register(context.Background(), input); !errors.Is(err, ErrNodeInvalid) {
		t.Fatalf("path-unsafe Register error = %v, want ErrNodeInvalid", err)
	}
}

func TestRegisterRejectsURLOrPortInProtocolHostname(t *testing.T) {
	svc, _ := newNodeService(t)
	for _, smtpHostname := range []string{"https://smtp.mail.test", "smtp.mail.test:587"} {
		input := RegisterNodeInput{
			ID: "node-01", SMTPHostname: smtpHostname, IMAPHostname: "imap.mail.test",
			MailboxCapacity: 10, AcceptingAssignments: true,
		}
		if _, err := svc.Register(context.Background(), input); !errors.Is(err, ErrNodeInvalid) {
			t.Fatalf("SMTP hostname %q Register error = %v, want ErrNodeInvalid", smtpHostname, err)
		}
	}
}

func TestAssignHomeNodeUsesHealthyEnabledCapacityAndStableOrder(t *testing.T) {
	svc, database := newNodeService(t)
	disabled := registerNode(t, svc, RegisterNodeInput{ID: "node-00", SMTPHostname: "smtp-00.mail.test", IMAPHostname: "imap-00.mail.test", MailboxCapacity: 10})
	unhealthy := registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp-01.mail.test", IMAPHostname: "imap-01.mail.test", MailboxCapacity: 10, AcceptingAssignments: true})
	first := registerNode(t, svc, RegisterNodeInput{ID: "node-02", SMTPHostname: "smtp-02.mail.test", IMAPHostname: "imap-02.mail.test", MailboxCapacity: 1, AcceptingAssignments: true})
	second := registerNode(t, svc, RegisterNodeInput{ID: "node-03", SMTPHostname: "smtp-03.mail.test", IMAPHostname: "imap-03.mail.test", MailboxCapacity: 10, AcceptingAssignments: true})
	reportHealthy(t, svc, disabled)
	reportHealthy(t, svc, first)
	reportHealthy(t, svc, second)
	_ = unhealthy

	createUser(t, database, "user-1")
	createUser(t, database, "user-2")
	createUser(t, database, "user-3")

	assigned, err := svc.AssignHomeNode(context.Background(), "user-1")
	if err != nil || assigned.ID != "node-02" {
		t.Fatalf("first assignment = %#v, %v; want node-02", assigned, err)
	}
	assigned, err = svc.AssignHomeNode(context.Background(), "user-2")
	if err != nil || assigned.ID != "node-03" {
		t.Fatalf("second assignment = %#v, %v; want node-03", assigned, err)
	}
	assigned, err = svc.AssignHomeNode(context.Background(), "user-3")
	if err != nil || assigned.ID != "node-03" {
		t.Fatalf("third assignment = %#v, %v; want node-03", assigned, err)
	}
}

func TestAssignHomeNodeFailsClosedWithoutEligibleNode(t *testing.T) {
	svc, database := newNodeService(t)
	registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test", MailboxCapacity: 10, AcceptingAssignments: true})
	createUser(t, database, "user-1")

	if _, err := svc.AssignHomeNode(context.Background(), "user-1"); !errors.Is(err, ErrNoNodeAvailable) {
		t.Fatalf("AssignHomeNode error = %v, want ErrNoNodeAvailable", err)
	}
}

func TestConcurrentAssignmentsDoNotExceedNodeCapacity(t *testing.T) {
	svc, database := newNodeService(t)
	first := registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp-01.mail.test", IMAPHostname: "imap-01.mail.test", MailboxCapacity: 1, AcceptingAssignments: true})
	second := registerNode(t, svc, RegisterNodeInput{ID: "node-02", SMTPHostname: "smtp-02.mail.test", IMAPHostname: "imap-02.mail.test", MailboxCapacity: 1, AcceptingAssignments: true})
	reportHealthy(t, svc, first)
	reportHealthy(t, svc, second)
	createUser(t, database, "user-1")
	createUser(t, database, "user-2")

	start := make(chan struct{})
	results := make(chan domain.Node, 2)
	errs := make(chan error, 2)
	var workers sync.WaitGroup
	for _, userID := range []string{"user-1", "user-2"} {
		workers.Add(1)
		go func(userID string) {
			defer workers.Done()
			<-start
			node, err := svc.AssignHomeNode(context.Background(), userID)
			results <- node
			errs <- err
		}(userID)
	}
	close(start)
	workers.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent assignment error: %v", err)
		}
	}
	seen := make(map[string]int)
	for node := range results {
		seen[node.ID]++
	}
	if seen["node-01"] != 1 || seen["node-02"] != 1 {
		t.Fatalf("concurrent assignments = %#v, want one user per node", seen)
	}
}

func TestNodeSecretIsReturnedOnceAndRequiredForHealth(t *testing.T) {
	svc, _ := newNodeService(t)
	node := registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test", MailboxCapacity: 10, AcceptingAssignments: true})
	if node.Secret == "" {
		t.Fatal("Register returned an empty node secret")
	}
	listed, err := svc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Secret != "" {
		t.Fatalf("persisted node exposed secret: %#v", listed)
	}
	if _, err := svc.ReportHealth(context.Background(), node.ID, "wrong-secret", true); !errors.Is(err, ErrNodeUnauthenticated) {
		t.Fatalf("wrong-secret ReportHealth error = %v, want ErrNodeUnauthenticated", err)
	}
	updated, err := svc.ReportHealth(context.Background(), node.ID, node.Secret, true)
	if err != nil || !updated.Healthy {
		t.Fatalf("ReportHealth = %#v, %v; want healthy node", updated, err)
	}
}

func newNodeService(t *testing.T) (*NodeService, *libsql.Store) {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "nodes.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	svc, err := NewNodeService(database, clock.Fixed{Value: time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return svc, database
}

func registerNode(t *testing.T, svc *NodeService, input RegisterNodeInput) domain.Node {
	t.Helper()
	node, err := svc.Register(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func createNode(t *testing.T, svc *NodeService, input RegisterNodeInput) domain.Node {
	t.Helper()
	node := registerNode(t, svc, input)
	reportHealthy(t, svc, node)
	return node
}

func reportHealthy(t *testing.T, svc *NodeService, node domain.Node) {
	t.Helper()
	if _, err := svc.ReportHealth(context.Background(), node.ID, node.Secret, true); err != nil {
		t.Fatal(err)
	}
}

func createUser(t *testing.T, database *libsql.Store, id string) {
	t.Helper()
	_, created, err := database.CreateUserIfAbsent(context.Background(), domain.User{
		ID: id, Username: id, PasswordHash: "hash", Role: domain.RoleUser,
		CreatedAt: time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || !created {
		t.Fatalf("create user %q = %t, %v", id, created, err)
	}
}

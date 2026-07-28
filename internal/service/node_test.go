package service

import (
	"context"
	"crypto/sha256"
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
	createNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp-01.mail.test", IMAPHostname: "imap-01.mail.test", UserCapacity: 1, AcceptingAssignments: true})
	createNode(t, svc, RegisterNodeInput{ID: "node-02", SMTPHostname: "smtp-02.mail.test", IMAPHostname: "imap-02.mail.test", UserCapacity: 10, AcceptingAssignments: true})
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
	input := RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test", UserCapacity: 10, AcceptingAssignments: true}
	createNode(t, svc, input)

	if _, err := svc.Register(context.Background(), input); !errors.Is(err, ErrNodeAlreadyExists) {
		t.Fatalf("duplicate Register error = %v, want ErrNodeAlreadyExists", err)
	}
}

func TestRegisterRejectsNodeIDThatCannotBeAddressed(t *testing.T) {
	svc, _ := newNodeService(t)
	input := RegisterNodeInput{
		ID: "rack/node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 10, AcceptingAssignments: true,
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
			UserCapacity: 10, AcceptingAssignments: true,
		}
		if _, err := svc.Register(context.Background(), input); !errors.Is(err, ErrNodeInvalid) {
			t.Fatalf("SMTP hostname %q Register error = %v, want ErrNodeInvalid", smtpHostname, err)
		}
	}
}

func TestRegisterAndUpdateRejectHostnameWhitespace(t *testing.T) {
	svc, _ := newNodeService(t)
	for _, smtpHostname := range []string{" smtp.mail.test", "smtp.mail.test "} {
		input := RegisterNodeInput{
			ID: "node-01", SMTPHostname: smtpHostname, IMAPHostname: "imap.mail.test",
			UserCapacity: 10, AcceptingAssignments: true,
		}
		if _, err := svc.Register(context.Background(), input); !errors.Is(err, ErrNodeInvalid) {
			t.Fatalf("SMTP hostname %q Register error = %v, want ErrNodeInvalid", smtpHostname, err)
		}
	}
	node := registerNode(t, svc, RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 10, AcceptingAssignments: true,
	})
	spaced := " imap.mail.test"
	if _, err := svc.Update(context.Background(), node.ID, UpdateNodeInput{IMAPHostname: &spaced}); !errors.Is(err, ErrNodeInvalid) {
		t.Fatalf("spaced Update error = %v, want ErrNodeInvalid", err)
	}
}

func TestUpdateRejectsCapacityBelowAssignedUsers(t *testing.T) {
	svc, database := newNodeService(t)
	node := createNode(t, svc, RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 2, AcceptingAssignments: true,
	})
	for _, userID := range []string{"user-1", "user-2"} {
		createUser(t, database, userID)
		if _, err := svc.AssignHomeNode(context.Background(), userID); err != nil {
			t.Fatal(err)
		}
	}
	one := 1
	if _, err := svc.Update(context.Background(), node.ID, UpdateNodeInput{UserCapacity: &one}); !errors.Is(err, ErrNodeUserCapacityBelowAssigned) {
		t.Fatalf("capacity reduction error = %v, want ErrNodeUserCapacityBelowAssigned", err)
	}
	listed, err := svc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].UserCapacity != 2 {
		t.Fatalf("rejected capacity update changed node: %#v", listed)
	}
}

func TestConcurrentPartialUpdatesPreserveDifferentFields(t *testing.T) {
	firstService, _, secondService, _ := newSharedNodeServices(t)
	node := registerNode(t, firstService, RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.old.test", IMAPHostname: "imap.old.test",
		UserCapacity: 10, AcceptingAssignments: true,
	})
	smtp := "smtp.new.test"
	imap := "imap.new.test"
	start := make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		<-start
		_, err := firstService.Update(context.Background(), node.ID, UpdateNodeInput{SMTPHostname: &smtp})
		errs <- err
	}()
	go func() {
		<-start
		_, err := secondService.Update(context.Background(), node.ID, UpdateNodeInput{IMAPHostname: &imap})
		errs <- err
	}()
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	listed, err := firstService.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].SMTPHostname != smtp || listed[0].IMAPHostname != imap {
		t.Fatalf("concurrent partial updates lost a field: %#v", listed)
	}
}

func TestAssignHomeNodeUsesHealthyEnabledCapacityAndStableOrder(t *testing.T) {
	svc, database := newNodeService(t)
	disabled := registerNode(t, svc, RegisterNodeInput{ID: "node-00", SMTPHostname: "smtp-00.mail.test", IMAPHostname: "imap-00.mail.test", UserCapacity: 10})
	unhealthy := registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp-01.mail.test", IMAPHostname: "imap-01.mail.test", UserCapacity: 10, AcceptingAssignments: true})
	first := registerNode(t, svc, RegisterNodeInput{ID: "node-02", SMTPHostname: "smtp-02.mail.test", IMAPHostname: "imap-02.mail.test", UserCapacity: 1, AcceptingAssignments: true})
	second := registerNode(t, svc, RegisterNodeInput{ID: "node-03", SMTPHostname: "smtp-03.mail.test", IMAPHostname: "imap-03.mail.test", UserCapacity: 10, AcceptingAssignments: true})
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
	registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test", UserCapacity: 10, AcceptingAssignments: true})
	createUser(t, database, "user-1")

	if _, err := svc.AssignHomeNode(context.Background(), "user-1"); !errors.Is(err, ErrNoNodeAvailable) {
		t.Fatalf("AssignHomeNode error = %v, want ErrNoNodeAvailable", err)
	}
}

func TestConcurrentAssignmentsDoNotExceedUserCapacity(t *testing.T) {
	svc, database := newNodeService(t)
	first := registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp-01.mail.test", IMAPHostname: "imap-01.mail.test", UserCapacity: 1, AcceptingAssignments: true})
	second := registerNode(t, svc, RegisterNodeInput{ID: "node-02", SMTPHostname: "smtp-02.mail.test", IMAPHostname: "imap-02.mail.test", UserCapacity: 1, AcceptingAssignments: true})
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

func TestConcurrentAssignmentsAcrossStoresDoNotExceedUserCapacity(t *testing.T) {
	firstService, firstDatabase, secondService, _ := newSharedNodeServices(t)
	node := registerNode(t, firstService, RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 1, AcceptingAssignments: true,
	})
	reportHealthy(t, firstService, node)
	createUser(t, firstDatabase, "user-1")
	createUser(t, firstDatabase, "user-2")

	start := make(chan struct{})
	errs := make(chan error, 2)
	for index, svc := range []*NodeService{firstService, secondService} {
		userID := []string{"user-1", "user-2"}[index]
		go func() {
			<-start
			_, err := svc.AssignHomeNode(context.Background(), userID)
			errs <- err
		}()
	}
	close(start)
	var successes, unavailable int
	for range 2 {
		err := <-errs
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrNoNodeAvailable):
			unavailable++
		default:
			t.Fatalf("concurrent cross-store assignment error: %v", err)
		}
	}
	if successes != 1 || unavailable != 1 {
		t.Fatalf("cross-store results = %d success, %d unavailable; want 1 and 1", successes, unavailable)
	}
	listed, err := firstService.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].AssignedUsers != 1 {
		t.Fatalf("node assignments = %#v, want exactly one assigned user", listed)
	}
}

func TestNodeSecretIsReturnedOnceAndRequiredForHealth(t *testing.T) {
	svc, _ := newNodeService(t)
	node := registerNode(t, svc, RegisterNodeInput{ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test", UserCapacity: 10, AcceptingAssignments: true})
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

func TestNodeSecretDigestCanBeRotatedAndLegacyNullRecovered(t *testing.T) {
	svc, database := newNodeService(t)
	node := registerNode(t, svc, RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 10, AcceptingAssignments: true,
	})
	persisted, err := database.GetNodeSecretHash(context.Background(), node.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantDigest := sha256.Sum256([]byte(node.Secret))
	if string(persisted) != string(wantDigest[:]) || string(persisted) == node.Secret {
		t.Fatal("node secret was not persisted only as its SHA-256 digest")
	}
	if _, err := database.ResetNodeSecret(context.Background(), node.ID, nil); err != nil {
		t.Fatal(err)
	}
	rotated, err := svc.ResetSecret(context.Background(), node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Secret == "" || rotated.Secret == node.Secret {
		t.Fatalf("rotated secret = %q", rotated.Secret)
	}
	if _, err := svc.ReportHealth(context.Background(), node.ID, node.Secret, true); !errors.Is(err, ErrNodeUnauthenticated) {
		t.Fatalf("old secret health error = %v, want ErrNodeUnauthenticated", err)
	}
	if _, err := svc.ReportHealth(context.Background(), node.ID, rotated.Secret, true); err != nil {
		t.Fatalf("rotated secret health error = %v", err)
	}
}

func TestNodeHealthWrongSecretAndMissingNodeAreEquivalent(t *testing.T) {
	svc, _ := newNodeService(t)
	node := registerNode(t, svc, RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 10, AcceptingAssignments: true,
	})
	_, wrongErr := svc.ReportHealth(context.Background(), node.ID, "wrong-secret", true)
	_, missingErr := svc.ReportHealth(context.Background(), "node-missing", "wrong-secret", true)
	if wrongErr != ErrNodeUnauthenticated || missingErr != ErrNodeUnauthenticated {
		t.Fatalf("health auth errors differ: wrong=%v missing=%v", wrongErr, missingErr)
	}
}

func TestNodeHealthRejectsUnusableCredentialsBeforeUpdate(t *testing.T) {
	tests := []struct {
		name             string
		nodeID           string
		secret           string
		registerNode     bool
		mutateCredential func(*testing.T, *libsql.Store, string)
	}{
		{
			name:   "missing node",
			nodeID: "node-missing",
			secret: "mailsendbox node authentication dummy digest",
		},
		{
			name:         "null digest",
			nodeID:       "node-null",
			secret:       "mailsendbox node authentication dummy digest",
			registerNode: true,
			mutateCredential: func(t *testing.T, database *libsql.Store, nodeID string) {
				t.Helper()
				if _, err := database.ResetNodeSecret(context.Background(), nodeID, nil); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:         "invalid-length digest",
			nodeID:       "node-invalid",
			secret:       "mailsendbox node authentication dummy digest",
			registerNode: true,
			mutateCredential: func(t *testing.T, database *libsql.Store, nodeID string) {
				t.Helper()
				if _, err := database.ResetNodeSecret(context.Background(), nodeID, []byte{1}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:         "wrong secret",
			nodeID:       "node-valid",
			secret:       "wrong-secret",
			registerNode: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, database := newNodeService(t)
			nodes := &countingNodeStore{Store: database}
			svc, err := NewNodeService(nodes, clock.Fixed{Value: time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)})
			if err != nil {
				t.Fatal(err)
			}
			if test.registerNode {
				registerNode(t, svc, RegisterNodeInput{
					ID: test.nodeID, SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
					UserCapacity: 10, AcceptingAssignments: true,
				})
			}
			if test.mutateCredential != nil {
				test.mutateCredential(t, database, test.nodeID)
			}

			updated, err := svc.ReportHealth(context.Background(), test.nodeID, test.secret, true)
			if err != ErrNodeUnauthenticated {
				t.Fatalf("ReportHealth error = %v, want ErrNodeUnauthenticated", err)
			}
			if updated != (domain.Node{}) {
				t.Fatalf("ReportHealth node = %#v, want zero value", updated)
			}
			if nodes.healthUpdates != 0 {
				t.Fatalf("SetNodeHealth calls = %d, want 0", nodes.healthUpdates)
			}
			if test.registerNode {
				persisted, err := database.GetNode(context.Background(), test.nodeID)
				if err != nil {
					t.Fatal(err)
				}
				if persisted.Healthy {
					t.Fatal("rejected health report marked node healthy")
				}
			}
		})
	}
}

type countingNodeStore struct {
	*libsql.Store
	healthUpdates int
}

func (s *countingNodeStore) SetNodeHealth(ctx context.Context, id string, digest []byte, healthy bool) (domain.Node, error) {
	s.healthUpdates++
	return s.Store.SetNodeHealth(ctx, id, digest, healthy)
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

func newSharedNodeServices(t *testing.T) (*NodeService, *libsql.Store, *NodeService, *libsql.Store) {
	t.Helper()
	databaseURL := "file:" + filepath.Join(t.TempDir(), "shared-nodes.db")
	firstDatabase, err := libsql.Open(context.Background(), databaseURL, "")
	if err != nil {
		t.Fatal(err)
	}
	secondDatabase, err := libsql.Open(context.Background(), databaseURL, "")
	if err != nil {
		firstDatabase.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := firstDatabase.Close(); err != nil {
			t.Error(err)
		}
		if err := secondDatabase.Close(); err != nil {
			t.Error(err)
		}
	})
	timeSource := clock.Fixed{Value: time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)}
	firstService, err := NewNodeService(firstDatabase, timeSource)
	if err != nil {
		t.Fatal(err)
	}
	secondService, err := NewNodeService(secondDatabase, timeSource)
	if err != nil {
		t.Fatal(err)
	}
	return firstService, firstDatabase, secondService, secondDatabase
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

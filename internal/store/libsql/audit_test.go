package libsql

import (
	"context"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

func TestInsertAndListAuditEventsNewestFirst(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleAdmin)
	createdAt := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()

	for index, action := range []string{"login", "totp_enabled", "code_generated"} {
		if err := db.InsertAuditEvent(ctx, domain.AuditEvent{
			ID:          "event-" + string(rune('0'+index+1)),
			ActorUserID: user.ID,
			Action:      action,
			SubjectType: "user",
			SubjectID:   user.ID,
			Metadata:    map[string]string{"detail": action},
			CreatedAt:   createdAt.Add(time.Duration(index) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	events, total, err := db.ListAuditEvents(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	if events[0].Action != "code_generated" || events[2].Action != "login" {
		t.Fatalf("event order = %v, want newest first", actionsOf(events))
	}
	if events[0].Metadata["detail"] != "code_generated" || events[0].ActorUserID != user.ID {
		t.Fatalf("event = %#v", events[0])
	}
}

func TestListAuditEventsPaginates(t *testing.T) {
	db := openTestStore(t)
	createdAt := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	for index := 1; index <= 3; index++ {
		if err := db.InsertAuditEvent(context.Background(), domain.AuditEvent{
			ID: "event-" + string(rune('0'+index)), Action: "login",
			SubjectType: "user", SubjectID: "user-1",
			CreatedAt: createdAt.Add(time.Duration(index) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	page, total, err := db.ListAuditEvents(context.Background(), 2, 0)
	if err != nil || len(page) != 2 || page[0].ID != "event-3" || page[1].ID != "event-2" {
		t.Fatalf("first page = %v, %v", page, err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	page, _, err = db.ListAuditEvents(context.Background(), 2, 2)
	if err != nil || len(page) != 1 || page[0].ID != "event-1" {
		t.Fatalf("second page = %v, %v", page, err)
	}
}

func TestPruneAuditEventsRemovesOnlyOldEvents(t *testing.T) {
	db := openTestStore(t)
	old := time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)
	recent := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	for _, fixture := range []struct {
		id string
		at time.Time
	}{
		{id: "old-1", at: old},
		{id: "old-2", at: old.Add(time.Minute)},
		{id: "recent-1", at: recent},
	} {
		if err := db.InsertAuditEvent(context.Background(), domain.AuditEvent{
			ID: fixture.id, Action: "login", SubjectType: "user", SubjectID: "user-1", CreatedAt: fixture.at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := db.PruneAuditEvents(context.Background(), recent.Add(-24*time.Hour))
	if err != nil || pruned != 2 {
		t.Fatalf("pruned = %d, %v, want 2", pruned, err)
	}
	events, _, err := db.ListAuditEvents(context.Background(), 10, 0)
	if err != nil || len(events) != 1 || events[0].ID != "recent-1" {
		t.Fatalf("remaining events = %v, %v", events, err)
	}
}

func actionsOf(events []domain.AuditEvent) []string {
	result := make([]string, len(events))
	for index, event := range events {
		result[index] = event.Action
	}
	return result
}

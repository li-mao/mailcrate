package libsql

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

func TestMigrationCreatesTOTPSchema(t *testing.T) {
	db := openTestStore(t)
	var found string
	err := db.db.QueryRowContext(context.Background(), `
		SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'user_totp'
	`).Scan(&found)
	if err != nil {
		t.Fatalf("user_totp table: %v", err)
	}
}

func TestSetGetDeleteTOTPSecret(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	createdAt := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()

	if err := db.SetTOTPSecret(ctx, user.ID, "SECRET-ONE", false, createdAt); err != nil {
		t.Fatal(err)
	}
	secret, confirmed, err := db.GetTOTPSecret(ctx, user.ID)
	if err != nil || secret != "SECRET-ONE" || confirmed {
		t.Fatalf("GetTOTPSecret = %q %t %v, want SECRET-ONE false nil", secret, confirmed, err)
	}

	if err := db.SetTOTPSecret(ctx, user.ID, "SECRET-TWO", true, createdAt); err != nil {
		t.Fatal(err)
	}
	secret, confirmed, err = db.GetTOTPSecret(ctx, user.ID)
	if err != nil || secret != "SECRET-TWO" || !confirmed {
		t.Fatalf("GetTOTPSecret after confirm = %q %t %v", secret, confirmed, err)
	}

	if err := db.DeleteTOTPSecret(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.GetTOTPSecret(ctx, user.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTOTPSecret after delete = %v, want ErrNotFound", err)
	}
}

func TestGetTOTPSecretReturnsNotFoundForUnknownUser(t *testing.T) {
	db := openTestStore(t)
	if _, _, err := db.GetTOTPSecret(context.Background(), "missing-user"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTOTPSecret = %v, want ErrNotFound", err)
	}
}

package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
	"github.com/limao/mailsendbox/internal/store"
	"github.com/limao/mailsendbox/internal/store/libsql"
)

func TestAdminUsersReturnsSafeMetadataAndForbidsNormalUsers(t *testing.T) {
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "admin-users-api.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	addBatchAPIUser(t, database, "admin-1", domain.RoleAdmin, "admin-password")
	addBatchAPIUser(t, database, "user-1", domain.RoleUser, "user-password")
	now := time.Date(2026, time.July, 30, 0, 0, 0, 0, time.UTC)
	secretPassword := "SENSITIVE_MAILBOX_PASSWORD"
	if err := database.WithTx(context.Background(), func(tx store.Tx) error {
		if err := tx.InsertBatch(context.Background(), domain.Batch{
			ID: "batch-1", UserID: "user-1", Kind: domain.BatchFormal,
			CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour),
		}); err != nil {
			return err
		}
		for index, address := range []string{"sensitive-one@mail.test", "sensitive-two@mail.test"} {
			if err := tx.InsertMailbox(context.Background(), domain.Mailbox{
				ID: fmt.Sprintf("mailbox-%d", index+1), BatchID: "batch-1", LocalPart: fmt.Sprintf("sensitive-%d", index+1),
				Address: address, PasswordHash: "SENSITIVE_MAILBOX_HASH", PasswordPlaintext: &secretPassword, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		for index := 0; index < 4; index++ {
			codeID := fmt.Sprintf("unit-code-%d", index+1)
			redeemedBy := "user-1"
			redeemedAt := now
			if err := tx.InsertActivationCode(context.Background(), domain.ActivationCode{
				ID: codeID, CodeHash: []byte{byte(index + 1)}, Kind: domain.ActivationCodeUnit, CreatedAt: now,
				RedeemedByUserID: &redeemedBy, RedeemedAt: &redeemedAt,
			}); err != nil {
				return err
			}
			redemption := domain.UnitRedemption{
				CodeID: codeID, UserID: "user-1", BatchID: "batch-1", RedeemedAt: now,
			}
			if index == 0 {
				redemption.Purpose = domain.UnitPurposeMailbox
				if err := tx.InsertMailboxUnitRedemption(context.Background(), redemption); err != nil {
					return err
				}
				continue
			}
			redemption.Purpose = domain.UnitPurposeSending
			targetDate := "2026-07-30"
			if index == 3 {
				targetDate = "2026-07-31"
			}
			redemption.TargetDate = &targetDate
			if err := tx.InsertSendingRedemption(context.Background(), redemption); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	admins, err := service.NewAdminService(database)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(auth, nil, nil, nil, admins, sessions, Config{
		AppEnv: "production", PublicOrigin: testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy", SecureCookies: true,
	})

	userSession := batchAPILogin(t, router, "user-1", "user-password")
	userResponse := authenticatedGet(router, userSession, "/api/v1/admin/users")
	if userResponse.Code != http.StatusForbidden {
		t.Fatalf("user status = %d, want 403; body = %s", userResponse.Code, userResponse.Body.String())
	}

	adminSession := batchAPILogin(t, router, "admin-1", "admin-password")
	adminResponse := authenticatedGet(router, adminSession, "/api/v1/admin/users")
	if adminResponse.Code != http.StatusOK {
		t.Fatalf("admin status = %d, want 200; body = %s", adminResponse.Code, adminResponse.Body.String())
	}
	for _, forbidden := range []string{
		"password", "hash", "mailboxes", "address", "code_hash", "subject", "body", "raw",
		secretPassword, "SENSITIVE_MAILBOX_HASH", "sensitive-one@mail.test", "sensitive-two@mail.test",
	} {
		if strings.Contains(strings.ToLower(adminResponse.Body.String()), strings.ToLower(forbidden)) {
			t.Fatalf("response exposes forbidden field %q: %s", forbidden, adminResponse.Body.String())
		}
	}
	for _, required := range []string{
		`"id":"admin-1"`, `"username":"user-1"`, `"mailbox_count":2`,
		`"mailbox_units":1`, `"max_mailbox_units":99`, `"sending_days":2`, `"sending_layers":3`,
	} {
		if !strings.Contains(adminResponse.Body.String(), required) {
			t.Fatalf("response missing %s: %s", required, adminResponse.Body.String())
		}
	}
}

func authenticatedGet(router http.Handler, session *http.Cookie, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.AddCookie(session)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

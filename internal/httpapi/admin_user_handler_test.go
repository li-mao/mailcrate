package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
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
	for _, forbidden := range []string{"password", "hash", "mailboxes", "address", "code_hash", "subject", "body", "raw"} {
		if strings.Contains(strings.ToLower(adminResponse.Body.String()), forbidden) {
			t.Fatalf("response exposes forbidden field %q: %s", forbidden, adminResponse.Body.String())
		}
	}
	if strings.Contains(adminResponse.Body.String(), "home_node_id") {
		t.Fatalf("response exposes removed node state: %s", adminResponse.Body.String())
	}
	for _, required := range []string{`"id":"admin-1"`, `"username":"user-1"`, `"batch"`} {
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

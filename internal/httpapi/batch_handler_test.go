package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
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
	_ "modernc.org/sqlite"
)

func TestBatchAPIRequiresAuthenticationAndRejectsAdministrators(t *testing.T) {
	userHarness := newBatchAPIHarness(t, domain.RoleUser)
	response := httptest.NewRecorder()
	userHarness.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/batch", nil))
	if response.Code != http.StatusUnauthorized || decodeAPIError(t, response).Code != "unauthenticated" {
		t.Fatalf("anonymous batch response = %d %s", response.Code, response.Body.String())
	}

	adminHarness := newBatchAPIHarness(t, domain.RoleAdmin)
	adminSession := batchAPILogin(t, adminHarness.router, "user-1", "correct password")
	response = batchAPIRequest(t, adminHarness.router, adminSession, http.MethodGet, "/api/v1/batch", "")
	if response.Code != http.StatusForbidden || decodeAPIError(t, response).Code != "forbidden" {
		t.Fatalf("administrator batch response = %d %s", response.Code, response.Body.String())
	}
	admin, err := adminHarness.database.GetUserByID(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if admin.HomeNodeID != "" {
		t.Fatalf("batch API assigned administrator to %q", admin.HomeNodeID)
	}
}

func TestBatchAPIInitialGETReturnsCredentialsAndRefreshDoesNot(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	session := batchAPILogin(t, harness.router, "user-1", "correct password")

	firstResponse := batchAPIRequest(t, harness.router, session, http.MethodGet, "/api/v1/batch", "")
	if firstResponse.Code != http.StatusOK {
		t.Fatalf("initial batch status = %d; body = %s", firstResponse.Code, firstResponse.Body.String())
	}
	var first struct {
		Batch       service.BatchView           `json:"batch"`
		Credentials []service.OneTimeCredential `json:"credentials"`
	}
	if err := json.Unmarshal(firstResponse.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Batch.Kind != domain.BatchTrial || len(first.Batch.Mailboxes) != 2 || len(first.Credentials) != 2 {
		t.Fatalf("initial batch response = %#v", first)
	}
	if strings.Contains(strings.ToLower(firstResponse.Body.String()), "password_hash") {
		t.Fatalf("initial response leaked a password hash: %s", firstResponse.Body.String())
	}

	refreshResponse := batchAPIRequest(t, harness.router, session, http.MethodGet, "/api/v1/batch", "")
	if refreshResponse.Code != http.StatusOK {
		t.Fatalf("refresh status = %d; body = %s", refreshResponse.Code, refreshResponse.Body.String())
	}
	var refresh struct {
		Batch       service.BatchView           `json:"batch"`
		Credentials []service.OneTimeCredential `json:"credentials"`
	}
	if err := json.Unmarshal(refreshResponse.Body.Bytes(), &refresh); err != nil {
		t.Fatal(err)
	}
	if refresh.Batch.ID != first.Batch.ID || len(refresh.Credentials) != 0 {
		t.Fatalf("refresh response = %#v, want unchanged batch and no credentials", refresh)
	}
	if strings.Contains(strings.ToLower(refreshResponse.Body.String()), "password") {
		t.Fatalf("refresh response exposed a password field: %s", refreshResponse.Body.String())
	}
}

func TestMailboxPasswordResetAPIOnlyRotatesOwnedLiveMailbox(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	ownerSession := batchAPILogin(t, harness.router, "user-1", "correct password")
	batchResponse := batchAPIRequest(t, harness.router, ownerSession, http.MethodGet, "/api/v1/batch", "")
	var batch struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(batchResponse.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	mailbox := batch.Batch.Mailboxes[0]

	resetResponse := batchAPIRequest(t, harness.router, ownerSession, http.MethodPost, "/api/v1/mailboxes/"+mailbox.ID+"/password-reset", "")
	if resetResponse.Code != http.StatusOK {
		t.Fatalf("reset status = %d; body = %s", resetResponse.Code, resetResponse.Body.String())
	}
	var reset struct {
		Credential service.OneTimeCredential `json:"credential"`
	}
	if err := json.Unmarshal(resetResponse.Body.Bytes(), &reset); err != nil {
		t.Fatal(err)
	}
	if reset.Credential.MailboxID != mailbox.ID || reset.Credential.Address != mailbox.Address || reset.Credential.Password == "" {
		t.Fatalf("reset credential = %#v, mailbox = %#v", reset.Credential, mailbox)
	}

	addBatchAPIUser(t, harness.database, "user-2", domain.RoleUser, "other password")
	otherSession := batchAPILogin(t, harness.router, "user-2", "other password")
	denied := batchAPIRequest(t, harness.router, otherSession, http.MethodPost, "/api/v1/mailboxes/"+mailbox.ID+"/password-reset", "")
	if denied.Code != http.StatusNotFound || decodeAPIError(t, denied).Code != "mailbox_not_found" {
		t.Fatalf("cross-user reset response = %d %s", denied.Code, denied.Body.String())
	}
	missing := batchAPIRequest(t, harness.router, ownerSession, http.MethodPost, "/api/v1/mailboxes/missing/password-reset", "")
	if missing.Code != http.StatusNotFound || decodeAPIError(t, missing).Code != "mailbox_not_found" {
		t.Fatalf("missing reset response = %d %s", missing.Code, missing.Body.String())
	}
}

func TestBatchRoutesEnforceMethodAndEmptyResetBody(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	session := batchAPILogin(t, harness.router, "user-1", "correct password")
	batchResponse := batchAPIRequest(t, harness.router, session, http.MethodGet, "/api/v1/batch", "")
	var batch struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(batchResponse.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	mailboxID := batch.Batch.Mailboxes[0].ID

	wrongBatchMethod := batchAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/batch", "")
	if wrongBatchMethod.Code != http.StatusMethodNotAllowed || wrongBatchMethod.Header().Get("Allow") != "GET" {
		t.Fatalf("batch method response = %d Allow %q", wrongBatchMethod.Code, wrongBatchMethod.Header().Get("Allow"))
	}
	wrongResetMethod := batchAPIRequest(t, harness.router, session, http.MethodGet, "/api/v1/mailboxes/"+mailboxID+"/password-reset", "")
	if wrongResetMethod.Code != http.StatusMethodNotAllowed || wrongResetMethod.Header().Get("Allow") != "POST" {
		t.Fatalf("reset method response = %d Allow %q", wrongResetMethod.Code, wrongResetMethod.Header().Get("Allow"))
	}
	nonempty := batchAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/mailboxes/"+mailboxID+"/password-reset", `{}`)
	if nonempty.Code != http.StatusBadRequest || decodeAPIError(t, nonempty).Code != "request_invalid" {
		t.Fatalf("nonempty reset response = %d %s", nonempty.Code, nonempty.Body.String())
	}
}

type batchAPIHarness struct {
	router   http.Handler
	database *libsql.Store
}

func newBatchAPIHarness(t *testing.T, role domain.Role) batchAPIHarness {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "batch-api.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	timeSource := clock.Fixed{Value: time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)}
	nodes, err := service.NewNodeService(database, timeSource)
	if err != nil {
		t.Fatal(err)
	}
	node, err := nodes.Register(context.Background(), service.RegisterNodeInput{
		ID: "node-01", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		UserCapacity: 10, AcceptingAssignments: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nodes.ReportHealth(context.Background(), node.ID, node.Secret, true); err != nil {
		t.Fatal(err)
	}
	addBatchAPIUser(t, database, "user-1", role, "correct password")
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, timeSource, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	batches, err := service.NewBatchService(database, nodes, timeSource, "mail.test")
	if err != nil {
		t.Fatal(err)
	}
	return batchAPIHarness{
		router: NewRouter(auth, nodes, batches, sessions, Config{
			AppEnv: "production", PublicOrigin: testOrigin,
			SessionSecret: "test-session-secret-with-enough-entropy", MaxBodyBytes: 4096,
			SecureCookies: true,
		}),
		database: database,
	}
}

func addBatchAPIUser(t *testing.T, database *libsql.Store, id string, role domain.Role, password string) {
	t.Helper()
	passwordHash, err := domain.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	_, created, err := database.CreateUserIfAbsent(context.Background(), domain.User{
		ID: id, Username: id, PasswordHash: passwordHash, Role: role,
		CreatedAt: time.Date(2026, time.July, 25, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || !created {
		t.Fatalf("create HTTP batch user %q = %t, %v", id, created, err)
	}
}

func batchAPILogin(t *testing.T, router http.Handler, username, password string) *http.Cookie {
	t.Helper()
	response := performLogin(t, router, username, password)
	if response.Code != http.StatusNoContent {
		t.Fatalf("login status = %d; body = %s", response.Code, response.Body.String())
	}
	return cookieNamed(t, response.Result().Cookies(), SessionCookieName)
}

func batchAPIRequest(t *testing.T, router http.Handler, session *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	requestBody := bytes.NewBufferString(body)
	request := httptest.NewRequest(method, path, requestBody)
	request.Header.Set("Origin", testOrigin)
	request.AddCookie(session)
	if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
		csrf := issueCSRFCookie(t, router)
		request.Header.Set(CSRFHeaderName, csrf.Value)
		request.AddCookie(csrf)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

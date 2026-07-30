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
}

func TestBatchAPIGetWithoutBatchIsReadOnlyWithoutOriginOrCSRF(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	session := batchAPILogin(t, harness.router, "user-1", "correct password")
	request := httptest.NewRequest(http.MethodGet, "/api/v1/batch", nil)
	request.AddCookie(session)
	response := httptest.NewRecorder()
	harness.router.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || decodeAPIError(t, response).Code != "batch_not_found" {
		t.Fatalf("missing batch GET = %d %s, want 404 batch_not_found", response.Code, response.Body.String())
	}
}

func TestBatchAPIPostRequiresOriginAndCSRFBeforeCreating(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	session := batchAPILogin(t, harness.router, "user-1", "correct password")
	tests := []struct {
		name      string
		setOrigin bool
		wantCode  string
	}{
		{name: "missing origin", wantCode: "origin_forbidden"},
		{name: "missing CSRF", setOrigin: true, wantCode: "csrf_invalid"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/batch", nil)
			request.AddCookie(session)
			if test.setOrigin {
				request.Header.Set("Origin", testOrigin)
			}
			response := httptest.NewRecorder()
			harness.router.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden || decodeAPIError(t, response).Code != test.wantCode {
				t.Fatalf("unprotected POST = %d %s, want 403 %s", response.Code, response.Body.String(), test.wantCode)
			}
		})
	}
}

func TestBatchAPIPostCreatesOnceAndGetOnlyReadsCurrentBatch(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	session := batchAPILogin(t, harness.router, "user-1", "correct password")

	firstResponse := batchAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/batch", "")
	if firstResponse.Code != http.StatusOK {
		t.Fatalf("initial batch POST status = %d; body = %s", firstResponse.Code, firstResponse.Body.String())
	}
	var first struct {
		Batch       service.BatchView           `json:"batch"`
		Credentials []service.MailboxCredential `json:"credentials"`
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
	for _, mailbox := range first.Batch.Mailboxes {
		credential := credentialForMailbox(t, first.Credentials, mailbox.ID)
		if mailboxPassword(t, mailbox) == nil || *mailboxPassword(t, mailbox) != credential.Password {
			t.Fatalf("initial mailbox %q password = %#v, want creation credential", mailbox.ID, mailboxPassword(t, mailbox))
		}
	}

	repeatResponse := batchAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/batch", "")
	if repeatResponse.Code != http.StatusOK {
		t.Fatalf("repeat POST status = %d; body = %s", repeatResponse.Code, repeatResponse.Body.String())
	}
	var repeat struct {
		Batch       service.BatchView           `json:"batch"`
		Credentials []service.MailboxCredential `json:"credentials"`
	}
	if err := json.Unmarshal(repeatResponse.Body.Bytes(), &repeat); err != nil {
		t.Fatal(err)
	}
	if repeat.Batch.ID != first.Batch.ID || len(repeat.Credentials) != 0 {
		t.Fatalf("repeat POST = %#v, want unchanged batch and no credentials", repeat)
	}
	for _, mailbox := range first.Batch.Mailboxes {
		repeatedMailbox := mailboxViewForID(t, repeat.Batch.Mailboxes, mailbox.ID)
		if mailboxPassword(t, mailbox) == nil || mailboxPassword(t, repeatedMailbox) == nil || *mailboxPassword(t, repeatedMailbox) != *mailboxPassword(t, mailbox) {
			t.Fatalf("repeat mailbox %q password = %#v, want %#v", mailbox.ID, mailboxPassword(t, repeatedMailbox), mailboxPassword(t, mailbox))
		}
	}

	refreshResponse := httptest.NewRecorder()
	get := httptest.NewRequest(http.MethodGet, "/api/v1/batch", nil)
	get.AddCookie(session)
	harness.router.ServeHTTP(refreshResponse, get)
	if refreshResponse.Code != http.StatusOK {
		t.Fatalf("current GET status = %d; body = %s", refreshResponse.Code, refreshResponse.Body.String())
	}
	var refresh struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(refreshResponse.Body.Bytes(), &refresh); err != nil {
		t.Fatal(err)
	}
	if refresh.Batch.ID != first.Batch.ID {
		t.Fatalf("current GET = %#v, want batch %q", refresh, first.Batch.ID)
	}
	for _, mailbox := range first.Batch.Mailboxes {
		refreshedMailbox := mailboxViewForID(t, refresh.Batch.Mailboxes, mailbox.ID)
		if mailboxPassword(t, mailbox) == nil || mailboxPassword(t, refreshedMailbox) == nil || *mailboxPassword(t, refreshedMailbox) != *mailboxPassword(t, mailbox) {
			t.Fatalf("GET mailbox %q password = %#v, want %#v", mailbox.ID, mailboxPassword(t, refreshedMailbox), mailboxPassword(t, mailbox))
		}
	}
	for _, forbidden := range []string{"password_hash", "credentials"} {
		if strings.Contains(strings.ToLower(refreshResponse.Body.String()), forbidden) {
			t.Fatalf("current GET exposed %q: %s", forbidden, refreshResponse.Body.String())
		}
	}
}

func TestMailboxPasswordResetAPIOnlyRotatesOwnedLiveMailbox(t *testing.T) {
	harness := newBatchAPIHarness(t, domain.RoleUser)
	ownerSession := batchAPILogin(t, harness.router, "user-1", "correct password")
	batchResponse := batchAPIRequest(t, harness.router, ownerSession, http.MethodPost, "/api/v1/batch", "")
	if batchResponse.Code != http.StatusOK {
		t.Fatalf("batch creation status = %d; body = %s", batchResponse.Code, batchResponse.Body.String())
	}
	var batch struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(batchResponse.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Batch.Mailboxes) != 2 {
		t.Fatalf("created batch mailboxes = %#v, want 2", batch.Batch.Mailboxes)
	}
	mailbox := batch.Batch.Mailboxes[0]

	resetResponse := batchAPIRequest(t, harness.router, ownerSession, http.MethodPost, "/api/v1/mailboxes/"+mailbox.ID+"/password-reset", "")
	if resetResponse.Code != http.StatusOK {
		t.Fatalf("reset status = %d; body = %s", resetResponse.Code, resetResponse.Body.String())
	}
	var reset struct {
		Credential service.MailboxCredential `json:"credential"`
	}
	if err := json.Unmarshal(resetResponse.Body.Bytes(), &reset); err != nil {
		t.Fatal(err)
	}
	if reset.Credential.MailboxID != mailbox.ID || reset.Credential.Address != mailbox.Address || reset.Credential.Password == "" {
		t.Fatalf("reset credential = %#v, mailbox = %#v", reset.Credential, mailbox)
	}
	if mailboxPassword(t, mailbox) == nil || reset.Credential.Password == *mailboxPassword(t, mailbox) {
		t.Fatalf("reset credential did not rotate initial password: mailbox=%#v reset=%#v", mailbox, reset.Credential)
	}
	refresh := batchAPIRequest(t, harness.router, ownerSession, http.MethodGet, "/api/v1/batch", "")
	if refresh.Code != http.StatusOK {
		t.Fatalf("post-reset GET status = %d; body = %s", refresh.Code, refresh.Body.String())
	}
	var refreshed struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(refresh.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	refreshedMailbox := mailboxViewForID(t, refreshed.Batch.Mailboxes, mailbox.ID)
	if mailboxPassword(t, refreshedMailbox) == nil || *mailboxPassword(t, refreshedMailbox) != reset.Credential.Password {
		t.Fatalf("post-reset mailbox password = %#v, want %q", mailboxPassword(t, refreshedMailbox), reset.Credential.Password)
	}

	addBatchAPIUser(t, harness.database, "user-2", domain.RoleUser, "other password")
	otherSession := batchAPILogin(t, harness.router, "user-2", "other password")
	otherCurrent := batchAPIRequest(t, harness.router, otherSession, http.MethodGet, "/api/v1/batch", "")
	if otherCurrent.Code != http.StatusNotFound || strings.Contains(otherCurrent.Body.String(), reset.Credential.Password) {
		t.Fatalf("cross-user current response = %d %s", otherCurrent.Code, otherCurrent.Body.String())
	}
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
	batchResponse := batchAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/batch", "")
	if batchResponse.Code != http.StatusOK {
		t.Fatalf("batch creation status = %d; body = %s", batchResponse.Code, batchResponse.Body.String())
	}
	var batch struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(batchResponse.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Batch.Mailboxes) != 2 {
		t.Fatalf("created batch mailboxes = %#v, want 2", batch.Batch.Mailboxes)
	}
	mailboxID := batch.Batch.Mailboxes[0].ID

	wrongBatchMethod := batchAPIRequest(t, harness.router, session, http.MethodPatch, "/api/v1/batch", "")
	if wrongBatchMethod.Code != http.StatusMethodNotAllowed || wrongBatchMethod.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("batch method response = %d Allow %q", wrongBatchMethod.Code, wrongBatchMethod.Header().Get("Allow"))
	}
	nonemptyBatch := batchAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/batch", `{}`)
	if nonemptyBatch.Code != http.StatusBadRequest || decodeAPIError(t, nonemptyBatch).Code != "request_invalid" {
		t.Fatalf("nonempty batch POST = %d %s", nonemptyBatch.Code, nonemptyBatch.Body.String())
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

func mailboxViewForID(t *testing.T, mailboxes []service.MailboxView, mailboxID string) service.MailboxView {
	t.Helper()
	for _, mailbox := range mailboxes {
		if mailbox.ID == mailboxID {
			return mailbox
		}
	}
	t.Fatalf("mailbox view %q not found in %#v", mailboxID, mailboxes)
	return service.MailboxView{}
}

func mailboxPassword(t *testing.T, mailbox service.MailboxView) *string {
	t.Helper()
	encoded, err := json.Marshal(mailbox)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Password *string `json:"password"`
	}
	if err := json.Unmarshal(encoded, &view); err != nil {
		t.Fatal(err)
	}
	return view.Password
}

func credentialForMailbox(t *testing.T, credentials []service.MailboxCredential, mailboxID string) service.MailboxCredential {
	t.Helper()
	for _, credential := range credentials {
		if credential.MailboxID == mailboxID {
			return credential
		}
	}
	t.Fatalf("credential for mailbox %q not found in %#v", mailboxID, credentials)
	return service.MailboxCredential{}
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
	addBatchAPIUser(t, database, "user-1", role, "correct password")
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, timeSource, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	batches, err := service.NewBatchService(database, timeSource, "mail.test", service.ProtocolConfig{
		SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return batchAPIHarness{
		router: NewRouter(auth, batches, nil, nil, nil, sessions, Config{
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

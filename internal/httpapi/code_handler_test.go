package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
	"github.com/limao/mailcrate/internal/store/libsql"
	_ "modernc.org/sqlite"
)

var testQuotaPolicy = domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 2}

func TestAdminActivationCodeGenerationReturnsOneTimePlaintextAndEnforcesRole(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	response := codeAPIJSONRequest(t, harness.router, adminSession, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":2}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("generation status = %d, want 201; body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Codes) != 2 || body.Codes[0].ID == "" || body.Codes[0].Code == "" || body.Codes[0].Code == body.Codes[1].Code {
		t.Fatalf("generated codes = %#v", body.Codes)
	}

	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")
	forbidden := codeAPIJSONRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":1}`)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("normal-user generation status = %d, want 403; body = %s", forbidden.Code, forbidden.Body.String())
	}
	unauthenticated := codeAPIJSONRequest(t, harness.router, nil, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":1}`)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated generation status = %d, want 401; body = %s", unauthenticated.Code, unauthenticated.Body.String())
	}
}

func TestFormalUpgradeHTTPReplacesTrialWithoutCode(t *testing.T) {
	harness := newCodeAPIHarness(t)
	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")
	response := codeAPIJSONRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-upgrade", "")
	if response.Code != http.StatusOK {
		t.Fatalf("upgrade status = %d, want 200; body = %s", response.Code, response.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	var batch service.BatchView
	if err := json.Unmarshal(raw["batch"], &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Kind != domain.BatchFormal || len(batch.Mailboxes) != 5 {
		t.Fatalf("upgrade batch = %#v", batch)
	}
}

func TestFormalUpgradeHTTPRejectsSecondUpgradeAndForbidsAdmin(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	forbidden := codeAPIJSONRequest(t, harness.router, adminSession, http.MethodPost, "/api/v1/formal-upgrade", "")
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("admin upgrade status = %d, want 403; body = %s", forbidden.Code, forbidden.Body.String())
	}
	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")
	first := codeAPIJSONRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-upgrade", "")
	if first.Code != http.StatusOK {
		t.Fatalf("first upgrade status = %d; body = %s", first.Code, first.Body.String())
	}
	second := codeAPIJSONRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-upgrade", "")
	if second.Code != http.StatusConflict {
		t.Fatalf("second upgrade status = %d, want 409; body = %s", second.Code, second.Body.String())
	}
}

func TestActivationCodeRoutesEnforceJSONMethodAndEmptyBodyBoundaries(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")

	tests := []struct {
		name        string
		session     *http.Cookie
		method      string
		path        string
		body        string
		contentType bool
		wantStatus  int
	}{
		{name: "generation empty body", session: adminSession, method: http.MethodPost, path: "/api/v1/admin/activation-codes", contentType: true, wantStatus: http.StatusBadRequest},
		{name: "generation missing content type", session: adminSession, method: http.MethodPost, path: "/api/v1/admin/activation-codes", body: `{"count":1}`, wantStatus: http.StatusUnsupportedMediaType},
		{name: "generation invalid count", session: adminSession, method: http.MethodPost, path: "/api/v1/admin/activation-codes", body: `{"count":0}`, contentType: true, wantStatus: http.StatusBadRequest},
		{name: "generation unknown field", session: adminSession, method: http.MethodPost, path: "/api/v1/admin/activation-codes", body: `{"count":1,"extra":true}`, contentType: true, wantStatus: http.StatusBadRequest},
		{name: "generation method", session: adminSession, method: http.MethodGet, path: "/api/v1/admin/activation-codes", contentType: true, wantStatus: http.StatusMethodNotAllowed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := codeAPIRawRequest(t, harness.router, test.session, test.method, test.path, test.body, test.contentType, true, true)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.wantStatus, response.Body.String())
			}
		})
	}
}

func TestAdminCanDisableActivationCodeWhileNormalUserCannot(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")
	first := generateCodeRecordThroughAPI(t, harness.router, adminSession)
	second := generateCodeRecordThroughAPI(t, harness.router, adminSession)

	forbidden := codeAPIEmptyRequest(t, harness.router, userSession, http.MethodDelete, "/api/v1/admin/activation-codes/"+first.ID)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("normal-user disable status = %d, want 403; body = %s", forbidden.Code, forbidden.Body.String())
	}
	disabled := codeAPIEmptyRequest(t, harness.router, adminSession, http.MethodDelete, "/api/v1/admin/activation-codes/"+second.ID)
	if disabled.Code != http.StatusNoContent {
		t.Fatalf("admin disable status = %d, want 204; body = %s", disabled.Code, disabled.Body.String())
	}
	if response := codeAPIEmptyRequest(t, harness.router, adminSession, http.MethodDelete, "/api/v1/admin/activation-codes/"+first.ID); response.Code != http.StatusNoContent {
		t.Fatalf("code disabled after unauthorized attempt = %d, want 204; body = %s", response.Code, response.Body.String())
	}
}

func TestActivationCodeDisableFailuresAreUniformAndDoNotChangeAnotherCode(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	active := generateCodeRecordThroughAPI(t, harness.router, adminSession)
	alreadyDisabled := generateCodeRecordThroughAPI(t, harness.router, adminSession)
	if response := codeAPIEmptyRequest(t, harness.router, adminSession, http.MethodDelete, "/api/v1/admin/activation-codes/"+alreadyDisabled.ID); response.Code != http.StatusNoContent {
		t.Fatalf("disable setup status = %d; body = %s", response.Code, response.Body.String())
	}

	var want apiErrorBody
	for index, codeID := range []string{"missing-code", alreadyDisabled.ID} {
		response := codeAPIEmptyRequest(t, harness.router, adminSession, http.MethodDelete, "/api/v1/admin/activation-codes/"+codeID)
		if response.Code != http.StatusConflict {
			t.Fatalf("disable failure %q status = %d, want 409; body = %s", codeID, response.Code, response.Body.String())
		}
		got := decodeAPIError(t, response)
		if index == 0 {
			want = got
		}
		if got.Code != "activation_code_not_disableable" || got.Code != want.Code || got.Message != want.Message {
			t.Fatalf("enumerating disable error for %q = %#v, want %#v", codeID, got, want)
		}
	}
	if response := codeAPIEmptyRequest(t, harness.router, adminSession, http.MethodDelete, "/api/v1/admin/activation-codes/"+active.ID); response.Code != http.StatusNoContent {
		t.Fatalf("unrelated code changed by failed disable: status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestActivationCodeDisableEnforcesMethodEmptyBodyOriginAndCSRF(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	code := generateCodeRecordThroughAPI(t, harness.router, adminSession)
	path := "/api/v1/admin/activation-codes/" + code.ID

	if response := codeAPIRawRequest(t, harness.router, adminSession, http.MethodGet, path, "", false, true, true); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("disable GET status = %d, want 405; body = %s", response.Code, response.Body.String())
	}
	if response := codeAPIRawRequest(t, harness.router, adminSession, http.MethodDelete, path, `{}`, true, true, true); response.Code != http.StatusBadRequest {
		t.Fatalf("disable nonempty-body status = %d, want 400; body = %s", response.Code, response.Body.String())
	}
	if response := codeAPIRawRequest(t, harness.router, adminSession, http.MethodDelete, path, "", false, false, true); response.Code != http.StatusForbidden || decodeAPIError(t, response).Code != "origin_forbidden" {
		t.Fatalf("disable missing-origin response = %d, %s", response.Code, response.Body.String())
	}
	if response := codeAPIRawRequest(t, harness.router, adminSession, http.MethodDelete, path, "", false, true, false); response.Code != http.StatusForbidden || decodeAPIError(t, response).Code != "csrf_invalid" {
		t.Fatalf("disable missing-CSRF response = %d, %s", response.Code, response.Body.String())
	}
	if response := codeAPIEmptyRequest(t, harness.router, adminSession, http.MethodDelete, path); response.Code != http.StatusNoContent {
		t.Fatalf("disable after rejected boundaries status = %d, want 204; body = %s", response.Code, response.Body.String())
	}
}

type codeAPIHarness struct {
	router   http.Handler
	batches  *service.BatchService
	database *libsql.Store
}

func newCodeAPIHarness(t *testing.T, preparers ...service.MailboxPreparer) codeAPIHarness {
	t.Helper()
	return newCodeAPIHarnessWithBodyLimit(t, 4096, preparers...)
}

func newCodeAPIHarnessWithBodyLimit(t *testing.T, maxBodyBytes int64, preparers ...service.MailboxPreparer) codeAPIHarness {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "code-api.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	now := time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC)
	timeSource := clock.Fixed{Value: now}
	addBatchAPIUser(t, database, "admin-1", domain.RoleAdmin, "admin-password")
	addBatchAPIUser(t, database, "user-1", domain.RoleUser, "user-password")
	addBatchAPIUser(t, database, "user-2", domain.RoleUser, "other-password")
	protocol := service.ProtocolConfig{SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test"}
	batches, err := service.NewBatchService(database, timeSource, "mail.test", testQuotaPolicy, protocol)
	if err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{"user-1", "user-2"} {
		if _, err := batches.EnsureTrial(context.Background(), userID); err != nil {
			t.Fatal(err)
		}
	}
	codes, err := service.NewCodeService(database, timeSource, "mail.test", "http-test-activation-code-pepper", testQuotaPolicy, protocol)
	if err != nil {
		t.Fatal(err)
	}
	capacity, err := service.NewCapacityService(database, timeSource, "mail.test", "http-test-activation-code-pepper", testQuotaPolicy, protocol, preparers...)
	if err != nil {
		t.Fatal(err)
	}
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, timeSource, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return codeAPIHarness{
		router: NewRouter(auth, batches, codes, capacity, nil, sessions, Config{
			AppEnv: "production", PublicOrigin: testOrigin,
			SessionSecret: "test-session-secret-with-enough-entropy", MaxBodyBytes: maxBodyBytes,
			SecureCookies: true,
		}),
		batches: batches, database: database,
	}
}

func codeAPILogin(t *testing.T, router http.Handler, username, password string) *http.Cookie {
	t.Helper()
	response := performLogin(t, router, username, password)
	if response.Code != http.StatusNoContent {
		t.Fatalf("login status = %d; body = %s", response.Code, response.Body.String())
	}
	return cookieNamed(t, response.Result().Cookies(), SessionCookieName)
}

func generateCodeThroughAPI(t *testing.T, router http.Handler, adminSession *http.Cookie) string {
	t.Helper()
	return generateCodeRecordThroughAPI(t, router, adminSession).Code
}

func generateCodeRecordThroughAPI(t *testing.T, router http.Handler, adminSession *http.Cookie) service.PlainCode {
	t.Helper()
	response := codeAPIJSONRequest(t, router, adminSession, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":1}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("generation status = %d; body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Codes) != 1 || body.Codes[0].Code == "" {
		t.Fatalf("generation body = %#v", body)
	}
	return body.Codes[0]
}

func codeAPIEmptyRequest(t *testing.T, router http.Handler, session *http.Cookie, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	return codeAPIRawRequest(t, router, session, method, path, "", false, true, true)
}

func codeAPIJSONRequest(t *testing.T, router http.Handler, session *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return codeAPIRawRequest(t, router, session, method, path, body, true, true, true)
}

func codeAPIRawRequest(t *testing.T, router http.Handler, session *http.Cookie, method, path, body string, contentType, origin, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if contentType {
		request.Header.Set("Content-Type", "application/json")
	}
	if origin {
		request.Header.Set("Origin", testOrigin)
	}
	if csrf {
		csrfCookie := issueCSRFCookie(t, router)
		request.Header.Set(CSRFHeaderName, csrfCookie.Value)
		request.AddCookie(csrfCookie)
	}
	if session != nil {
		request.AddCookie(session)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

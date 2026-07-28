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

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
	"github.com/limao/mailsendbox/internal/store/libsql"
	_ "modernc.org/sqlite"
)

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

func TestFormalActivationHTTPReturnsFiveCredentialsOnceAndForbidsAdmin(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	code := generateCodeThroughAPI(t, harness.router, adminSession)
	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")

	response := codeAPIJSONRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+code+`"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("activation status = %d, want 200; body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Batch       service.BatchView           `json:"batch"`
		Credentials []service.OneTimeCredential `json:"credentials"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Batch.Kind != domain.BatchFormal || len(body.Batch.Mailboxes) != 5 || len(body.Credentials) != 5 {
		t.Fatalf("activation response = %#v", body)
	}
	if !body.Batch.ExpiresAt.Equal(body.Batch.CreatedAt.Add(7 * 24 * time.Hour)) {
		t.Fatalf("formal expiry = %v, want %v", body.Batch.ExpiresAt, body.Batch.CreatedAt.Add(7*24*time.Hour))
	}
	for _, credential := range body.Credentials {
		if credential.Password == "" {
			t.Fatalf("empty one-time credential in %#v", body.Credentials)
		}
	}

	adminCode := generateCodeThroughAPI(t, harness.router, adminSession)
	adminActivation := codeAPIJSONRequest(t, harness.router, adminSession, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+adminCode+`"}`)
	if adminActivation.Code != http.StatusForbidden {
		t.Fatalf("admin activation status = %d, want 403; body = %s", adminActivation.Code, adminActivation.Body.String())
	}
}

func TestFormalActivationHTTPDoesNotEnumerateUsedOrInvalidCodesOrChangeTrial(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	code := generateCodeThroughAPI(t, harness.router, adminSession)
	firstSession := codeAPILogin(t, harness.router, "user-1", "user-password")
	if response := codeAPIJSONRequest(t, harness.router, firstSession, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+code+`"}`); response.Code != http.StatusOK {
		t.Fatalf("first activation status = %d; body = %s", response.Code, response.Body.String())
	}
	secondSession := codeAPILogin(t, harness.router, "user-2", "other-password")
	trialBefore, err := harness.batches.Current(context.Background(), "user-2")
	if err != nil {
		t.Fatal(err)
	}

	used := codeAPIJSONRequest(t, harness.router, secondSession, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+code+`"}`)
	invalid := codeAPIJSONRequest(t, harness.router, secondSession, http.MethodPost, "/api/v1/formal-activation", `{"code":"AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AA"}`)
	if used.Code != http.StatusConflict || invalid.Code != http.StatusConflict {
		t.Fatalf("rejection statuses = used %d, invalid %d; bodies = %s / %s", used.Code, invalid.Code, used.Body.String(), invalid.Body.String())
	}
	usedError := decodeAPIError(t, used)
	invalidError := decodeAPIError(t, invalid)
	if usedError.Code != "activation_rejected" || usedError.Code != invalidError.Code || usedError.Message != invalidError.Message {
		t.Fatalf("enumerating activation errors = used %#v, invalid %#v", usedError, invalidError)
	}
	trialAfter, err := harness.batches.Current(context.Background(), "user-2")
	if err != nil || trialAfter.ID != trialBefore.ID || trialAfter.Kind != domain.BatchTrial || len(trialAfter.Mailboxes) != 2 {
		t.Fatalf("trial after rejected HTTP activations = %#v, %v; want %#v", trialAfter, err, trialBefore)
	}
}

func TestActivationCodeRoutesEnforceJSONMethodAndEmptyBodyBoundaries(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")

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
		{name: "generation unknown field", session: adminSession, method: http.MethodPost, path: "/api/v1/admin/activation-codes", body: `{"count":1,"kind":"extension"}`, contentType: true, wantStatus: http.StatusBadRequest},
		{name: "generation method", session: adminSession, method: http.MethodGet, path: "/api/v1/admin/activation-codes", contentType: true, wantStatus: http.StatusMethodNotAllowed},
		{name: "activation empty body", session: userSession, method: http.MethodPost, path: "/api/v1/formal-activation", contentType: true, wantStatus: http.StatusBadRequest},
		{name: "activation missing content type", session: userSession, method: http.MethodPost, path: "/api/v1/formal-activation", body: `{"code":"AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AA"}`, wantStatus: http.StatusUnsupportedMediaType},
		{name: "activation unknown field", session: userSession, method: http.MethodPost, path: "/api/v1/formal-activation", body: `{"code":"AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AA","extend":true}`, contentType: true, wantStatus: http.StatusBadRequest},
		{name: "activation method", session: userSession, method: http.MethodGet, path: "/api/v1/formal-activation", contentType: true, wantStatus: http.StatusMethodNotAllowed},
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

func TestFormalActivationRequiresOriginAndCSRFBeforeConsumingCode(t *testing.T) {
	harness := newCodeAPIHarness(t)
	adminSession := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	code := generateCodeThroughAPI(t, harness.router, adminSession)
	userSession := codeAPILogin(t, harness.router, "user-1", "user-password")
	body := `{"code":"` + code + `"}`

	withoutOrigin := codeAPIRawRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-activation", body, true, false, true)
	if withoutOrigin.Code != http.StatusForbidden || decodeAPIError(t, withoutOrigin).Code != "origin_forbidden" {
		t.Fatalf("missing-origin response = %d, %s", withoutOrigin.Code, withoutOrigin.Body.String())
	}
	withoutCSRF := codeAPIRawRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-activation", body, true, true, false)
	if withoutCSRF.Code != http.StatusForbidden || decodeAPIError(t, withoutCSRF).Code != "csrf_invalid" {
		t.Fatalf("missing-CSRF response = %d, %s", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	valid := codeAPIJSONRequest(t, harness.router, userSession, http.MethodPost, "/api/v1/formal-activation", body)
	if valid.Code != http.StatusOK {
		t.Fatalf("code was consumed before security checks: status = %d, body = %s", valid.Code, valid.Body.String())
	}
}

type codeAPIHarness struct {
	router   http.Handler
	batches  *service.BatchService
	database *libsql.Store
}

func newCodeAPIHarness(t *testing.T) codeAPIHarness {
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
	addBatchAPIUser(t, database, "admin-1", domain.RoleAdmin, "admin-password")
	addBatchAPIUser(t, database, "user-1", domain.RoleUser, "user-password")
	addBatchAPIUser(t, database, "user-2", domain.RoleUser, "other-password")
	batches, err := service.NewBatchService(database, nodes, timeSource, "mail.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{"user-1", "user-2"} {
		if _, _, err := batches.EnsureTrial(context.Background(), userID); err != nil {
			t.Fatal(err)
		}
	}
	codes, err := service.NewCodeService(database, timeSource, "mail.test", "http-test-activation-code-pepper")
	if err != nil {
		t.Fatal(err)
	}
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, timeSource, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return codeAPIHarness{
		router: NewRouter(auth, nodes, batches, codes, sessions, Config{
			AppEnv: "production", PublicOrigin: testOrigin,
			SessionSecret: "test-session-secret-with-enough-entropy", MaxBodyBytes: 4096,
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
	return body.Codes[0].Code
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

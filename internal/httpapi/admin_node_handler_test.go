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

func TestAdminNodeAPIForbidsNormalUsers(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleUser)
	session := nodeAPILogin(t, harness.router)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/nodes", nil)
	request.AddCookie(session)
	response := httptest.NewRecorder()
	harness.router.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("normal-user node list status = %d, want 403; body = %s", response.Code, response.Body.String())
	}
}

func TestAdminNodeAPIRegistersListsAndUpdatesNode(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	session := nodeAPILogin(t, harness.router)
	created := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", `{
		"id":"node-01",
		"smtp_hostname":"smtp-01.mail.test",
		"imap_hostname":"imap-01.mail.test",
		"user_capacity":10,
		"accepting_assignments":true
	}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want 201; body = %s", created.Code, created.Body.String())
	}
	var registered struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &registered); err != nil {
		t.Fatal(err)
	}
	if registered.ID != "node-01" || registered.Secret == "" {
		t.Fatalf("register response = %#v", registered)
	}

	updated := nodeAPIRequest(t, harness.router, session, http.MethodPatch, "/api/v1/admin/nodes/node-01", `{
		"user_capacity":25,
		"accepting_assignments":false
	}`)
	if updated.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body = %s", updated.Code, updated.Body.String())
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/nodes", nil)
	request.AddCookie(session)
	listed := httptest.NewRecorder()
	harness.router.ServeHTTP(listed, request)
	if listed.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body = %s", listed.Code, listed.Body.String())
	}
	if strings.Contains(listed.Body.String(), registered.Secret) || strings.Contains(listed.Body.String(), `"secret"`) {
		t.Fatalf("node list exposed registration secret: %s", listed.Body.String())
	}
	var body struct {
		Nodes []struct {
			ID                   string `json:"id"`
			UserCapacity         int    `json:"user_capacity"`
			AcceptingAssignments bool   `json:"accepting_assignments"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Nodes) != 1 || body.Nodes[0].ID != "node-01" || body.Nodes[0].UserCapacity != 25 || body.Nodes[0].AcceptingAssignments {
		t.Fatalf("node list = %#v", body.Nodes)
	}
}

func TestNodeHealthUsesNodeSecretWithoutAdminSession(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	session := nodeAPILogin(t, harness.router)
	created := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", `{
		"id":"node-01",
		"smtp_hostname":"smtp.mail.test",
		"imap_hostname":"imap.mail.test",
		"user_capacity":10,
		"accepting_assignments":true
	}`)
	var registered struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &registered); err != nil {
		t.Fatal(err)
	}

	wrong := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/node-01/health", bytes.NewBufferString(`{"healthy":true}`))
	wrong.Header.Set("Content-Type", "application/json")
	wrong.Header.Set("Authorization", "Bearer wrong-secret")
	wrongResponse := httptest.NewRecorder()
	harness.router.ServeHTTP(wrongResponse, wrong)
	if wrongResponse.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-secret health status = %d, want 401; body = %s", wrongResponse.Code, wrongResponse.Body.String())
	}

	health := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/node-01/health", bytes.NewBufferString(`{"healthy":true}`))
	health.Header.Set("Content-Type", "application/json")
	health.Header.Set("Authorization", "Bearer "+registered.Secret)
	healthResponse := httptest.NewRecorder()
	harness.router.ServeHTTP(healthResponse, health)
	if healthResponse.Code != http.StatusNoContent {
		t.Fatalf("node health status = %d, want 204; body = %s", healthResponse.Code, healthResponse.Body.String())
	}

	nodes, err := harness.nodes.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || !nodes[0].Healthy {
		t.Fatalf("reported node state = %#v", nodes)
	}
}

func TestNodeHealthMalformedJSONReturnsOneErrorEnvelope(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/node-01/health", bytes.NewBufferString(`{`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer irrelevant")
	response := httptest.NewRecorder()
	harness.router.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("malformed health status = %d, want 400; body = %s", response.Code, response.Body.String())
	}
	if !json.Valid(response.Body.Bytes()) {
		t.Fatalf("malformed health response is not one JSON value: %s", response.Body.String())
	}
}

func TestAdminNodeAPIRejectsDuplicateAndUnknownFields(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	session := nodeAPILogin(t, harness.router)
	valid := `{"id":"node-01","smtp_hostname":"smtp.mail.test","imap_hostname":"imap.mail.test","user_capacity":10,"accepting_assignments":true}`
	if response := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", valid); response.Code != http.StatusCreated {
		t.Fatalf("first register status = %d; body = %s", response.Code, response.Body.String())
	}
	if response := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", valid); response.Code != http.StatusConflict {
		t.Fatalf("duplicate register status = %d, want 409; body = %s", response.Code, response.Body.String())
	}
	unknown := `{"id":"node-02","smtp_hostname":"smtp.mail.test","imap_hostname":"imap.mail.test","user_capacity":10,"accepting_assignments":true,"secret":"caller-selected"}`
	if response := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", unknown); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown-field register status = %d, want 400; body = %s", response.Code, response.Body.String())
	}
}

func TestAdminNodeSecretResetRotatesCredential(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	session := nodeAPILogin(t, harness.router)
	created := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", `{
		"id":"node-01","smtp_hostname":"smtp.mail.test","imap_hostname":"imap.mail.test",
		"user_capacity":10,"accepting_assignments":true
	}`)
	var first struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	reset := nodeAPIEmptyRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes/node-01/secret-reset")
	if reset.Code != http.StatusOK {
		t.Fatalf("secret reset status = %d, want 200; body = %s", reset.Code, reset.Body.String())
	}
	var second struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(reset.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if second.Secret == "" || second.Secret == first.Secret {
		t.Fatalf("reset secret = %q", second.Secret)
	}
	for _, test := range []struct {
		name       string
		secret     string
		wantStatus int
	}{
		{name: "old", secret: first.Secret, wantStatus: http.StatusUnauthorized},
		{name: "new", secret: second.Secret, wantStatus: http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/node-01/health", bytes.NewBufferString(`{"healthy":true}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+test.secret)
			response := httptest.NewRecorder()
			harness.router.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("health status = %d, want %d; body = %s", response.Code, test.wantStatus, response.Body.String())
			}
		})
	}
}

func TestNodeRoutesEnforceMethodAndBodyBoundaries(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	session := nodeAPILogin(t, harness.router)
	created := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", `{
		"id":"node-01","smtp_hostname":"smtp.mail.test","imap_hostname":"imap.mail.test",
		"user_capacity":10,"accepting_assignments":true
	}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("register status = %d; body = %s", created.Code, created.Body.String())
	}

	tests := []struct {
		name       string
		request    func() *http.Request
		wantStatus int
	}{
		{
			name: "health method",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodGet, "/api/v1/nodes/node-01/health", nil)
			},
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name: "health content type",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/v1/nodes/node-01/health", bytes.NewBufferString(`{"healthy":true}`))
			},
			wantStatus: http.StatusUnsupportedMediaType,
		},
		{
			name: "health missing field",
			request: func() *http.Request {
				request := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/node-01/health", bytes.NewBufferString(`{}`))
				request.Header.Set("Content-Type", "application/json")
				return request
			},
			wantStatus: http.StatusBadRequest,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			harness.router.ServeHTTP(response, test.request())
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.wantStatus, response.Body.String())
			}
		})
	}

	if response := nodeAPIRequest(t, harness.router, session, http.MethodPatch, "/api/v1/admin/nodes/node-01", `{}`); response.Code != http.StatusBadRequest {
		t.Fatalf("empty PATCH status = %d, want 400; body = %s", response.Code, response.Body.String())
	}
	if response := nodeAPIEmptyRequest(t, harness.router, session, http.MethodGet, "/api/v1/admin/nodes/node-01/secret-reset"); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("secret reset GET status = %d, want 405; body = %s", response.Code, response.Body.String())
	}
	if response := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes/node-01/secret-reset", `{}`); response.Code != http.StatusBadRequest {
		t.Fatalf("secret reset body status = %d, want 400; body = %s", response.Code, response.Body.String())
	}
}

func TestAdminNodePatchRejectsUserCapacityBelowAssignedUsers(t *testing.T) {
	harness := newNodeAPIHarness(t, domain.RoleAdmin)
	session := nodeAPILogin(t, harness.router)
	created := nodeAPIRequest(t, harness.router, session, http.MethodPost, "/api/v1/admin/nodes", `{
		"id":"node-01","smtp_hostname":"smtp.mail.test","imap_hostname":"imap.mail.test",
		"user_capacity":2,"accepting_assignments":true
	}`)
	var registered struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &registered); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.nodes.ReportHealth(context.Background(), "node-01", registered.Secret, true); err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{"assigned-1", "assigned-2"} {
		_, created, err := harness.database.CreateUserIfAbsent(context.Background(), domain.User{
			ID: userID, Username: userID, PasswordHash: "hash", Role: domain.RoleUser,
			CreatedAt: time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC),
		})
		if err != nil || !created {
			t.Fatalf("create user %q = %t, %v", userID, created, err)
		}
		if _, err := harness.nodes.AssignHomeNode(context.Background(), userID); err != nil {
			t.Fatal(err)
		}
	}
	response := nodeAPIRequest(t, harness.router, session, http.MethodPatch, "/api/v1/admin/nodes/node-01", `{"user_capacity":1}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("capacity conflict status = %d, want 409; body = %s", response.Code, response.Body.String())
	}
}

type nodeAPIHarness struct {
	router   http.Handler
	nodes    *service.NodeService
	database *libsql.Store
}

func newNodeAPIHarness(t *testing.T, role domain.Role) nodeAPIHarness {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "node-api.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	nodes, err := service.NewNodeService(database, clock.Fixed{Value: time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := &httpMemoryUsers{
		byID: map[string]domain.User{
			"user-1": {ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: role},
		},
		byUsername: map[string]string{"known-user": "user-1"},
	}
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(users, sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return nodeAPIHarness{
		router: NewRouter(auth, nodes, nil, nil, nil, sessions, Config{
			AppEnv: "production", PublicOrigin: testOrigin,
			SessionSecret: "test-session-secret-with-enough-entropy", MaxBodyBytes: 4096,
			SecureCookies: true,
		}),
		nodes: nodes, database: database,
	}
}

func nodeAPILogin(t *testing.T, router http.Handler) *http.Cookie {
	t.Helper()
	response := performLogin(t, router, "known-user", "correct password")
	if response.Code != http.StatusNoContent {
		t.Fatalf("login status = %d; body = %s", response.Code, response.Body.String())
	}
	return cookieNamed(t, response.Result().Cookies(), SessionCookieName)
}

func nodeAPIRequest(t *testing.T, router http.Handler, session *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	csrf := issueCSRFCookie(t, router)
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	request.AddCookie(session)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func nodeAPIEmptyRequest(t *testing.T, router http.Handler, session *http.Cookie, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	csrf := issueCSRFCookie(t, router)
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	request.AddCookie(session)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

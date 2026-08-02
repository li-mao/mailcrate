package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
	"github.com/limao/mailsendbox/internal/totp"
)

type httpMemoryTOTP struct {
	mu      sync.Mutex
	records map[string]struct {
		secret    string
		confirmed bool
	}
}

func newHTTPMemoryTOTP() *httpMemoryTOTP {
	return &httpMemoryTOTP{records: make(map[string]struct {
		secret    string
		confirmed bool
	})}
}

func (s *httpMemoryTOTP) SetTOTPSecret(_ context.Context, userID, secret string, confirmed bool, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[userID] = struct {
		secret    string
		confirmed bool
	}{secret: secret, confirmed: confirmed}
	return nil
}

func (s *httpMemoryTOTP) GetTOTPSecret(_ context.Context, userID string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[userID]
	if !ok {
		return "", false, service.ErrUserNotFound
	}
	return record.secret, record.confirmed, nil
}

func (s *httpMemoryTOTP) DeleteTOTPSecret(_ context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, userID)
	return nil
}

type totpTestHarness struct {
	router   http.Handler
	totps    *service.TOTPService
	store    *httpMemoryTOTP
	sessions *httpMemorySessions
	now      time.Time
}

func newTOTPTestHarness(t *testing.T) totpTestHarness {
	t.Helper()
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := &httpMemoryUsers{
		byID: map[string]domain.User{
			"admin-1": {ID: "admin-1", Username: "admin", PasswordHash: passwordHash, Role: domain.RoleAdmin},
			"user-1":  {ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: domain.RoleUser},
		},
		byUsername: map[string]string{"admin": "admin-1", "known-user": "user-1"},
	}
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	store := newHTTPMemoryTOTP()
	totps, err := service.NewTOTPService(users, store, clock.Fixed{Value: now})
	if err != nil {
		t.Fatal(err)
	}
	auth, err := service.NewAuthService(users, sessions, clock.Fixed{Value: now}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	auth.WithTOTP(totps)
	return totpTestHarness{
		router: NewRouter(auth, nil, nil, nil, nil, sessions, Config{
			AppEnv:        "development",
			PublicOrigin:  testOrigin,
			SessionSecret: "test-session-secret-with-enough-entropy",
			MaxBodyBytes:  1024,
			TOTP:          totps,
		}),
		totps: totps, store: store, sessions: sessions, now: now,
	}
}

func (h totpTestHarness) login(t *testing.T, username, password, code string) *httptest.ResponseRecorder {
	t.Helper()
	csrf := issueCSRFCookie(t, h.router)
	body := map[string]any{"username": username, "password": password}
	if code != "" {
		body["code"] = code
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/session", strings.NewReader(string(payload)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	rr := httptest.NewRecorder()
	h.router.ServeHTTP(rr, request)
	return rr
}

func (h totpTestHarness) adminRequest(t *testing.T, method, path, body, code string) *httptest.ResponseRecorder {
	t.Helper()
	login := h.login(t, "admin", "correct password", code)
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)
	csrf := issueCSRFCookie(t, h.router)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	h.router.ServeHTTP(rr, request)
	return rr
}

func TestLoginWithoutTOTPCodeReturnsTwoFactorRequired(t *testing.T) {
	harness := newTOTPTestHarness(t)
	secret, err := totp.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.store.SetTOTPSecret(context.Background(), "admin-1", secret, true, harness.now); err != nil {
		t.Fatal(err)
	}
	response := harness.login(t, "admin", "correct password", "")
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "two_factor_required") {
		t.Fatalf("login without code status = %d body = %s", response.Code, response.Body.String())
	}
}

func TestLoginWithTOTPCodeSucceeds(t *testing.T) {
	harness := newTOTPTestHarness(t)
	secret, err := totp.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.store.SetTOTPSecret(context.Background(), "admin-1", secret, true, harness.now); err != nil {
		t.Fatal(err)
	}
	code, err := totp.Code(secret, harness.now)
	if err != nil {
		t.Fatal(err)
	}
	response := harness.login(t, "admin", "correct password", code)
	if response.Code != http.StatusNoContent {
		t.Fatalf("login with code status = %d body = %s", response.Code, response.Body.String())
	}
	if cookieNamed(t, response.Result().Cookies(), SessionCookieName).Value == "" {
		t.Fatal("login with code did not set a session cookie")
	}
}

func TestTOTPStatusDisabledByDefault(t *testing.T) {
	harness := newTOTPTestHarness(t)
	response := harness.adminRequest(t, http.MethodGet, "/api/v1/admin/totp", "", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"enabled":false`) {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
}

func TestTOTPEnrollReturnsSecretAndURI(t *testing.T) {
	harness := newTOTPTestHarness(t)
	response := harness.adminRequest(t, http.MethodPost, "/api/v1/admin/totp", "", "")
	if response.Code != http.StatusOK {
		t.Fatalf("enroll status = %d body = %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "otpauth://totp/") || !strings.Contains(response.Body.String(), `"secret"`) {
		t.Fatalf("enroll body = %s", response.Body.String())
	}
}

func TestTOTPEnrollForbiddenForNonAdmin(t *testing.T) {
	harness := newTOTPTestHarness(t)
	login := harness.login(t, "known-user", "correct password", "")
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)
	csrf := issueCSRFCookie(t, harness.router)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/totp", nil)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	harness.router.ServeHTTP(rr, request)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin enroll status = %d body = %s", rr.Code, rr.Body.String())
	}
}

func TestTOTPConfirmActivatesAndDisableRemoves(t *testing.T) {
	harness := newTOTPTestHarness(t)
	enroll := harness.adminRequest(t, http.MethodPost, "/api/v1/admin/totp", "", "")
	var enrolled struct {
		Secret string `json:"secret"`
		URI    string `json:"uri"`
	}
	if err := json.Unmarshal(enroll.Body.Bytes(), &enrolled); err != nil {
		t.Fatal(err)
	}
	code, err := totp.Code(enrolled.Secret, harness.now)
	if err != nil {
		t.Fatal(err)
	}
	confirm := harness.adminRequest(t, http.MethodPost, "/api/v1/admin/totp/confirm", `{"code":"`+code+`"}`, "")
	if confirm.Code != http.StatusNoContent {
		t.Fatalf("confirm status = %d body = %s", confirm.Code, confirm.Body.String())
	}
	status := harness.adminRequest(t, http.MethodGet, "/api/v1/admin/totp", "", code)
	if !strings.Contains(status.Body.String(), `"enabled":true`) {
		t.Fatalf("status after confirm = %s", status.Body.String())
	}
	disable := harness.adminRequest(t, http.MethodDelete, "/api/v1/admin/totp", "", code)
	if disable.Code != http.StatusNoContent {
		t.Fatalf("disable status = %d body = %s", disable.Code, disable.Body.String())
	}
	status = harness.adminRequest(t, http.MethodGet, "/api/v1/admin/totp", "", "")
	if !strings.Contains(status.Body.String(), `"enabled":false`) {
		t.Fatalf("status after disable = %s", status.Body.String())
	}
}

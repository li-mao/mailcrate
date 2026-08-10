package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
)

const testOrigin = "https://control.mail.test"

func TestLoginSetsSecureSessionCookie(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	rr := performLogin(t, router, "known-user", "correct password")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("login status = %d, want 204; body = %s", rr.Code, rr.Body.String())
	}
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login cookies = %d, want one session cookie", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != SessionCookieName || cookie.Value == "" {
		t.Fatalf("session cookie = %#v", cookie)
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
		t.Fatalf("insecure cookie: %#v", cookie)
	}
	if strings.Contains(rr.Body.String(), cookie.Value) {
		t.Fatal("response body contains raw session token")
	}
}

func TestDevelopmentLoginUsesNonSecureCookies(t *testing.T) {
	router := newAuthTestRouter(t, "development")
	csrf := issueCSRFCookie(t, router)
	if csrf.Secure {
		t.Fatalf("development CSRF cookie is Secure: %#v", csrf)
	}
	rr := performLogin(t, router, "known-user", "correct password")
	session := cookieNamed(t, rr.Result().Cookies(), SessionCookieName)
	if session.Secure {
		t.Fatalf("development session cookie is Secure: %#v", session)
	}
	if !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("development session cookie lost non-TLS protections: %#v", session)
	}
}

func TestInvalidLoginDoesNotRevealAccountExistence(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	known := performLogin(t, router, "known-user", "wrong")
	unknown := performLogin(t, router, "unknown-user", "wrong")
	if known.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Fatalf("login statuses = %d and %d, want 401", known.Code, unknown.Code)
	}
	knownError := decodeAPIError(t, known)
	unknownError := decodeAPIError(t, unknown)
	if knownError.Code != unknownError.Code || knownError.Message != unknownError.Message {
		t.Fatalf("account enumeration: %#v != %#v", knownError, unknownError)
	}
}

func TestMeReturnsAuthenticatedUserWithoutPasswordHash(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	login := performLogin(t, router, "known-user", "correct password")
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	if rr.Code != http.StatusOK {
		t.Fatalf("me status = %d, want 200; body = %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "password") || strings.Contains(rr.Body.String(), "argon2") {
		t.Fatalf("me response exposes password material: %s", rr.Body.String())
	}
	var body struct {
		ID       string      `json:"id"`
		Username string      `json:"username"`
		Role     domain.Role `json:"role"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.ID != "user-1" || body.Username != "known-user" || body.Role != domain.RoleUser {
		t.Fatalf("me response = %#v", body)
	}
}

func TestMePreservesAdministratorRole(t *testing.T) {
	router := newRoleAuthTestRouter(t, "production", domain.RoleAdmin)
	login := performLogin(t, router, "known-user", "correct password")
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	if rr.Code != http.StatusOK {
		t.Fatalf("me status = %d, want 200; body = %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Role domain.Role `json:"role"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Role != domain.RoleAdmin {
		t.Fatalf("me role = %q, want admin", body.Role)
	}
}

func TestExpiredSessionReturnsUnauthorized(t *testing.T) {
	harness := newAuthTestHarness(t, "production", domain.RoleUser)
	login := performLogin(t, harness.router, "known-user", "correct password")
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)
	harness.sessions.mu.Lock()
	harness.sessions.values = make(map[string]string)
	harness.sessions.mu.Unlock()

	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	harness.router.ServeHTTP(rr, request)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expired session status = %d, want 401; body = %s", rr.Code, rr.Body.String())
	}
}

func TestLogoutDeletesSessionAndClearsCookie(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	login := performLogin(t, router, "known-user", "correct password")
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)
	csrf := issueCSRFCookie(t, router)

	request := httptest.NewRequest(http.MethodDelete, "/api/v1/session", nil)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204; body = %s", rr.Code, rr.Body.String())
	}
	cleared := cookieNamed(t, rr.Result().Cookies(), SessionCookieName)
	if cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Fatalf("logout cookie was not cleared: %#v", cleared)
	}
	if cleared.Path != session.Path || cleared.Secure != session.Secure || cleared.HttpOnly != session.HttpOnly || cleared.SameSite != session.SameSite {
		t.Fatalf("cleared cookie attributes differ from session cookie: cleared=%#v session=%#v", cleared, session)
	}

	me := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	me.AddCookie(session)
	meResponse := httptest.NewRecorder()
	router.ServeHTTP(meResponse, me)
	if meResponse.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout status = %d, want 401", meResponse.Code)
	}
}

func TestLogoutClearsCookieWhenSessionDeletionFails(t *testing.T) {
	harness := newAuthTestHarness(t, "production", domain.RoleUser)
	login := performLogin(t, harness.router, "known-user", "correct password")
	session := cookieNamed(t, login.Result().Cookies(), SessionCookieName)
	csrf := issueCSRFCookie(t, harness.router)
	harness.sessions.deleteErr = errors.New("session store unavailable")

	request := httptest.NewRequest(http.MethodDelete, "/api/v1/session", nil)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	harness.router.ServeHTTP(rr, request)

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("logout status = %d, want 503; body = %s", rr.Code, rr.Body.String())
	}
	cleared := cookieNamed(t, rr.Result().Cookies(), SessionCookieName)
	if cleared.Value != "" || cleared.MaxAge != -1 || !cleared.Expires.Before(time.Now()) {
		t.Fatalf("logout failure cookie was not expired: %#v", cleared)
	}
	if !cleared.HttpOnly || !cleared.Secure || cleared.Path != "/" || cleared.SameSite != http.SameSiteLaxMode {
		t.Fatalf("logout failure cookie lost protections: %#v", cleared)
	}
}

func TestStateChangingRequestsRequireOriginAndCSRF(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	csrf := issueCSRFCookie(t, router)
	body := []byte(`{"username":"known-user","password":"correct password"}`)

	for _, test := range []struct {
		name       string
		origin     string
		headerCSRF string
		cookie     *http.Cookie
	}{
		{name: "missing origin", headerCSRF: csrf.Value, cookie: csrf},
		{name: "foreign origin", origin: "https://evil.test", headerCSRF: csrf.Value, cookie: csrf},
		{name: "missing csrf", origin: testOrigin},
		{name: "mismatched csrf", origin: testOrigin, headerCSRF: "not-the-cookie", cookie: csrf},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/session", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			if test.headerCSRF != "" {
				request.Header.Set(CSRFHeaderName, test.headerCSRF)
			}
			if test.cookie != nil {
				request.AddCookie(test.cookie)
			}
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, request)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body = %s", rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", rr.Header().Get("Content-Type"))
			}
		})
	}
}

func TestForgedCSRFCookieAndMatchingHeaderAreRejected(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	forged := &http.Cookie{Name: CSRFCookieName, Value: "forged.00", Path: "/"}
	body := []byte(`{"username":"known-user","password":"correct password"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/session", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, forged.Value)
	request.AddCookie(forged)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("forged CSRF status = %d, want 403; body = %s", rr.Code, rr.Body.String())
	}
	if got := decodeAPIError(t, rr); got.Code != "csrf_invalid" {
		t.Fatalf("forged CSRF error = %#v", got)
	}
}

func TestCORSAllowsOnlyConfiguredOrigin(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	allowed := httptest.NewRequest(http.MethodOptions, "/api/v1/session", nil)
	allowed.Header.Set("Origin", testOrigin)
	allowed.Header.Set("Access-Control-Request-Method", http.MethodPost)
	allowedResponse := httptest.NewRecorder()
	router.ServeHTTP(allowedResponse, allowed)
	if allowedResponse.Code != http.StatusNoContent {
		t.Fatalf("allowed preflight status = %d, want 204", allowedResponse.Code)
	}
	if got := allowedResponse.Header().Get("Access-Control-Allow-Origin"); got != testOrigin {
		t.Fatalf("Access-Control-Allow-Origin = %q, want %q", got, testOrigin)
	}
	if got := allowedResponse.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("Access-Control-Allow-Credentials = %q, want true", got)
	}

	denied := httptest.NewRequest(http.MethodOptions, "/api/v1/session", nil)
	denied.Header.Set("Origin", "https://evil.test")
	denied.Header.Set("Access-Control-Request-Method", http.MethodPost)
	deniedResponse := httptest.NewRecorder()
	router.ServeHTTP(deniedResponse, denied)
	if deniedResponse.Code != http.StatusForbidden {
		t.Fatalf("denied preflight status = %d, want 403", deniedResponse.Code)
	}
	if deniedResponse.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("foreign origin received CORS permission")
	}
}

func TestLoginRateLimitUsesUsernameDigestAndRemoteIP(t *testing.T) {
	harness := newAuthTestHarness(t, "production", domain.RoleUser)
	usernameKey := loginUsernameKey("known-user")
	ipKey := loginIPKey("192.0.2.10")
	harness.sessions.counters[usernameKey] = loginUsernameLimit

	request := loginRequest(t, harness.router, "known-user", "wrong")
	request.RemoteAddr = "192.0.2.10:4567"
	request.Header.Set("X-Forwarded-For", "203.0.113.50")
	rr := httptest.NewRecorder()
	harness.router.ServeHTTP(rr, request)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != "900" {
		t.Fatalf("username-limited response = %d Retry-After %q; body = %s", rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
	}
	if _, exists := harness.sessions.counters["login:user:known-user"]; exists {
		t.Fatal("rate limiter stored plaintext username")
	}
	if harness.sessions.counters[ipKey] != 1 {
		t.Fatalf("RemoteAddr IP count = %d, want 1", harness.sessions.counters[ipKey])
	}
	if harness.sessions.lastCounterTTL != 15*time.Minute {
		t.Fatalf("login rate window = %v, want 15m", harness.sessions.lastCounterTTL)
	}
	if _, exists := harness.sessions.counters[loginIPKey("203.0.113.50")]; exists {
		t.Fatal("rate limiter trusted X-Forwarded-For")
	}
}

func TestLoginRateLimitRejectsIPAndFailsClosed(t *testing.T) {
	for _, test := range []struct {
		name       string
		prepare    func(*httpMemorySessions)
		wantStatus int
	}{
		{
			name: "IP limit",
			prepare: func(sessions *httpMemorySessions) {
				sessions.counters[loginIPKey("192.0.2.20")] = loginIPLimit
			},
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name: "Redis unavailable",
			prepare: func(sessions *httpMemorySessions) {
				sessions.incrementErr = errors.New("redis unavailable")
			},
			wantStatus: http.StatusServiceUnavailable,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newAuthTestHarness(t, "production", domain.RoleUser)
			test.prepare(harness.sessions)
			request := loginRequest(t, harness.router, "known-user", "wrong")
			request.RemoteAddr = "192.0.2.20:4567"
			rr := httptest.NewRecorder()
			harness.router.ServeHTTP(rr, request)
			if rr.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rr.Code, test.wantStatus, rr.Body.String())
			}
		})
	}
}

func TestRouterSetsSecurityHeadersAndProductionOnlyHSTS(t *testing.T) {
	for _, environment := range []string{"production", "development"} {
		t.Run(environment, func(t *testing.T) {
			router := newAuthTestRouter(t, environment)
			request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, request)
			for name, want := range map[string]string{
				"Content-Security-Policy": "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'",
				"X-Content-Type-Options":  "nosniff",
				"Referrer-Policy":         "no-referrer",
				"X-Frame-Options":         "DENY",
			} {
				if got := rr.Header().Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			if rr.Header().Get("X-Request-ID") == "" {
				t.Error("response has no request ID")
			}
			hsts := rr.Header().Get("Strict-Transport-Security")
			if environment == "production" && hsts == "" {
				t.Error("production response has no HSTS")
			}
			if environment == "development" && hsts != "" {
				t.Fatalf("development HSTS = %q, want empty", hsts)
			}
		})
	}
}

func TestLoginRejectsOversizedAndMalformedJSONWithUnifiedErrors(t *testing.T) {
	router := newAuthTestRouter(t, "production")
	csrf := issueCSRFCookie(t, router)
	for _, test := range []struct {
		name string
		body []byte
	}{
		{name: "oversized", body: []byte(`{"username":"` + strings.Repeat("a", 2048) + `","password":"x"}`)},
		{name: "malformed", body: []byte(`{"username":`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/session", bytes.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Origin", testOrigin)
			request.Header.Set(CSRFHeaderName, csrf.Value)
			request.AddCookie(csrf)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, request)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rr.Code, rr.Body.String())
			}
			errorBody := decodeAPIError(t, rr)
			if errorBody.Code == "" || errorBody.Message == "" || errorBody.RequestID == "" {
				t.Fatalf("incomplete API error: %#v", errorBody)
			}
		})
	}
}

func TestRecoveryAndNonCanonicalPathsUseJSONErrors(t *testing.T) {
	t.Run("panic", func(t *testing.T) {
		handler := securityHeaders(true, requestID(recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("test panic")
		}))))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("panic status = %d, want 500", rr.Code)
		}
		if got := decodeAPIError(t, rr); got.Code != "internal_error" || got.RequestID == "" {
			t.Fatalf("panic error = %#v", got)
		}
	})
	t.Run("non-canonical path", func(t *testing.T) {
		router := newAuthTestRouter(t, "production")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api//v1/me", nil))
		if rr.Code != http.StatusNotFound {
			t.Fatalf("path status = %d, want 404", rr.Code)
		}
		if got := decodeAPIError(t, rr); got.Code != "not_found" {
			t.Fatalf("path error = %#v", got)
		}
	})
}

func TestRecoveryDiscardsPartiallyWrittenResponse(t *testing.T) {
	handler := securityHeaders(true, requestID(recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("X-Partial", "must-not-escape")
		response.WriteHeader(http.StatusCreated)
		_, _ = response.Write([]byte("partial secret response"))
		panic("test panic after write")
	}))))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500; body = %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "partial secret response") || rr.Header().Get("X-Partial") != "" {
		t.Fatalf("partial response escaped recovery: headers=%v body=%q", rr.Header(), rr.Body.String())
	}
	if got := decodeAPIError(t, rr); got.Code != "internal_error" || got.RequestID == "" {
		t.Fatalf("panic error = %#v", got)
	}
}

func TestRecoveryFailsSafelyWhenResponseExceedsBufferLimitByOneByte(t *testing.T) {
	handler := securityHeaders(true, requestID(recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte("partial response"))
		_, _ = response.Write(bytes.Repeat([]byte("x"), responseBufferLimit-len("partial response")+1))
	}))))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("oversized response status = %d, want 500", rr.Code)
	}
	if rr.Body.Len() >= responseBufferLimit {
		t.Fatalf("oversized response body length = %d, want bounded JSON error", rr.Body.Len())
	}
	if strings.Contains(rr.Body.String(), "partial response") {
		t.Fatalf("partial body escaped overflow recovery: %q", rr.Body.String())
	}
	if got := decodeAPIError(t, rr); got.Code != "internal_error" {
		t.Fatalf("oversized response error = %#v", got)
	}
}

func TestRecoveryFailsSafelyWhenResponseHeadersExceedLimit(t *testing.T) {
	handler := securityHeaders(true, requestID(recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("X-Oversized", strings.Repeat("h", 16<<10))
		response.WriteHeader(http.StatusNoContent)
	}))))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("oversized header status = %d, want 500", rr.Code)
	}
	if rr.Header().Get("X-Oversized") != "" {
		t.Fatal("oversized buffered header escaped recovery")
	}
	if got := decodeAPIError(t, rr); got.Code != "internal_error" {
		t.Fatalf("oversized header error = %#v", got)
	}
}

func TestRecoveryRejectsOversizedHeadersOnImplicitOK(t *testing.T) {
	handler := securityHeaders(true, requestID(recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("X-Oversized", strings.Repeat("h", 16<<10))
	}))))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("implicit oversized header status = %d, want 500", rr.Code)
	}
	if rr.Header().Get("X-Oversized") != "" {
		t.Fatal("oversized implicit-200 header escaped recovery")
	}
	if got := decodeAPIError(t, rr); got.Code != "internal_error" {
		t.Fatalf("oversized implicit-200 error = %#v", got)
	}
}

func TestBufferedResponseFreezesHeadersWhenStatusIsWritten(t *testing.T) {
	handler := recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("X-Frozen", "before")
		response.WriteHeader(http.StatusCreated)
		response.Header().Set("X-Frozen", "after")
		response.Header().Set("X-Late", "must-not-escape")
		_, _ = response.Write([]byte("created"))
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusCreated || rr.Body.String() != "created" {
		t.Fatalf("response = %d %q, want 201 created", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("X-Frozen"); got != "before" {
		t.Fatalf("frozen header = %q, want before", got)
	}
	if got := rr.Header().Get("X-Late"); got != "" {
		t.Fatalf("late header escaped freeze: %q", got)
	}
}

func TestBufferedResponseFreezesHeadersOnFirstBodyWrite(t *testing.T) {
	handler := recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("X-Frozen", "before")
		_, _ = response.Write([]byte("first"))
		response.Header().Set("X-Frozen", "after")
		response.Header().Set("X-Late", "must-not-escape")
		_, _ = response.Write([]byte(" second"))
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusOK || rr.Body.String() != "first second" {
		t.Fatalf("response = %d %q, want 200 first second", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("X-Frozen"); got != "before" {
		t.Fatalf("frozen header = %q, want before", got)
	}
	if got := rr.Header().Get("X-Late"); got != "" {
		t.Fatalf("late header escaped freeze: %q", got)
	}
}

func TestRecoveryConvertsInvalidStatusCodeToJSONError(t *testing.T) {
	for _, status := range []int{99, 1000} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			handler := requestID(recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				response.WriteHeader(status)
			})))
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
			if rr.Code != http.StatusInternalServerError {
				t.Fatalf("invalid status response = %d, want 500", rr.Code)
			}
			if got := decodeAPIError(t, rr); got.Code != "internal_error" || got.RequestID == "" {
				t.Fatalf("invalid status error = %#v", got)
			}
		})
	}
}

func TestBufferedResponseIgnoresInvalidStatusAfterFirstWriteHeader(t *testing.T) {
	handler := recoverPanics(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.WriteHeader(http.StatusCreated)
		response.WriteHeader(99)
		_, _ = response.Write([]byte("created"))
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if rr.Code != http.StatusCreated || rr.Body.String() != "created" {
		t.Fatalf("response = %d %q, want 201 created", rr.Code, rr.Body.String())
	}
}

func performLogin(t *testing.T, router http.Handler, username, password string) *httptest.ResponseRecorder {
	t.Helper()
	request := loginRequest(t, router, username, password)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	return rr
}

func loginRequest(t *testing.T, router http.Handler, username, password string) *http.Request {
	t.Helper()
	csrf := issueCSRFCookie(t, router)
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/session", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testOrigin)
	request.Header.Set(CSRFHeaderName, csrf.Value)
	request.AddCookie(csrf)
	return request
}

func issueCSRFCookie(t *testing.T, router http.Handler) *http.Cookie {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	return cookieNamed(t, rr.Result().Cookies(), CSRFCookieName)
}

func cookieNamed(t *testing.T, cookies []*http.Cookie, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("cookie %q not found in %#v", name, cookies)
	return nil
}

type apiErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

func decodeAPIError(t *testing.T, rr *httptest.ResponseRecorder) apiErrorBody {
	t.Helper()
	var envelope struct {
		Error apiErrorBody `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode API error: %v; body = %s", err, rr.Body.String())
	}
	return envelope.Error
}

func newAuthTestRouter(t *testing.T, environment string) http.Handler {
	t.Helper()
	return newRoleAuthTestRouter(t, environment, domain.RoleUser)
}

func newRoleAuthTestRouter(t *testing.T, environment string, role domain.Role) http.Handler {
	t.Helper()
	return newAuthTestHarness(t, environment, role).router
}

type authTestHarness struct {
	router   http.Handler
	sessions *httpMemorySessions
}

func newAuthTestHarness(t *testing.T, environment string, role domain.Role) authTestHarness {
	t.Helper()
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := &httpMemoryUsers{
		byID: map[string]domain.User{
			"user-1": {ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: role},
		},
		byUsername: map[string]string{"known-user": "user-1"},
		identities: make(map[string]string),
	}
	sessions := &httpMemorySessions{values: make(map[string]string), extraValues: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(users, sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return authTestHarness{router: NewRouter(auth, nil, nil, nil, nil, sessions, Config{
		AppEnv:        environment,
		PublicOrigin:  testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy",
		MaxBodyBytes:  1024,
		SecureCookies: environment == "production",
	}), sessions: sessions}
}

type httpMemoryUsers struct {
	byID       map[string]domain.User
	byUsername map[string]string
	identities map[string]string
}

func (m *httpMemoryUsers) GetUserByUsername(_ context.Context, username string) (domain.User, error) {
	id, ok := m.byUsername[username]
	if !ok {
		return domain.User{}, service.ErrUserNotFound
	}
	return m.byID[id], nil
}

func (m *httpMemoryUsers) GetUserByID(_ context.Context, id string) (domain.User, error) {
	user, ok := m.byID[id]
	if !ok {
		return domain.User{}, service.ErrUserNotFound
	}
	return user, nil
}

func (m *httpMemoryUsers) CreateUserIfAbsent(_ context.Context, user domain.User) (domain.User, bool, error) {
	if id, ok := m.byUsername[user.Username]; ok {
		return m.byID[id], false, nil
	}
	m.byID[user.ID] = user
	m.byUsername[user.Username] = user.ID
	return user, true, nil
}

func (m *httpMemoryUsers) GetUserByExternalIdentity(_ context.Context, provider, subject string) (domain.User, error) {
	id, ok := m.identities[provider+"\x00"+subject]
	if !ok {
		return domain.User{}, service.ErrUserNotFound
	}
	return m.byID[id], nil
}

func (m *httpMemoryUsers) LinkExternalIdentity(_ context.Context, provider, subject string, user domain.User) (domain.User, error) {
	key := provider + "\x00" + subject
	if id, ok := m.identities[key]; ok {
		return m.byID[id], nil
	}
	if id, ok := m.byUsername[user.Username]; ok {
		m.identities[key] = id
		return m.byID[id], nil
	}
	m.byID[user.ID] = user
	m.byUsername[user.Username] = user.ID
	m.identities[key] = user.ID
	return user, nil
}

type httpMemorySessions struct {
	mu             sync.Mutex
	values         map[string]string
	extraValues    map[string]string
	counters       map[string]int64
	incrementErr   error
	deleteErr      error
	lastCounterTTL time.Duration
}

func (m *httpMemorySessions) PutSession(_ context.Context, tokenHash, userID string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[tokenHash] = userID
	return nil
}

func (m *httpMemorySessions) GetSession(_ context.Context, tokenHash string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[tokenHash]
	if !ok {
		return "", cache.ErrNotFound
	}
	return value, nil
}

func (m *httpMemorySessions) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.values, tokenHash)
	return nil
}

func (m *httpMemorySessions) Increment(_ context.Context, key string, ttl time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.incrementErr != nil {
		return 0, m.incrementErr
	}
	m.lastCounterTTL = ttl
	m.counters[key]++
	return m.counters[key], nil
}

func (m *httpMemorySessions) PutValue(_ context.Context, key, value string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.extraValues[key] = value
	return nil
}

func (m *httpMemorySessions) GetValue(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.extraValues[key]
	if !ok {
		return "", cache.ErrNotFound
	}
	return value, nil
}

func (m *httpMemorySessions) DeleteValue(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.extraValues, key)
	return nil
}

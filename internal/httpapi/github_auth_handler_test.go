package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
)

func TestAuthProvidersReportsGithubAvailability(t *testing.T) {
	router := newGithubAuthTestRouter(t, "production")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("providers status = %d, want 200; body = %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Github bool `json:"github"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Github {
		t.Fatal("providers reported github disabled when configured")
	}

	disabledRouter := newGithubDisabledAuthTestRouter(t, "production")
	disabledResponse := httptest.NewRecorder()
	disabledRouter.ServeHTTP(disabledResponse, httptest.NewRequest(http.MethodGet, "/api/v1/auth/providers", nil))
	var disabledBody struct {
		Github bool `json:"github"`
	}
	if err := json.Unmarshal(disabledResponse.Body.Bytes(), &disabledBody); err != nil {
		t.Fatal(err)
	}
	if disabledBody.Github {
		t.Fatal("providers reported github enabled when unconfigured")
	}
}

func TestGithubLoginRedirectsToAuthorizeURL(t *testing.T) {
	harness := newGithubAuthTestHarness(t, "production")
	rr := httptest.NewRecorder()
	harness.router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/login", nil))
	if rr.Code != http.StatusFound {
		t.Fatalf("login status = %d, want 302; body = %s", rr.Code, rr.Body.String())
	}
	location := rr.Header().Get("Location")
	if !strings.Contains(location, "/login/oauth/authorize?") || !strings.Contains(location, "client_id=client-id") || !strings.Contains(location, "state=") {
		t.Fatalf("Location = %q, want github authorize URL with client_id and state", location)
	}
	if len(harness.sessions.extraValues) != 1 {
		t.Fatalf("stored OAuth states = %d, want 1", len(harness.sessions.extraValues))
	}
}

func TestGithubLoginDisabledReturnsNotFound(t *testing.T) {
	router := newGithubDisabledAuthTestRouter(t, "production")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/login", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("disabled login status = %d, want 404; body = %s", rr.Code, rr.Body.String())
	}
}

func TestGithubCallbackSignsInAndSetsSessionCookie(t *testing.T) {
	harness := newGithubAuthTestHarness(t, "production")

	begin := httptest.NewRecorder()
	harness.router.ServeHTTP(begin, httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/login", nil))
	var state string
	for key := range harness.sessions.extraValues {
		state = strings.TrimPrefix(key, "github_oauth:")
	}
	if state == "" {
		t.Fatal("no OAuth state was stored")
	}

	callback := httptest.NewRecorder()
	harness.router.ServeHTTP(callback, httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?state="+state+"&code=auth-code", nil))
	if callback.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302; body = %s", callback.Code, callback.Body.String())
	}
	if callback.Header().Get("Location") != "/dashboard" {
		t.Fatalf("callback Location = %q, want /dashboard", callback.Header().Get("Location"))
	}
	session := cookieNamed(t, callback.Result().Cookies(), SessionCookieName)
	if session.Value == "" {
		t.Fatal("callback did not set a session cookie")
	}
	if _, exists := harness.sessions.extraValues["github_oauth:"+state]; exists {
		t.Fatal("OAuth state survived the callback")
	}

	me := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	request.AddCookie(session)
	harness.router.ServeHTTP(me, request)
	if me.Code != http.StatusOK {
		t.Fatalf("me after oauth status = %d, want 200; body = %s", me.Code, me.Body.String())
	}
	var body struct {
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	if err := json.Unmarshal(me.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Username != "octocat" || body.Role != "user" {
		t.Fatalf("oauth user = %#v", body)
	}
}

func TestGithubCallbackRejectsUnknownState(t *testing.T) {
	harness := newGithubAuthTestHarness(t, "production")
	rr := httptest.NewRecorder()
	harness.router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?state=forged&code=auth-code", nil))
	if rr.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", rr.Code)
	}
	if location := rr.Header().Get("Location"); location != "/login?error=oauth_expired" {
		t.Fatalf("callback Location = %q, want /login?error=oauth_expired", location)
	}
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == SessionCookieName && cookie.Value != "" {
			t.Fatal("failed callback set a session cookie")
		}
	}
}

type githubAuthTestHarness struct {
	router   http.Handler
	sessions *httpMemorySessions
}

func newGithubAuthTestRouter(t *testing.T, environment string) http.Handler {
	t.Helper()
	return newGithubAuthTestHarness(t, environment).router
}

func newGithubDisabledAuthTestRouter(t *testing.T, environment string) http.Handler {
	t.Helper()
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := &httpMemoryUsers{
		byID: map[string]domain.User{
			"user-1": {ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: domain.RoleUser},
		},
		byUsername: map[string]string{"known-user": "user-1"},
		identities: make(map[string]string),
	}
	sessions := &httpMemorySessions{values: make(map[string]string), extraValues: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(users, sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter(auth, nil, nil, nil, nil, sessions, Config{
		AppEnv:        environment,
		PublicOrigin:  testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy",
		MaxBodyBytes:  1024,
		SecureCookies: environment == "production",
	})
}

func newGithubAuthTestHarness(t *testing.T, environment string) githubAuthTestHarness {
	t.Helper()
	tokenServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(map[string]string{"access_token": "token-123", "token_type": "bearer"})
	}))
	t.Cleanup(tokenServer.Close)
	userServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(service.GitHubUser{ID: 424242, Login: "octocat"})
	}))
	t.Cleanup(userServer.Close)

	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := &httpMemoryUsers{
		byID: map[string]domain.User{
			"user-1": {ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: domain.RoleUser},
		},
		byUsername: map[string]string{"known-user": "user-1"},
		identities: make(map[string]string),
	}
	sessions := &httpMemorySessions{values: make(map[string]string), extraValues: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(users, sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	oauth, err := service.NewGithubOAuth(auth, sessions, service.GithubOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: testOrigin + "/api/v1/auth/github/callback",
		AuthBaseURL: tokenServer.URL, APIBaseURL: userServer.URL,
	}, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	return githubAuthTestHarness{router: NewRouter(auth, nil, nil, nil, nil, sessions, Config{
		AppEnv:        environment,
		PublicOrigin:  testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy",
		MaxBodyBytes:  1024,
		SecureCookies: environment == "production",
		Github:        oauth,
	}), sessions: sessions}
}

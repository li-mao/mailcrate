package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/clock"
)

type memoryOAuthStates struct {
	mu     sync.Mutex
	values map[string]string
}

func newMemoryOAuthStates() *memoryOAuthStates {
	return &memoryOAuthStates{values: make(map[string]string)}
}

func (m *memoryOAuthStates) PutValue(_ context.Context, key, value string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[key] = value
	return nil
}

func (m *memoryOAuthStates) GetValue(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[key]
	if !ok {
		return "", cache.ErrNotFound
	}
	return value, nil
}

func (m *memoryOAuthStates) DeleteValue(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return nil
}

func TestNewGithubOAuthRequiresBothCredentialsOrNone(t *testing.T) {
	auth, err := NewAuthService(newMemoryUsers(), newMemorySessions(), clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	states := newMemoryOAuthStates()
	base := GithubOAuthConfig{ClientID: "id", ClientSecret: "secret", RedirectURI: "https://mail.test/callback"}
	if oauth, err := NewGithubOAuth(auth, states, base, clock.System{}); err != nil || oauth == nil || !oauth.Enabled() {
		t.Fatalf("configured oauth = %#v err = %v, want enabled", oauth, err)
	}
	disabled := GithubOAuthConfig{RedirectURI: "https://mail.test/callback"}
	if oauth, err := NewGithubOAuth(auth, states, disabled, clock.System{}); err != nil || oauth != nil {
		t.Fatalf("unconfigured oauth = %#v err = %v, want disabled", oauth, err)
	}
	half := GithubOAuthConfig{ClientID: "id", RedirectURI: "https://mail.test/callback"}
	if _, err := NewGithubOAuth(auth, states, half, clock.System{}); err == nil {
		t.Fatal("half-configured oauth succeeded, want error")
	}
}

func TestBeginStoresStateAndBuildsAuthorizeURL(t *testing.T) {
	auth, err := NewAuthService(newMemoryUsers(), newMemorySessions(), clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	states := newMemoryOAuthStates()
	oauth, err := NewGithubOAuth(auth, states, GithubOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://mail.test/callback",
	}, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	state, authorizeURL, err := oauth.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state == "" || !strings.HasPrefix(authorizeURL, "https://github.com/login/oauth/authorize") {
		t.Fatalf("authorize URL = %q with state %q", authorizeURL, state)
	}
	if !strings.Contains(authorizeURL, "client_id=client-id") || !strings.Contains(authorizeURL, "state="+state) {
		t.Fatalf("authorize URL missing credentials or state: %q", authorizeURL)
	}
	if !strings.Contains(authorizeURL, "redirect_uri=") {
		t.Fatalf("authorize URL missing redirect_uri: %q", authorizeURL)
	}
	if got, ok := states.values[githubStateKey(state)]; !ok || got != state {
		t.Fatalf("state %q not persisted as %q", state, got)
	}
}

func TestCompleteExchangesCodeAndSignsIn(t *testing.T) {
	tokenServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/login/oauth/access_token" || request.Method != http.MethodPost {
			t.Errorf("token request = %s %s", request.Method, request.URL.Path)
		}
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(map[string]string{"access_token": "token-123", "token_type": "bearer"})
	}))
	defer tokenServer.Close()
	userServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/user" {
			t.Errorf("user request path = %s", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer token-123" {
			t.Errorf("Authorization = %q, want Bearer token-123", request.Header.Get("Authorization"))
		}
		response.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(response).Encode(GitHubUser{ID: 424242, Login: "octocat"})
	}))
	defer userServer.Close()

	users := newMemoryUsers()
	states := newMemoryOAuthStates()
	now := time.Date(2026, time.August, 10, 12, 0, 0, 0, time.UTC)
	auth, err := NewAuthService(users, newMemorySessions(), clock.Fixed{Value: now}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	oauth, err := NewGithubOAuth(auth, states, GithubOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://mail.test/callback",
		AuthBaseURL: tokenServer.URL, APIBaseURL: userServer.URL,
	}, clock.Fixed{Value: now})
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := oauth.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	session, err := oauth.Complete(context.Background(), state, "auth-code")
	if err != nil {
		t.Fatal(err)
	}
	user, err := auth.Authenticate(context.Background(), session.Token)
	if err != nil {
		t.Fatal(err)
	}
	if user.Username != "octocat" || user.Role != "user" {
		t.Fatalf("oauth user = %#v", user)
	}
	if _, exists := states.values[githubStateKey(state)]; exists {
		t.Fatal("one-shot state was not consumed")
	}
}

func TestCompleteRejectsUnknownOrReplayedState(t *testing.T) {
	auth, err := NewAuthService(newMemoryUsers(), newMemorySessions(), clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	states := newMemoryOAuthStates()
	oauth, err := NewGithubOAuth(auth, states, GithubOAuthConfig{
		ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://mail.test/callback",
	}, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oauth.Complete(context.Background(), "never-issued", "code"); !errors.Is(err, ErrGithubOAuthState) {
		t.Fatalf("unknown state error = %v, want ErrGithubOAuthState", err)
	}
	state, _, err := oauth.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oauth.Complete(context.Background(), state, ""); !errors.Is(err, ErrGithubOAuthState) {
		t.Fatalf("empty code error = %v, want ErrGithubOAuthState", err)
	}
}

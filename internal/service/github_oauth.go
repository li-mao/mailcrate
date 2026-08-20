package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"golang.org/x/oauth2"
)

// OAuthStateStore 持久化一次性 OAuth state 值。Redis 缓存实现了该接口；
// 接口让流程可用内存存储测试，且与会话语义无关。
type OAuthStateStore interface {
	PutValue(ctx context.Context, key, value string, ttl time.Duration) error
	GetValue(ctx context.Context, key string) (string, error)
	DeleteValue(ctx context.Context, key string) error
}

const (
	githubProvider = "github"
	githubStateTTL = 10 * time.Minute
)

var (
	// ErrGithubOAuthState 表示 state 参数缺失、被重放或已过期，此时应让
	// 浏览器回到登录页。
	ErrGithubOAuthState = errors.New("github oauth state invalid or expired")
)

// GithubOAuthConfig 承载 OAuth 应用配置。AuthBaseURL 与 APIBaseURL 默认
// 指向 GitHub，可覆盖以用于测试与镜像。
type GithubOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	AuthBaseURL  string
	APIBaseURL   string
	StateTTL     time.Duration
}

// GitHubUser 是 GitHub /user 端点返回的最小用户信息。
type GitHubUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// GithubOAuth 运行浏览器重定向 OAuth 流程，并把认证后的身份交给
// AuthService。nil 指针表示该功能未启用。
type GithubOAuth struct {
	auth       *AuthService
	states     OAuthStateStore
	config     *oauth2.Config
	client     *http.Client
	apiBaseURL string
	stateTTL   time.Duration
}

// NewGithubOAuth 在两个客户端凭据都配置时构建流程，否则返回 nil。只配置
// 其中一个凭据属于错误。
func NewGithubOAuth(auth *AuthService, states OAuthStateStore, config GithubOAuthConfig, timeSource clock.Clock) (*GithubOAuth, error) {
	if auth == nil || states == nil || timeSource == nil {
		return nil, fmt.Errorf("github oauth dependencies are required")
	}
	if (config.ClientID == "") != (config.ClientSecret == "") {
		return nil, fmt.Errorf("github oauth client id and secret must be set together")
	}
	if config.ClientID == "" {
		return nil, nil
	}
	authBase := strings.TrimSuffix(config.AuthBaseURL, "/")
	if authBase == "" {
		authBase = "https://github.com"
	}
	apiBase := strings.TrimSuffix(config.APIBaseURL, "/")
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	if strings.TrimSpace(config.RedirectURI) == "" {
		return nil, fmt.Errorf("github oauth redirect uri is required")
	}
	stateTTL := config.StateTTL
	if stateTTL <= 0 {
		stateTTL = githubStateTTL
	}
	return &GithubOAuth{
		auth:   auth,
		states: states,
		config: &oauth2.Config{
			ClientID:     config.ClientID,
			ClientSecret: config.ClientSecret,
			RedirectURL:  config.RedirectURI,
			Endpoint: oauth2.Endpoint{
				AuthURL:  authBase + "/login/oauth/authorize",
				TokenURL: authBase + "/login/oauth/access_token",
			},
		},
		client:     &http.Client{Timeout: 15 * time.Second},
		apiBaseURL: apiBase,
		stateTTL:   stateTTL,
	}, nil
}

// Enabled 报告 OAuth 应用是否已配置。
func (o *GithubOAuth) Enabled() bool { return o != nil }

// Begin 存储一次性防 CSRF state，并返回浏览器应跳转的 GitHub 授权 URL。
func (o *GithubOAuth) Begin(ctx context.Context) (state, authorizeURL string, err error) {
	state, err = domain.Generate(24)
	if err != nil {
		return "", "", fmt.Errorf("generate github oauth state: %w", err)
	}
	if err := o.states.PutValue(ctx, githubStateKey(state), state, o.stateTTL); err != nil {
		return "", "", fmt.Errorf("store github oauth state: %w", err)
	}
	return state, o.config.AuthCodeURL(state), nil
}

// Complete 在验证 state 后交换授权码，然后登录或创建绑定的本地账号。
func (o *GithubOAuth) Complete(ctx context.Context, state, code string) (Session, error) {
	if state == "" || code == "" {
		return Session{}, ErrGithubOAuthState
	}
	expected, err := o.states.GetValue(ctx, githubStateKey(state))
	if errors.Is(err, cache.ErrNotFound) {
		return Session{}, ErrGithubOAuthState
	}
	if err != nil {
		return Session{}, fmt.Errorf("read github oauth state: %w", err)
	}
	_ = o.states.DeleteValue(ctx, githubStateKey(state))
	if expected != state {
		return Session{}, ErrGithubOAuthState
	}
	token, err := o.config.Exchange(ctx, code)
	if err != nil {
		return Session{}, fmt.Errorf("exchange github oauth code: %w", err)
	}
	user, err := o.fetchUser(ctx, token.AccessToken)
	if err != nil {
		return Session{}, err
	}
	return o.auth.LoginWithGithub(ctx, githubProvider, fmt.Sprintf("%d", user.ID), user.Login)
}

func (o *GithubOAuth) fetchUser(ctx context.Context, accessToken string) (GitHubUser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, o.apiBaseURL+"/user", nil)
	if err != nil {
		return GitHubUser{}, fmt.Errorf("build github user request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := o.client.Do(request)
	if err != nil {
		return GitHubUser{}, fmt.Errorf("fetch github user: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return GitHubUser{}, fmt.Errorf("read github user response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return GitHubUser{}, fmt.Errorf("fetch github user: status %d", response.StatusCode)
	}
	var user GitHubUser
	if err := json.Unmarshal(body, &user); err != nil {
		return GitHubUser{}, fmt.Errorf("decode github user: %w", err)
	}
	if user.ID == 0 || user.Login == "" {
		return GitHubUser{}, fmt.Errorf("fetch github user: incomplete profile")
	}
	return user, nil
}

func githubStateKey(state string) string { return "github_oauth:" + state }

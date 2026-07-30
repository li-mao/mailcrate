package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHealthLiveDoesNotProbeDependencies(t *testing.T) {
	database := &readinessProbe{err: errors.New("libsql://user:token@private.example")}
	redis := &readinessProbe{err: errors.New("rediss://user:password@private.example")}
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "production", PublicOrigin: testOrigin,
		SessionSecret: "health-test-session-secret", MaxBodyBytes: 32,
		DatabaseReadiness: database, RedisReadiness: redis,
	})

	request := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK || response.Body.String() != "{\"status\":\"ok\"}\n" {
		t.Fatalf("liveness response = %d %q", response.Code, response.Body.String())
	}
	if database.calls.Load() != 0 || redis.calls.Load() != 0 {
		t.Fatal("liveness probed an external dependency")
	}
	assertHealthSecurityHeaders(t, response)
}

func TestRemovedNodeRoutesReturnNotFound(t *testing.T) {
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret: "removed-node-route-test-secret",
	})
	for _, test := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/v1/admin/nodes"},
		{method: http.MethodPost, path: "/api/v1/admin/nodes"},
		{method: http.MethodPatch, path: "/api/v1/admin/nodes/node-1"},
		{method: http.MethodPost, path: "/api/v1/admin/nodes/node-1/secret-reset"},
		{method: http.MethodPost, path: "/api/v1/nodes/node-1/health"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body = %s", response.Code, response.Body.String())
			}
			apiError := decodeAPIError(t, response)
			if apiError.Code != "not_found" || apiError.Message != "resource not found" {
				t.Fatalf("error = %#v, want standard not_found", apiError)
			}
		})
	}
}

func TestUnknownWriteRoutesStillRequireOrigin(t *testing.T) {
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret: "unknown-route-csrf-test-secret",
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/unknown", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || decodeAPIError(t, response).Code != "origin_forbidden" {
		t.Fatalf("unknown write route = %d %s, want CSRF-layer 403", response.Code, response.Body.String())
	}
}

func TestHealthReadyReportsEachDependencyWithoutErrorDetails(t *testing.T) {
	tests := []struct {
		name          string
		databaseError error
		redisError    error
		wantStatus    int
		wantBody      string
	}{
		{
			name:       "all ready",
			wantStatus: http.StatusOK,
			wantBody:   "{\"dependencies\":{\"libsql\":\"ok\",\"redis\":\"ok\"},\"status\":\"ok\"}\n",
		},
		{
			name:          "database unavailable",
			databaseError: errors.New("libsql://user:database-token@private.example"),
			wantStatus:    http.StatusServiceUnavailable,
			wantBody:      "{\"dependencies\":{\"libsql\":\"unavailable\",\"redis\":\"ok\"},\"status\":\"unavailable\"}\n",
		},
		{
			name:       "redis unavailable",
			redisError: errors.New("rediss://user:redis-password@private.example"),
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "{\"dependencies\":{\"libsql\":\"ok\",\"redis\":\"unavailable\"},\"status\":\"unavailable\"}\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := &readinessProbe{err: test.databaseError}
			redis := &readinessProbe{err: test.redisError}
			router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
				AppEnv: "production", PublicOrigin: testOrigin,
				SessionSecret:     "health-test-session-secret",
				DatabaseReadiness: database, RedisReadiness: redis,
			})
			request := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
			request.Header.Set("Origin", "https://untrusted.example")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			if response.Code != test.wantStatus || response.Body.String() != test.wantBody {
				t.Fatalf("readiness response = %d %q", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "private.example") || strings.Contains(response.Body.String(), "password") || strings.Contains(response.Body.String(), "token") {
				t.Fatal("readiness response disclosed dependency details")
			}
			if database.calls.Load() != 1 || redis.calls.Load() != 1 {
				t.Fatalf("readiness calls = database %d redis %d", database.calls.Load(), redis.calls.Load())
			}
			assertHealthSecurityHeaders(t, response)
		})
	}
}

func TestHealthReadyBindsProbeToTimeoutAndRequestCancellation(t *testing.T) {
	probe := &readinessProbe{waitForContext: true, finished: make(chan struct{})}
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret:     "health-test-session-secret",
		DatabaseReadiness: probe, RedisReadiness: &readinessProbe{},
		ReadinessTimeout: 15 * time.Millisecond,
	})

	started := time.Now()
	timedOut := httptest.NewRecorder()
	router.ServeHTTP(timedOut, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	if timedOut.Code != http.StatusServiceUnavailable || time.Since(started) > time.Second {
		t.Fatalf("timed readiness = %d after %s", timedOut.Code, time.Since(started))
	}
	awaitReadinessProbeCompletion(t, probe)
	if !errors.Is(probe.contextError, context.DeadlineExceeded) {
		t.Fatalf("probe context error = %v, want deadline exceeded", probe.contextError)
	}

	canceledContext, cancel := context.WithCancel(context.Background())
	cancel()
	probe = &readinessProbe{waitForContext: true, finished: make(chan struct{})}
	router = NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret:     "health-test-session-secret",
		DatabaseReadiness: probe, RedisReadiness: &readinessProbe{},
		ReadinessTimeout: time.Second,
	})
	canceled := httptest.NewRecorder()
	router.ServeHTTP(canceled, httptest.NewRequest(http.MethodGet, "/health/ready", nil).WithContext(canceledContext))
	awaitReadinessProbeCompletion(t, probe)
	if canceled.Code != http.StatusServiceUnavailable || !errors.Is(probe.contextError, context.Canceled) {
		t.Fatalf("canceled readiness = %d, probe error %v", canceled.Code, probe.contextError)
	}
}

func TestHealthReadyReportsSlowAndHealthyDependenciesIndependently(t *testing.T) {
	database := &readinessProbe{waitForContext: true}
	redis := &contextAwareReadinessProbe{}
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret:     "health-test-session-secret",
		DatabaseReadiness: database, RedisReadiness: redis,
		ReadinessTimeout: 15 * time.Millisecond,
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	want := "{\"dependencies\":{\"libsql\":\"unavailable\",\"redis\":\"ok\"},\"status\":\"unavailable\"}\n"
	if response.Code != http.StatusServiceUnavailable || response.Body.String() != want {
		t.Fatalf("independent readiness response = %d %q", response.Code, response.Body.String())
	}
	if redis.contextError != nil {
		t.Fatalf("healthy Redis probe received canceled context: %v", redis.contextError)
	}
}

func TestHealthReadyReturnsWhenCheckerIgnoresCancellation(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		cancel  bool
	}{
		{name: "probe timeout", timeout: 15 * time.Millisecond},
		{name: "request cancellation", timeout: time.Second, cancel: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			blocked := &nonReturningReadinessProbe{started: make(chan struct{})}
			router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
				AppEnv: "development", PublicOrigin: testOrigin,
				SessionSecret:     "health-test-session-secret",
				DatabaseReadiness: blocked, RedisReadiness: &readinessProbe{},
				ReadinessTimeout: test.timeout,
			})
			requestContext, cancel := context.WithCancel(context.Background())
			defer cancel()
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health/ready", nil).WithContext(requestContext))
				close(done)
			}()
			<-blocked.started
			if test.cancel {
				cancel()
			}

			select {
			case <-done:
			case <-time.After(250 * time.Millisecond):
				t.Fatal("readiness response exceeded its outward deadline")
			}
			if response.Code != http.StatusServiceUnavailable ||
				!strings.Contains(response.Body.String(), `"libsql":"unavailable"`) ||
				!strings.Contains(response.Body.String(), `"status":"unavailable"`) {
				t.Fatalf("bounded readiness response = %d %q", response.Code, response.Body.String())
			}
		})
	}
}

func TestHealthRoutesRejectMethodsAndStillEnforceBodyLimit(t *testing.T) {
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret: "health-test-session-secret", MaxBodyBytes: 4,
		DatabaseReadiness: &readinessProbe{}, RedisReadiness: &readinessProbe{},
	})
	wrongMethod := httptest.NewRecorder()
	router.ServeHTTP(wrongMethod, httptest.NewRequest(http.MethodPost, "/health/live", strings.NewReader("12345")))
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Allow") != "GET" {
		t.Fatalf("health method response = %d Allow %q", wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	oversized := httptest.NewRecorder()
	router.ServeHTTP(oversized, httptest.NewRequest(http.MethodGet, "/health/live", strings.NewReader("12345")))
	if oversized.Code != http.StatusBadRequest || !strings.Contains(oversized.Body.String(), "request_invalid") {
		t.Fatalf("oversized health body response = %d %q", oversized.Code, oversized.Body.String())
	}
}

type readinessProbe struct {
	err            error
	waitForContext bool
	contextError   error
	calls          atomic.Int32
	finished       chan struct{}
}

type contextAwareReadinessProbe struct {
	contextError error
}

type nonReturningReadinessProbe struct {
	started chan struct{}
}

func (p *nonReturningReadinessProbe) Ping(context.Context) error {
	close(p.started)
	select {}
}

func (p *contextAwareReadinessProbe) Ping(ctx context.Context) error {
	p.contextError = ctx.Err()
	return p.contextError
}

func (p *readinessProbe) Ping(ctx context.Context) error {
	p.calls.Add(1)
	if p.waitForContext {
		<-ctx.Done()
		p.contextError = ctx.Err()
		if p.finished != nil {
			close(p.finished)
		}
		return ctx.Err()
	}
	return p.err
}

func awaitReadinessProbeCompletion(t *testing.T, probe *readinessProbe) {
	t.Helper()
	select {
	case <-probe.finished:
	case <-time.After(time.Second):
		t.Fatal("context-aware readiness probe did not finish")
	}
}

func assertHealthSecurityHeaders(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Header().Get("Content-Type") != "application/json" || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("X-Request-ID") == "" {
		t.Fatalf("health security headers = %#v", response.Header())
	}
}

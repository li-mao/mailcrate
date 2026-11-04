package application

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/config"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/httpapi"
	"github.com/limao/mailcrate/internal/protocol/smtpserver"
	"github.com/limao/mailcrate/internal/service"
	"github.com/limao/mailcrate/internal/store/libsql"
)

var testQuotaPolicy = domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 2}

type fakeBatchCleaner struct {
	calls        atomic.Int32
	messageCalls atomic.Int32
}

func (f *fakeBatchCleaner) CleanupExpiredBatches(_ context.Context, _ time.Time, _ int) (int, error) {
	f.calls.Add(1)
	return 0, nil
}

func (f *fakeBatchCleaner) CleanupExpiredMailboxes(_ context.Context, _ time.Time, _ int) (int, error) {
	f.calls.Add(1)
	return 0, nil
}

func (f *fakeBatchCleaner) CleanupExpiredMessages(_ context.Context, _ time.Time) (int, error) {
	f.messageCalls.Add(1)
	return 0, nil
}

func (f *fakeBatchCleaner) PruneAuditEvents(_ context.Context, _ time.Time) (int, error) {
	return 0, nil
}

func TestMessageCleanupWorkerRunsUntilContextCanceled(t *testing.T) {
	cleaner := &fakeBatchCleaner{}
	ctx, cancel := context.WithCancel(context.Background())
	worker := newMessageCleanupWorker(cleaner, time.Now, 10*time.Millisecond)
	done := make(chan struct{})
	go func() {
		worker(ctx)
		close(done)
	}()

	deadline := time.Now().Add(time.Second)
	for cleaner.messageCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("message cleanup worker did not stop")
	}
	if cleaner.messageCalls.Load() == 0 {
		t.Fatal("message cleanup worker did not run")
	}
}

func TestBatchCleanupWorkerRunsUntilContextCanceled(t *testing.T) {
	cleaner := &fakeBatchCleaner{}
	ctx, cancel := context.WithCancel(context.Background())
	worker := newBatchCleanupWorker(cleaner, time.Now, 10*time.Millisecond)
	done := make(chan struct{})
	go func() {
		worker(ctx)
		close(done)
	}()

	deadline := time.Now().Add(time.Second)
	for cleaner.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if cleaner.calls.Load() == 0 {
		t.Fatal("cleanup worker did not run")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanup worker did not stop after context cancel")
	}
}

type fakeQuotaReconciler struct {
	calls atomic.Int32
}

func (f *fakeQuotaReconciler) ReconcileQuota(_ context.Context) error {
	f.calls.Add(1)
	return nil
}

func TestQuotaReconcilerWorkerRunsUntilContextCanceled(t *testing.T) {
	reconciler := &fakeQuotaReconciler{}
	ctx, cancel := context.WithCancel(context.Background())
	worker := newQuotaReconcilerWorker(reconciler, 10*time.Millisecond)
	done := make(chan struct{})
	go func() {
		worker(ctx)
		close(done)
	}()

	deadline := time.Now().Add(time.Second)
	for reconciler.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if reconciler.calls.Load() == 0 {
		t.Fatal("quota reconciler worker did not run")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("quota reconciler worker did not stop after context cancel")
	}
}

func TestConfigureProtocolTLSEnablesTLSWhenCertificatesAreConfigured(t *testing.T) {
	certFile, keyFile := writeProtocolTLSCertificate(t, t.TempDir())
	smtp := smtpserver.NewServer(nil)

	enabled, tlsConfig, err := configureProtocolTLS(config.Config{ProtocolTLSCert: certFile, ProtocolTLSKey: keyFile}, smtp)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("configureProtocolTLS disabled TLS for configured certificates")
	}
	if smtp.TLSConfig == nil || tlsConfig == nil {
		t.Fatalf("protocol TLS configs not set: smtp=%v imap=%v", smtp.TLSConfig, tlsConfig)
	}
	if smtp.AllowInsecureAuth {
		t.Fatal("insecure authentication must be disabled when TLS is configured")
	}
}

func TestConfigureProtocolTLSAllowsInsecureAuthWithoutCertificates(t *testing.T) {
	smtp := smtpserver.NewServer(nil)

	enabled, tlsConfig, err := configureProtocolTLS(config.Config{}, smtp)
	if err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("configureProtocolTLS enabled TLS without certificates")
	}
	if !smtp.AllowInsecureAuth {
		t.Fatal("insecure authentication must be allowed only when TLS is absent")
	}
	if smtp.TLSConfig != nil || tlsConfig != nil {
		t.Fatal("TLS configs must stay nil without certificates")
	}
}

func TestConfigureProtocolTLSRejectsIncompleteCertificateConfiguration(t *testing.T) {
	smtp := smtpserver.NewServer(nil)

	if _, _, err := configureProtocolTLS(config.Config{ProtocolTLSCert: "missing-cert.pem"}, smtp); err == nil {
		t.Fatal("configureProtocolTLS accepted incomplete certificate configuration")
	}
}

func writeProtocolTLSCertificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"mailcrate.dev", "smtp.mailcrate.dev", "imap.mailcrate.dev"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func TestRunShutsDownHTTPBeforeDatabaseAndRedisWithDeadline(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	app := &Application{
		handler:  http.NotFoundHandler(),
		database: &fakeCloser{name: "database-close", record: record},
		cache:    &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 100*time.Millisecond) }()
	<-server.started
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}

	want := []string{"http-shutdown-start", "http-shutdown-drained", "database-close", "redis-close"}
	if got := record.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("shutdown order = %v, want %v", got, want)
	}
	if server.shutdownDeadline.IsZero() || time.Until(server.shutdownDeadline) > 100*time.Millisecond {
		t.Fatalf("shutdown deadline = %v, want bounded deadline", server.shutdownDeadline)
	}
}

func TestHTTPServerAllowsMaximumSynchronousCapacityResponse(t *testing.T) {
	server := newHTTPServer(http.NotFoundHandler(), "127.0.0.1:0")
	if server.WriteTimeout != 90*time.Second {
		t.Fatalf("WriteTimeout = %v, want 90s", server.WriteTimeout)
	}
	if server.ReadHeaderTimeout != 5*time.Second || server.ReadTimeout != 10*time.Second {
		t.Fatalf("read timeouts = %v/%v, want 5s/10s", server.ReadHeaderTimeout, server.ReadTimeout)
	}
}

func TestHTTPServerCompletesMaximumArgon2MailboxRedemptionWithinCapacityWriteTimeout(t *testing.T) {
	harness := newMaximumCapacityHTTPHarness(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := newHTTPServer(harness.handler, listener.Addr().String())
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		if err := <-serveResult; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})

	baseURL := "http://" + listener.Addr().String()
	client := &http.Client{Timeout: capacityWriteTimeout + 5*time.Second}
	csrf := maximumCapacityCSRFCookie(t, client, baseURL)
	admin := maximumCapacityLogin(t, client, baseURL, csrf, "admin-1", "admin-password")
	user := maximumCapacityLogin(t, client, baseURL, csrf, "user-1", "user-password")
	adminCookies := []*http.Cookie{csrf, admin}
	userCookies := []*http.Cookie{csrf, user}

	if response := maximumCapacityJSONRequest(t, client, baseURL, userCookies, http.MethodPost, "/api/v1/formal-upgrade", map[string]any{}); response.StatusCode != http.StatusOK {
		body := maximumCapacityResponseBody(t, response)
		t.Fatalf("formal activation status = %d, body = %s", response.StatusCode, body)
	} else {
		_ = response.Body.Close()
	}
	codes := maximumCapacityGenerateCodes(t, client, baseURL, adminCookies, 99)

	started := time.Now()
	response := maximumCapacityJSONRequest(t, client, baseURL, userCookies, http.MethodPost, "/api/v1/capacity-redemptions", map[string]any{"days": 1, "mailbox_units": 99, "sending_units": 1, "codes": codes})
	elapsed := time.Since(started)
	if response.StatusCode != http.StatusOK {
		body := maximumCapacityResponseBody(t, response)
		t.Fatalf("maximum redemption status = %d, body = %s", response.StatusCode, body)
	}
	defer response.Body.Close()
	var body struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Batch.Kind != domain.BatchCustom || len(body.Batch.Mailboxes) != 495 || body.Batch.Capacity == nil ||
		body.Batch.Capacity.MailboxUnits != 99 || body.Batch.Capacity.SendingUnits != 1 {
		t.Fatalf("maximum response = kind %q, %d mailboxes, %#v", body.Batch.Kind, len(body.Batch.Mailboxes), body.Batch.Capacity)
	}
	if elapsed >= server.WriteTimeout {
		t.Fatalf("maximum redemption elapsed = %v, want less than WriteTimeout %v", elapsed, server.WriteTimeout)
	}
}

func TestRunForcesHTTPClosedBeforeDependenciesAfterShutdownTimeout(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	server.shutdownError = errors.New("https://private.example?token=shutdown-secret")
	app := &Application{
		handler:  http.NotFoundHandler(),
		database: &fakeCloser{name: "database-close", record: record},
		cache:    &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 20*time.Millisecond) }()
	<-server.started
	cancel()
	err := <-result
	if err == nil || strings.Contains(err.Error(), "private.example") || strings.Contains(err.Error(), "shutdown-secret") {
		t.Fatalf("shutdown error = %v", err)
	}

	want := []string{"http-shutdown-start", "http-force-close", "database-close", "redis-close"}
	if got := record.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("forced shutdown order = %v, want %v", got, want)
	}
}

func TestRunSanitizesListenAndDependencyCloseErrors(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	server.listenError = errors.New("listen https://user:server-secret@private.example")
	app := &Application{
		handler: http.NotFoundHandler(),
		database: &fakeCloser{
			name: "database-close", record: record,
			err: errors.New("libsql://user:database-secret@private.example"),
		},
		cache: &fakeCloser{
			name: "redis-close", record: record,
			err: errors.New("rediss://user:redis-secret@private.example"),
		},
	}
	err := app.run(context.Background(), server, time.Second)
	if err == nil {
		t.Fatal("run returned nil after listener failure")
	}
	for _, secret := range []string{"private.example", "server-secret", "database-secret", "redis-secret"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("run error disclosed %q: %v", secret, err)
		}
	}
	if got := record.snapshot(); strings.Join(got, ",") != "database-close,redis-close" {
		t.Fatalf("listener failure close order = %v", got)
	}
}

func TestRunBoundsForceCloseAndLeavesDependenciesOpenUntilHTTPStops(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	server.blockShutdown = true
	server.blockClose = true
	app := &Application{
		handler:  http.NotFoundHandler(),
		database: &fakeCloser{name: "database-close", record: record},
		cache:    &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 20*time.Millisecond) }()
	<-server.started
	cancel()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "shutdown") {
			t.Fatalf("bounded shutdown error = %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Run exceeded its shutdown bound while force close was blocked")
	}
	if got := record.snapshot(); strings.Join(got, ",") != "http-shutdown-start,http-force-close" {
		t.Fatalf("blocked HTTP shutdown events = %v", got)
	}
}

func TestRunBoundsDependencyCloseAndPreservesDatabaseBeforeRedisOrder(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	app := &Application{
		handler: http.NotFoundHandler(),
		database: &fakeCloser{
			name: "database-close", record: record, block: make(chan struct{}),
		},
		cache: &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 20*time.Millisecond) }()
	<-server.started
	cancel()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "dependency") {
			t.Fatalf("bounded dependency error = %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Run exceeded its shutdown bound while database close was blocked")
	}
	want := []string{"http-shutdown-start", "http-shutdown-drained", "database-close"}
	if got := record.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("blocked dependency close events = %v, want %v", got, want)
	}
}

type maximumCapacityHTTPHarness struct {
	handler http.Handler
}

func newMaximumCapacityHTTPHarness(t *testing.T) maximumCapacityHTTPHarness {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "maximum-capacity-http.db"), "")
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
	for _, account := range []struct {
		id, password string
		role         domain.Role
	}{
		{id: "admin-1", password: "admin-password", role: domain.RoleAdmin},
		{id: "user-1", password: "user-password", role: domain.RoleUser},
	} {
		hash, err := domain.Hash(account.password)
		if err != nil {
			t.Fatal(err)
		}
		if _, created, err := database.CreateUserIfAbsent(context.Background(), domain.User{
			ID: account.id, Username: account.id, PasswordHash: hash, Role: account.role, CreatedAt: now,
		}); err != nil || !created {
			t.Fatalf("create user %q = %t, %v", account.id, created, err)
		}
	}
	protocol := service.ProtocolConfig{SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test"}
	batches, err := service.NewBatchService(database, timeSource, "mail.test", testQuotaPolicy, protocol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	codes, err := service.NewCodeService(database, timeSource, "mail.test", "maximum-capacity-http-pepper", testQuotaPolicy, protocol)
	if err != nil {
		t.Fatal(err)
	}
	capacity, err := service.NewCapacityService(database, timeSource, "mail.test", "maximum-capacity-http-pepper", testQuotaPolicy, protocol)
	if err != nil {
		t.Fatal(err)
	}
	sessions := &maximumCapacitySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, timeSource, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return maximumCapacityHTTPHarness{handler: httpapi.NewRouter(auth, batches, codes, capacity, nil, sessions, httpapi.Config{
		AppEnv: "production", PublicOrigin: "https://control.mail.test",
		SessionSecret: "maximum-capacity-http-session-secret", SecureCookies: true,
	})}
}

func maximumCapacityCSRFCookie(t *testing.T, client *http.Client, baseURL string) *http.Cookie {
	t.Helper()
	response, err := client.Get(baseURL + "/api/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	for _, cookie := range response.Cookies() {
		if cookie.Name == httpapi.CSRFCookieName {
			return cookie
		}
	}
	t.Fatalf("CSRF cookie missing from response")
	return nil
}

func maximumCapacityLogin(t *testing.T, client *http.Client, baseURL string, csrf *http.Cookie, username, password string) *http.Cookie {
	t.Helper()
	response := maximumCapacityJSONRequest(t, client, baseURL, []*http.Cookie{csrf}, http.MethodPost, "/api/v1/session", map[string]any{"username": username, "password": password})
	if response.StatusCode != http.StatusNoContent {
		body := maximumCapacityResponseBody(t, response)
		t.Fatalf("login %q status = %d, body = %s", username, response.StatusCode, body)
	}
	defer response.Body.Close()
	for _, cookie := range response.Cookies() {
		if cookie.Name == httpapi.SessionCookieName {
			return cookie
		}
	}
	t.Fatalf("session cookie missing for %q", username)
	return nil
}

func maximumCapacityGenerateCodes(t *testing.T, client *http.Client, baseURL string, cookies []*http.Cookie, count int) []string {
	t.Helper()
	response := maximumCapacityJSONRequest(t, client, baseURL, cookies, http.MethodPost, "/api/v1/admin/activation-codes", map[string]any{"count": count})
	if response.StatusCode != http.StatusCreated {
		body := maximumCapacityResponseBody(t, response)
		t.Fatalf("generate codes status = %d, body = %s", response.StatusCode, body)
	}
	defer response.Body.Close()
	var body struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Codes) != count {
		t.Fatalf("generated codes = %d, want %d", len(body.Codes), count)
	}
	codes := make([]string, count)
	for index, code := range body.Codes {
		codes[index] = code.Code
	}
	return codes
}

func maximumCapacityJSONRequest(t *testing.T, client *http.Client, baseURL string, cookies []*http.Cookie, method, path string, input any) *http.Response {
	t.Helper()
	payload, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(method, baseURL+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://control.mail.test")
	for _, cookie := range cookies {
		request.AddCookie(cookie)
		if cookie.Name == httpapi.CSRFCookieName {
			request.Header.Set(httpapi.CSRFHeaderName, cookie.Value)
		}
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func maximumCapacityResponseBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

type maximumCapacitySessions struct {
	mu       sync.Mutex
	values   map[string]string
	counters map[string]int64
}

func (s *maximumCapacitySessions) PutSession(_ context.Context, tokenHash, userID string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[tokenHash] = userID
	return nil
}

func (s *maximumCapacitySessions) GetSession(_ context.Context, tokenHash string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	userID, ok := s.values[tokenHash]
	if !ok {
		return "", cache.ErrNotFound
	}
	return userID, nil
}

func (s *maximumCapacitySessions) DeleteSession(_ context.Context, tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, tokenHash)
	return nil
}

func (s *maximumCapacitySessions) Increment(_ context.Context, key string, _ time.Duration) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counters[key]++
	return s.counters[key], nil
}

type fakeHTTPServer struct {
	record           *eventRecord
	started          chan struct{}
	stopped          chan struct{}
	stopOnce         sync.Once
	listenError      error
	shutdownError    error
	blockShutdown    bool
	blockClose       bool
	shutdownDeadline time.Time
}

func newFakeHTTPServer(record *eventRecord) *fakeHTTPServer {
	return &fakeHTTPServer{record: record, started: make(chan struct{}), stopped: make(chan struct{})}
}

func (s *fakeHTTPServer) ListenAndServe() error {
	close(s.started)
	if s.listenError != nil {
		return s.listenError
	}
	<-s.stopped
	return http.ErrServerClosed
}

func (s *fakeHTTPServer) Shutdown(ctx context.Context) error {
	s.record.add("http-shutdown-start")
	s.shutdownDeadline, _ = ctx.Deadline()
	if s.blockShutdown {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.shutdownError != nil {
		return s.shutdownError
	}
	s.record.add("http-shutdown-drained")
	s.stopOnce.Do(func() { close(s.stopped) })
	return nil
}

func (s *fakeHTTPServer) Close() error {
	s.record.add("http-force-close")
	if s.blockClose {
		select {}
	}
	s.stopOnce.Do(func() { close(s.stopped) })
	return nil
}

type fakeCloser struct {
	name   string
	record *eventRecord
	err    error
	block  chan struct{}
}

func (c *fakeCloser) Close() error {
	c.record.add(c.name)
	if c.block != nil {
		<-c.block
	}
	return c.err
}

type eventRecord struct {
	mu     sync.Mutex
	events []string
}

func (r *eventRecord) add(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *eventRecord) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

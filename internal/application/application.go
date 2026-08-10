// Package application assembles and owns the control-plane process resources.
package application

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gosmtp "github.com/emersion/go-smtp"
	rediscache "github.com/limao/mailcrate/internal/cache/redis"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/config"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/httpapi"
	"github.com/limao/mailcrate/internal/mail"
	"github.com/limao/mailcrate/internal/metrics"
	imapserver "github.com/limao/mailcrate/internal/protocol/imapserver"
	"github.com/limao/mailcrate/internal/protocol/limits"
	smtpserver "github.com/limao/mailcrate/internal/protocol/smtpserver"
	"github.com/limao/mailcrate/internal/service"
	"github.com/limao/mailcrate/internal/store/libsql"
)

// Application owns the HTTP handler and the durable and ephemeral clients it
// depends on. Construction succeeds only after migrations and bootstrap do.
type Application struct {
	handler            http.Handler
	database           resourceCloser
	cache              resourceCloser
	smtp               *smtpserver.Server
	imap               *imapserver.Server
	imapAddr           string
	protocolTLS        bool
	smtpMaxConnections int
	imapMaxConnections int
	cleanup            func(context.Context)
	reconcile          func(context.Context)
	metrics            *metrics.Metrics
	stats              *service.StatsService

	closeOnce sync.Once
	closeErr  error
}

type resourceCloser interface {
	Close() error
}

type httpServer interface {
	ListenAndServe() error
	Shutdown(context.Context) error
	Close() error
}

const capacityWriteTimeout = 90 * time.Second

// New constructs the complete control-plane application without opening an
// HTTP listener, allowing integration tests to exercise the production graph.
func New(ctx context.Context, configuration config.Config) (*Application, error) {
	database, err := libsql.Open(ctx, configuration.TursoURL, configuration.TursoAuthToken)
	if err != nil {
		return nil, fmt.Errorf("open database dependency")
	}
	sessionCache, err := rediscache.New(configuration.RedisURL)
	if err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("open cache dependency")
	}
	fail := func(err error) (*Application, error) {
		_ = database.Close()
		_ = sessionCache.Close()
		return nil, err
	}
	static, err := httpapi.NewSPAHandler(configuration.WebDistDir)
	if err != nil {
		return fail(fmt.Errorf("load static web bundle"))
	}

	timeSource := clock.System{}
	if err := service.Bootstrap(ctx, database, bootstrapConfig(configuration), timeSource); err != nil {
		return fail(fmt.Errorf("bootstrap accounts"))
	}
	auth, err := service.NewAuthService(database, sessionCache, timeSource, 24*time.Hour)
	if err != nil {
		return fail(fmt.Errorf("construct authentication service"))
	}
	githubOAuth, err := service.NewGithubOAuth(auth, sessionCache, service.GithubOAuthConfig{
		ClientID:     configuration.GithubClientID,
		ClientSecret: configuration.GithubClientSecret,
		RedirectURI:  strings.TrimSuffix(configuration.PublicOrigin, "/") + "/api/v1/auth/github/callback",
	}, timeSource)
	if err != nil {
		return fail(fmt.Errorf("construct github oauth service"))
	}
	totps, err := service.NewTOTPService(database, database, timeSource)
	if err != nil {
		return fail(fmt.Errorf("construct totp service"))
	}
	auth.WithTOTP(totps)
	audit, err := service.NewAuditService(database, database, timeSource)
	if err != nil {
		return fail(fmt.Errorf("construct audit service"))
	}
	auth.WithAudit(audit)
	totps.WithAudit(audit)
	protocol := service.ProtocolConfig{
		SMTPHostname: configuration.SMTPHostname, IMAPHostname: configuration.IMAPHostname,
		SMTPPort: configuration.SMTPPort, IMAPPort: configuration.IMAPPort,
	}
	quotaPolicy := domain.QuotaPolicy{
		MailboxHourlyBase:    configuration.MailboxHourlyBase,
		MailboxDailyUnitBase: configuration.MailboxDailyUnitBase,
		MaxSendingMultiplier: configuration.MaxSendingMultiplier,
	}
	batches, err := service.NewBatchService(database, timeSource, configuration.MailDomain, quotaPolicy, protocol)
	if err != nil {
		return fail(fmt.Errorf("construct batch service"))
	}
	batches.WithAudit(audit)
	codes, err := service.NewCodeService(database, timeSource, configuration.MailDomain, configuration.ActivationCodePepper, quotaPolicy, protocol)
	if err != nil {
		return fail(fmt.Errorf("construct activation service"))
	}
	codes.WithAudit(audit)
	capacity, err := service.NewCapacityService(database, timeSource, configuration.MailDomain, configuration.ActivationCodePepper, quotaPolicy, protocol)
	if err != nil {
		return fail(fmt.Errorf("construct capacity service"))
	}
	capacity.WithAudit(audit)
	statsService, err := service.NewStatsService(database, sessionCache, configuration.AdminStatsInterval, statsDataDir(configuration.TursoURL))
	if err != nil {
		return fail(fmt.Errorf("construct stats service"))
	}
	mailService := mail.NewService(database, sessionCache, timeSource.Now, quotaPolicy)
	smtpProtocol := smtpserver.NewServer(mailService)
	imapProtocol := imapserver.NewServer(mailService, database)
	smtpProtocol.Addr = configuration.SMTPAddr
	smtpProtocol.Domain = configuration.SMTPHostname
	smtpProtocol.MaxMessageBytes = 16 * 1024
	smtpProtocol.MaxRecipients = 4
	smtpProtocol.ReadTimeout = 5 * time.Minute
	smtpProtocol.WriteTimeout = 5 * time.Minute
	imapProtocol.AutoLogout = 30 * time.Minute
	imapProtocol.MaxLiteralSize = 16 * 1024
	protocolTLS, err := configureProtocolTLS(configuration, smtpProtocol, imapProtocol)
	if err != nil {
		return fail(err)
	}
	admins, err := service.NewAdminService(database, timeSource)
	if err != nil {
		return fail(fmt.Errorf("construct administration service"))
	}
	registry := metrics.New()

	handler := httpapi.NewRouter(auth, batches, codes, capacity, admins, sessionCache, httpapi.Config{
		AppEnv: configuration.AppEnv, PublicOrigin: configuration.PublicOrigin,
		SessionSecret: configuration.SessionSecret, SecureCookies: configuration.AppEnv == "production",
		TOTP: totps, Audit: audit, Metrics: registry,
		DatabaseReadiness: database, RedisReadiness: sessionCache,
		Stats: statsService, Github: githubOAuth, Static: static,
	})
	return &Application{handler: handler, database: database, cache: sessionCache,
		smtp: smtpProtocol, imap: imapProtocol, imapAddr: configuration.IMAPAddr,
		protocolTLS: protocolTLS, smtpMaxConnections: configuration.SMTPMaxConnections,
		imapMaxConnections: configuration.IMAPMaxConnections,
		cleanup:            newBatchCleanupWorker(database, timeSource.Now, time.Minute),
		reconcile:          newQuotaReconcilerWorker(mailService, 5*time.Minute),
		metrics:            registry, stats: statsService}, nil
}

func statsDataDir(tursoURL string) string {
	if !strings.HasPrefix(tursoURL, "file:") {
		return "."
	}
	path := strings.TrimPrefix(tursoURL, "file:")
	if index := strings.IndexByte(path, '?'); index >= 0 {
		path = path[:index]
	}
	if path == "" {
		return "."
	}
	return filepath.Dir(path)
}

// configureProtocolTLS enables TLS on both protocol servers whenever
// certificate material is configured, regardless of the environment, and
// allows unencrypted authentication only when no certificate material is
// present. It reports whether the IMAP listener must serve implicit TLS.
func configureProtocolTLS(configuration config.Config, smtp *smtpserver.Server, imap *imapserver.Server) (bool, error) {
	if configuration.ProtocolTLSCert == "" && configuration.ProtocolTLSKey == "" {
		smtp.AllowInsecureAuth = true
		imap.AllowInsecureAuth = true
		return false, nil
	}
	cert, certErr := tls.LoadX509KeyPair(configuration.ProtocolTLSCert, configuration.ProtocolTLSKey)
	if certErr != nil {
		return false, fmt.Errorf("load protocol TLS certificate")
	}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	smtp.TLSConfig = tlsConfig
	imap.TLSConfig = tlsConfig
	return true, nil
}

// Handler returns the fully configured production HTTP boundary.
func (a *Application) Handler() http.Handler { return a.handler }

// Run serves HTTP until the process context is canceled or the listener
// fails. Dependency clients are closed only after HTTP has drained or has been
// forcibly closed.
func (a *Application) Run(ctx context.Context, address string, shutdownTimeout time.Duration) error {
	go func() {
		err := a.serveSMTP()
		if err != nil && !errors.Is(err, gosmtp.ErrServerClosed) {
			log.Printf("SMTP server stopped: %v", err)
		}
	}()
	go func() {
		if err := a.serveIMAP(); err != nil {
			log.Printf("IMAP server stopped: %v", err)
		}
	}()
	if a.cleanup != nil {
		go a.cleanup(ctx)
	}
	if a.reconcile != nil {
		go a.reconcile(ctx)
	}
	if a.stats != nil {
		go a.stats.Run(ctx)
	}
	return a.run(ctx, newHTTPServer(a.handler, address), shutdownTimeout)
}

// serveSMTP listens on the configured address with a per-process connection
// cap and hands accepted connections to the SMTP server.
func (a *Application) serveSMTP() error {
	raw, err := net.Listen("tcp", a.smtp.Addr)
	if err != nil {
		return err
	}
	listener := limits.NewListener(raw, a.smtpMaxConnections, func(conn net.Conn) {
		if a.metrics != nil {
			a.metrics.Inc("mailcrate_smtp_connections_rejected_total")
		}
		rejectSMTPConnection(conn)
	})
	if a.metrics != nil {
		listener = a.metrics.TrackListener(listener, "mailcrate_smtp_connections_total", "mailcrate_smtp_active_connections")
	}
	return a.smtp.Serve(listener)
}

// serveIMAP listens on the configured address with a per-process connection
// cap, serving implicit TLS when protocol TLS is enabled.
func (a *Application) serveIMAP() error {
	raw, err := net.Listen("tcp", a.imapAddr)
	if err != nil {
		return err
	}
	listener := limits.NewListener(raw, a.imapMaxConnections, func(conn net.Conn) {
		if a.metrics != nil {
			a.metrics.Inc("mailcrate_imap_connections_rejected_total")
		}
		_ = conn.Close()
	})
	if a.metrics != nil {
		listener = a.metrics.TrackListener(listener, "mailcrate_imap_connections_total", "mailcrate_imap_active_connections")
	}
	if a.protocolTLS {
		listener = tls.NewListener(listener, a.imap.TLSConfig)
	}
	return a.imap.Serve(listener)
}

func rejectSMTPConnection(conn net.Conn) {
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = conn.Write([]byte("421 4.7.0 Too many connections\r\n"))
}

type maintenanceStore interface {
	CleanupExpiredBatches(context.Context, time.Time, int) (int, error)
	CleanupExpiredMailboxes(context.Context, time.Time, int) (int, error)
	PruneAuditEvents(context.Context, time.Time) (int, error)
}

// newBatchCleanupWorker returns a function that periodically deletes expired
// batches until the context is canceled. It runs once immediately, then on
// every interval.
func newBatchCleanupWorker(cleaner maintenanceStore, now func() time.Time, interval time.Duration) func(context.Context) {
	if now == nil {
		now = time.Now
	}
	if interval <= 0 {
		interval = time.Minute
	}
	return func(ctx context.Context) {
		runPeriodically(ctx, interval, func(ctx context.Context) {
			if _, err := cleaner.CleanupExpiredBatches(ctx, now().UTC(), 50); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("batch cleanup: %v", err)
			}
			if _, err := cleaner.CleanupExpiredMailboxes(ctx, now().UTC(), 200); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("mailbox cleanup: %v", err)
			}
			if _, err := cleaner.PruneAuditEvents(ctx, now().UTC().Add(-90*24*time.Hour)); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("audit event prune: %v", err)
			}
		})
	}
}

type quotaReconciler interface {
	ReconcileQuota(context.Context) error
}

// newQuotaReconcilerWorker returns a function that periodically lowers quota
// counters to database usage until the context is canceled. It runs once
// immediately, then on every interval.
func newQuotaReconcilerWorker(reconciler quotaReconciler, interval time.Duration) func(context.Context) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	return func(ctx context.Context) {
		runPeriodically(ctx, interval, func(ctx context.Context) {
			if err := reconciler.ReconcileQuota(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("quota reconciliation: %v", err)
			}
		})
	}
}

func runPeriodically(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			fn(ctx)
			timer.Reset(interval)
		}
	}
}

func newHTTPServer(handler http.Handler, address string) *http.Server {
	return &http.Server{
		Addr: address, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: capacityWriteTimeout, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
}

func (a *Application) run(ctx context.Context, server httpServer, shutdownTimeout time.Duration) error {
	if shutdownTimeout <= 0 {
		shutdownTimeout = 15 * time.Second
	}
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.ListenAndServe() }()

	select {
	case serveErr := <-serveResult:
		shutdownContext, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		closeErr, closed := closeWithin(shutdownContext, a.Close)
		var result []error
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			result = append(result, errors.New("HTTP server failed"))
		}
		if !closed {
			result = append(result, errors.New("dependency shutdown timed out"))
		} else if closeErr != nil {
			result = append(result, closeErr)
		}
		return errors.Join(result...)
	case <-ctx.Done():
		shutdownContext, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		var result []error
		gracefulContext, cancelGraceful := context.WithTimeout(shutdownContext, shutdownTimeout/2)
		shutdownErr, shutdownFinished := closeWithin(gracefulContext, func() error {
			return server.Shutdown(gracefulContext)
		})
		cancelGraceful()
		httpStopped := shutdownFinished && shutdownErr == nil
		if !httpStopped {
			result = append(result, errors.New("HTTP shutdown failed"))
			closeErr, closeFinished := closeWithin(shutdownContext, server.Close)
			if closeFinished && closeErr == nil {
				httpStopped = true
			} else {
				result = append(result, errors.New("HTTP force close failed"))
			}
		}
		if !httpStopped {
			select {
			case serveErr := <-serveResult:
				httpStopped = true
				if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
					result = append(result, errors.New("HTTP server failed"))
				}
			case <-shutdownContext.Done():
			}
		}
		if httpStopped {
			closeErr, closed := closeWithin(shutdownContext, a.Close)
			if !closed {
				result = append(result, errors.New("dependency shutdown timed out"))
			} else if closeErr != nil {
				result = append(result, closeErr)
			}
		}
		return errors.Join(result...)
	}
}

func closeWithin(ctx context.Context, close func() error) (error, bool) {
	result := make(chan error, 1)
	go func() { result <- close() }()
	select {
	case err := <-result:
		return err, true
	case <-ctx.Done():
		return nil, false
	}
}

// Close releases the database before Redis and is safe to call more than once.
func (a *Application) Close() error {
	a.closeOnce.Do(func() {
		var result []error
		if a.smtp != nil {
			if err := a.smtp.Close(); err != nil && !errors.Is(err, gosmtp.ErrServerClosed) {
				result = append(result, errors.New("SMTP shutdown failed"))
			}
		}
		if a.imap != nil {
			if err := a.imap.Close(); err != nil {
				result = append(result, errors.New("IMAP shutdown failed"))
			}
		}
		if err := a.database.Close(); err != nil {
			result = append(result, errors.New("database shutdown failed"))
		}
		if err := a.cache.Close(); err != nil {
			result = append(result, errors.New("cache shutdown failed"))
		}
		a.closeErr = errors.Join(result...)
	})
	return a.closeErr
}

func bootstrapConfig(configuration config.Config) service.BootstrapConfig {
	users := make([]service.BootstrapCredential, len(configuration.BootstrapUsers))
	for index, user := range configuration.BootstrapUsers {
		users[index] = service.BootstrapCredential{Username: user.Username, Password: user.Password}
	}
	return service.BootstrapConfig{
		Admin: service.BootstrapCredential{
			Username: configuration.BootstrapAdmin.Username,
			Password: configuration.BootstrapAdmin.Password,
		},
		Users: users,
	}
}

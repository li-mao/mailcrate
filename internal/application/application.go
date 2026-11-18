// Package application 组装并管理控制面进程资源。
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
	"github.com/limao/mailcrate/internal/authgate"
	rediscache "github.com/limao/mailcrate/internal/cache/redis"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/config"
	"github.com/limao/mailcrate/internal/deliveryqueue"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/httpapi"
	"github.com/limao/mailcrate/internal/mail"
	"github.com/limao/mailcrate/internal/metrics"
	imapserver "github.com/limao/mailcrate/internal/protocol/imapserver"
	"github.com/limao/mailcrate/internal/protocol/limits"
	smtpserver "github.com/limao/mailcrate/internal/protocol/smtpserver"
	quotareconcile "github.com/limao/mailcrate/internal/quota"
	"github.com/limao/mailcrate/internal/service"
	"github.com/limao/mailcrate/internal/store/libsql"
)

// Application 持有 HTTP 处理器及其依赖的持久化与临时客户端。只有迁移和
// bootstrap 成功之后，构造才会成功。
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
	messageCleanup     func(context.Context)
	deliveryWorker     func(context.Context)
	deliveryQueue      *deliveryqueue.RedisQueue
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

// New 构造完整的控制面应用，但不打开 HTTP 监听，从而让集成测试可以驱动
// 生产依赖图。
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
	authGate := authgate.New(authgate.DefaultLimit)
	auth, err := service.NewAuthService(database, sessionCache, timeSource, 24*time.Hour, authGate)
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
	mailService := mail.NewService(database, sessionCache, timeSource.Now, quotaPolicy, authGate)
	var deliveryWorker func(context.Context)
	var deliveryQueue *deliveryqueue.RedisQueue
	if configuration.DeliveryQueueEnabled {
		queue := deliveryqueue.NewRedis(sessionCache.Client())
		deliveryQueue = queue
		mailService.WithDeliveryQueue(queue)
		deliveryWorker = func(ctx context.Context) {
			if err := queue.Consume(ctx, mailService.ProcessQueuedDelivery); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("delivery queue consumer: %v", err)
			}
		}
	}
	quotaReconciler, err := quotareconcile.NewReconciler(database, sessionCache, timeSource.Now)
	if err != nil {
		return fail(fmt.Errorf("construct quota reconciler"))
	}
	smtpProtocol := smtpserver.NewServer(mailService)
	smtpProtocol.Addr = configuration.SMTPAddr
	smtpProtocol.Domain = configuration.SMTPHostname
	smtpProtocol.MaxMessageBytes = 16 * 1024
	smtpProtocol.ReadTimeout = 5 * time.Minute
	smtpProtocol.WriteTimeout = 5 * time.Minute
	protocolTLS, protocolTLSConfig, err := configureProtocolTLS(configuration, smtpProtocol)
	if err != nil {
		return fail(err)
	}
	imapProtocol := imapserver.NewServer(mailService, database, protocolTLSConfig)
	admins, err := service.NewAdminService(database, timeSource, quotaPolicy)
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
		cleanup:            newBatchCleanupWorker(database, timeSource.Now, configuration.CleanupInterval),
		messageCleanup:     newMessageCleanupWorker(database, timeSource.Now, configuration.CleanupInterval),
		deliveryWorker:     deliveryWorker,
		deliveryQueue:      deliveryQueue,
		reconcile:          newQuotaReconcilerWorker(quotaReconciler, configuration.QuotaReconcileInterval),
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

// configureProtocolTLS 只要配置了证书材料，就不论环境如何为 SMTP 启用 TLS；
// 只有未配置证书材料时才允许明文认证。返回值表示 IMAP 监听是否必须提供
// 隐式 TLS，以及 IMAP 服务器构造所需的 TLS 配置。
func configureProtocolTLS(configuration config.Config, smtp *smtpserver.Server) (bool, *tls.Config, error) {
	if configuration.ProtocolTLSCert == "" && configuration.ProtocolTLSKey == "" {
		smtp.AllowInsecureAuth = true
		return false, nil, nil
	}
	cert, certErr := tls.LoadX509KeyPair(configuration.ProtocolTLSCert, configuration.ProtocolTLSKey)
	if certErr != nil {
		return false, nil, fmt.Errorf("load protocol TLS certificate")
	}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	smtp.TLSConfig = tlsConfig
	return true, tlsConfig, nil
}

// Handler 返回配置完整的生产 HTTP 边界。
func (a *Application) Handler() http.Handler { return a.handler }

// Run 提供 HTTP 服务，直到进程上下文被取消或监听失败。依赖客户端只有在
// HTTP 已排空或被强制关闭后才会被关闭。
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
	if a.messageCleanup != nil {
		go a.messageCleanup(ctx)
	}
	if a.deliveryWorker != nil {
		go a.deliveryWorker(ctx)
	}
	if a.reconcile != nil {
		go a.reconcile(ctx)
	}
	if a.stats != nil {
		go a.stats.Run(ctx)
	}
	return a.run(ctx, newHTTPServer(a.handler, address), shutdownTimeout)
}

// serveSMTP 在配置的地址上监听，带进程级连接上限，并把已接受的连接交给
// SMTP 服务器。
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

// serveIMAP 在配置的地址上监听，带进程级连接上限；启用协议 TLS 时提供
// 隐式 TLS。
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
	CleanupExpiredMessages(context.Context, time.Time) (int, error)
	PruneAuditEvents(context.Context, time.Time) (int, error)
}

// messageRetention 固定为 7 天；清理粒度沿用 CLEANUP_INTERVAL（默认 30m）。
const messageRetention = 168 * time.Hour

// newBatchCleanupWorker 返回一个周期删除过期批次直到上下文取消的函数。
// 它先立即执行一次，之后按固定间隔执行。
func newBatchCleanupWorker(cleaner maintenanceStore, now func() time.Time, interval time.Duration) func(context.Context) {
	if now == nil {
		now = time.Now
	}
	if interval <= 0 {
		interval = 30 * time.Minute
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

// newMessageCleanupWorker 每 30 分钟删除早于 168 小时的邮件。每轮只执行一条
// 带索引的 DELETE；没有过期邮件时，成本仍是一次数据库查询。
func newMessageCleanupWorker(cleaner maintenanceStore, now func() time.Time, interval time.Duration) func(context.Context) {
	if now == nil {
		now = time.Now
	}
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	return func(ctx context.Context) {
		runPeriodically(ctx, interval, func(ctx context.Context) {
			if _, err := cleaner.CleanupExpiredMessages(ctx, now().UTC().Add(-messageRetention)); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("message cleanup: %v", err)
			}
		})
	}
}

type quotaReconciler interface {
	ReconcileQuota(context.Context) error
}

// newQuotaReconcilerWorker 返回一个周期将配额计数器降低到数据库用量直到
// 上下文取消的函数。它先立即执行一次，之后按固定间隔执行。
func newQuotaReconcilerWorker(reconciler quotaReconciler, interval time.Duration) func(context.Context) {
	if interval <= 0 {
		interval = 30 * time.Minute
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

// Close 先释放数据库再释放 Redis，并且可以安全地多次调用。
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
		if a.deliveryQueue != nil {
			if err := a.deliveryQueue.Close(); err != nil {
				result = append(result, errors.New("delivery queue shutdown failed"))
			}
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

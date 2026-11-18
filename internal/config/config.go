// Package config 从环境变量加载服务配置。
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 包含控制面所需的全部进程配置。
type Config struct {
	AppEnv                 string
	HTTPAddr               string
	WebDistDir             string
	PublicOrigin           string
	MailDomain             string
	SMTPHostname           string
	IMAPHostname           string
	SMTPAddr               string
	IMAPAddr               string
	SMTPPort               int
	IMAPPort               int
	SMTPMaxConnections     int
	IMAPMaxConnections     int
	MailboxHourlyBase      int
	MailboxDailyUnitBase   int
	MaxSendingMultiplier   int
	ProtocolTLSCert        string
	ProtocolTLSKey         string
	TursoURL               string
	TursoAuthToken         string
	RedisURL               string
	SessionSecret          string
	ActivationCodePepper   string
	AdminStatsInterval     time.Duration
	CleanupInterval        time.Duration
	QuotaReconcileInterval time.Duration
	DeliveryQueueEnabled   bool
	BootstrapAdmin         BootstrapUser
	BootstrapUsers         []BootstrapUser
	GithubClientID         string
	GithubClientSecret     string
}

// BootstrapUser 是服务首次初始化时创建的账号。
type BootstrapUser struct {
	Username string
	Password string
}

// Load 从环境读取配置。生产环境要求所有服务依赖，以及一个管理员加三个
// 用户 bootstrap 账号。
func Load() (Config, error) {
	appEnv, appEnvSet := os.LookupEnv("APP_ENV")
	if !appEnvSet {
		appEnv = "development"
	}

	config := Config{
		AppEnv:                 appEnv,
		HTTPAddr:               envOr("HTTP_ADDR", ":8080"),
		WebDistDir:             envOr("WEB_DIST_DIR", "web/dist"),
		PublicOrigin:           os.Getenv("PUBLIC_ORIGIN"),
		MailDomain:             os.Getenv("MAIL_DOMAIN"),
		SMTPHostname:           os.Getenv("SMTP_HOSTNAME"),
		IMAPHostname:           os.Getenv("IMAP_HOSTNAME"),
		SMTPAddr:               envOr("SMTP_ADDR", ":2525"),
		IMAPAddr:               envOr("IMAP_ADDR", ":1143"),
		SMTPPort:               envIntOr("SMTP_PORT", 2525),
		IMAPPort:               envIntOr("IMAP_PORT", 1143),
		SMTPMaxConnections:     envIntOr("SMTP_MAX_CONNECTIONS", 32),
		IMAPMaxConnections:     envIntOr("IMAP_MAX_CONNECTIONS", 64),
		MailboxHourlyBase:      envIntOr("MAILBOX_HOURLY_BASE", 15),
		MailboxDailyUnitBase:   envIntOr("MAILBOX_DAILY_UNIT_BASE", 100),
		MaxSendingMultiplier:   envIntOr("MAX_SENDING_MULTIPLIER", 2),
		ProtocolTLSCert:        os.Getenv("PROTOCOL_TLS_CERT"),
		ProtocolTLSKey:         os.Getenv("PROTOCOL_TLS_KEY"),
		TursoURL:               os.Getenv("TURSO_URL"),
		TursoAuthToken:         os.Getenv("TURSO_AUTH_TOKEN"),
		RedisURL:               os.Getenv("REDIS_URL"),
		SessionSecret:          os.Getenv("SESSION_SECRET"),
		ActivationCodePepper:   os.Getenv("ACTIVATION_CODE_PEPPER"),
		AdminStatsInterval:     envDurationOr("ADMIN_STATS_INTERVAL", 30*time.Minute),
		CleanupInterval:        envDurationOr("CLEANUP_INTERVAL", 30*time.Minute),
		QuotaReconcileInterval: envDurationOr("QUOTA_RECONCILE_INTERVAL", 30*time.Minute),
		DeliveryQueueEnabled:   envBoolOr("DELIVERY_QUEUE_ENABLED", false),
		BootstrapAdmin:         bootstrapUser("BOOTSTRAP_ADMIN"),
		BootstrapUsers: []BootstrapUser{
			bootstrapUser("BOOTSTRAP_USER_1"),
			bootstrapUser("BOOTSTRAP_USER_2"),
			bootstrapUser("BOOTSTRAP_USER_3"),
		},
		GithubClientID:     os.Getenv("GITHUB_CLIENT_ID"),
		GithubClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
	}

	if err := validateAppEnv(config.AppEnv); err != nil {
		return Config{}, err
	}
	if config.MailboxHourlyBase < 1 || config.MailboxDailyUnitBase < 1 {
		return Config{}, fmt.Errorf("MAILBOX_HOURLY_BASE and MAILBOX_DAILY_UNIT_BASE must be positive")
	}
	if config.MaxSendingMultiplier < 1 || config.MaxSendingMultiplier > 2 {
		return Config{}, fmt.Errorf("MAX_SENDING_MULTIPLIER must be 1 or 2")
	}
	if config.AppEnv == "development" {
		return config, nil
	}

	if err := validateProduction(config); err != nil {
		return Config{}, err
	}
	return config, nil
}

func validateProduction(config Config) error {
	if strings.TrimSpace(config.SessionSecret) == "" {
		return fmt.Errorf("SESSION_SECRET is required in production")
	}
	if strings.TrimSpace(config.ActivationCodePepper) == "" {
		return fmt.Errorf("ACTIVATION_CODE_PEPPER is required in production")
	}

	if err := validateOrigin(config.PublicOrigin); err != nil {
		return err
	}
	if err := validateMailDomain(config.MailDomain); err != nil {
		return err
	}
	if err := validateProtocolHostname("SMTP_HOSTNAME", config.SMTPHostname); err != nil {
		return err
	}
	if err := validateProtocolHostname("IMAP_HOSTNAME", config.IMAPHostname); err != nil {
		return err
	}
	if strings.TrimSpace(config.SMTPAddr) == "" || strings.TrimSpace(config.IMAPAddr) == "" {
		return fmt.Errorf("SMTP_ADDR and IMAP_ADDR are required")
	}
	if config.SMTPPort < 1 || config.SMTPPort > 65535 || config.IMAPPort < 1 || config.IMAPPort > 65535 {
		return fmt.Errorf("SMTP_PORT and IMAP_PORT must be between 1 and 65535")
	}
	if err := validateConnectionLimits(config); err != nil {
		return err
	}
	if strings.TrimSpace(config.ProtocolTLSCert) == "" || strings.TrimSpace(config.ProtocolTLSKey) == "" {
		return fmt.Errorf("PROTOCOL_TLS_CERT and PROTOCOL_TLS_KEY are required in production")
	}
	if err := validateTursoURL(config.TursoURL); err != nil {
		return err
	}
	if err := validateRedisURL(config.RedisURL); err != nil {
		return err
	}
	if err := validateGithubOAuth(config); err != nil {
		return err
	}

	for _, value := range []struct {
		name  string
		value string
	}{
		{"TURSO_AUTH_TOKEN", config.TursoAuthToken},
	} {
		if strings.TrimSpace(value.value) == "" {
			return fmt.Errorf("%s is required in production", value.name)
		}
	}

	return validateBootstrapAccounts(config)
}

func validateGithubOAuth(config Config) error {
	if (config.GithubClientID == "") != (config.GithubClientSecret == "") {
		return fmt.Errorf("GITHUB_CLIENT_ID and GITHUB_CLIENT_SECRET must be set together")
	}
	return nil
}

// ValidateServer 检查可执行文件使用的依赖。Load 为库工具保留宽松的开发
// 配置；而服务器在缺少必需本地设置时，会在尝试连接数据库或 Redis 之前
// 失败。
func ValidateServer(config Config) error {
	if err := validateAppEnv(config.AppEnv); err != nil {
		return err
	}
	if config.AppEnv == "production" {
		return validateProduction(config)
	}
	if strings.TrimSpace(config.HTTPAddr) == "" {
		return fmt.Errorf("HTTP_ADDR is required to start the server")
	}
	if strings.TrimSpace(config.SMTPAddr) == "" || strings.TrimSpace(config.IMAPAddr) == "" {
		return fmt.Errorf("SMTP_ADDR and IMAP_ADDR are required to start the server")
	}
	if config.SMTPPort < 1 || config.SMTPPort > 65535 || config.IMAPPort < 1 || config.IMAPPort > 65535 {
		return fmt.Errorf("SMTP_PORT and IMAP_PORT must be between 1 and 65535")
	}
	if err := validateConnectionLimits(config); err != nil {
		return err
	}
	if strings.TrimSpace(config.SessionSecret) == "" {
		return fmt.Errorf("SESSION_SECRET is required to start the server")
	}
	if strings.TrimSpace(config.ActivationCodePepper) == "" {
		return fmt.Errorf("ACTIVATION_CODE_PEPPER is required to start the server")
	}
	if err := validateDevelopmentOrigin(config.PublicOrigin); err != nil {
		return err
	}
	if err := validateMailDomain(config.MailDomain); err != nil {
		return err
	}
	if err := validateProtocolHostname("SMTP_HOSTNAME", config.SMTPHostname); err != nil {
		return err
	}
	if err := validateProtocolHostname("IMAP_HOSTNAME", config.IMAPHostname); err != nil {
		return err
	}
	if err := validateDevelopmentTursoURL(config.TursoURL); err != nil {
		return err
	}
	if err := validateDevelopmentRedisURL(config.RedisURL); err != nil {
		return err
	}
	return validateBootstrapAccounts(config)
}

func validateBootstrapAccounts(config Config) error {
	bootstrapUsers := append([]BootstrapUser{config.BootstrapAdmin}, config.BootstrapUsers...)
	if len(bootstrapUsers) != 4 {
		return fmt.Errorf("exactly four bootstrap users are required")
	}
	usernames := make(map[string]struct{}, len(bootstrapUsers))
	for index, user := range bootstrapUsers {
		prefix := "BOOTSTRAP_ADMIN"
		if index > 0 {
			prefix = fmt.Sprintf("BOOTSTRAP_USER_%d", index)
		}
		if err := validateBootstrapUser(prefix, user); err != nil {
			return err
		}
		normalizedUsername := normalizeUsername(user.Username)
		if _, exists := usernames[normalizedUsername]; exists {
			return fmt.Errorf("BOOTSTRAP usernames must be unique")
		}
		usernames[normalizedUsername] = struct{}{}
	}
	return nil
}

func validateAppEnv(appEnv string) error {
	if appEnv != "development" && appEnv != "production" {
		return fmt.Errorf("APP_ENV must be development or production")
	}
	return nil
}

func validateOrigin(origin string) error {
	if _, err := canonicalOrigin(origin, false); err != nil {
		return fmt.Errorf("PUBLIC_ORIGIN must be an absolute HTTPS origin in production")
	}
	return nil
}

func validateDevelopmentOrigin(origin string) error {
	if _, err := canonicalOrigin(origin, true); err != nil {
		return fmt.Errorf("PUBLIC_ORIGIN must be an absolute HTTP or HTTPS origin to start the development server")
	}
	return nil
}

func canonicalOrigin(origin string, allowHTTP bool) (string, error) {
	parsed, err := url.ParseRequestURI(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		return "", fmt.Errorf("invalid origin")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(allowHTTP && scheme == "http") {
		return "", fmt.Errorf("invalid origin scheme")
	}
	hostname := strings.ToLower(parsed.Hostname())
	if hostname == "" {
		return "", fmt.Errorf("invalid origin host")
	}
	port := parsed.Port()
	if port != "" {
		numericPort, err := strconv.ParseUint(port, 10, 16)
		if err != nil || numericPort == 0 || strconv.FormatUint(numericPort, 10) != port {
			return "", fmt.Errorf("origin port must be canonical and between 1 and 65535")
		}
		if (scheme == "https" && numericPort == 443) || (scheme == "http" && numericPort == 80) {
			return "", fmt.Errorf("origin contains a default port")
		}
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	canonical := scheme + "://" + host
	if origin != canonical {
		return "", fmt.Errorf("origin is not canonical")
	}
	return canonical, nil
}

func validateMailDomain(domain string) error {
	if domain == "" || strings.TrimSpace(domain) != domain || len(domain) > 253 || !strings.Contains(domain, ".") {
		return fmt.Errorf("MAIL_DOMAIN must be a valid mail domain in production")
	}

	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("MAIL_DOMAIN must be a valid mail domain in production")
		}
		for _, character := range label {
			if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '-') {
				return fmt.Errorf("MAIL_DOMAIN must be a valid mail domain in production")
			}
		}
	}
	return nil
}

func validateProtocolHostname(name, hostname string) error {
	if hostname == "" || strings.TrimSpace(hostname) != hostname || len(hostname) > 253 {
		return fmt.Errorf("%s must be a valid protocol hostname", name)
	}
	for _, label := range strings.Split(hostname, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("%s must be a valid protocol hostname", name)
		}
		for _, character := range label {
			if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '-') {
				return fmt.Errorf("%s must be a valid protocol hostname", name)
			}
		}
	}
	return nil
}

func validateTursoURL(rawURL string) error {
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || (parsed.Scheme != "libsql" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("TURSO_URL must be a libsql or HTTPS URL in production")
	}
	return nil
}

func validateRedisURL(rawURL string) error {
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || parsed.Scheme != "rediss" || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("REDIS_URL must be a rediss URL in production")
	}
	return nil
}

func validateDevelopmentTursoURL(rawURL string) error {
	parsed, err := url.ParseRequestURI(rawURL)
	if err == nil && parsed.Scheme == "file" && (parsed.Opaque != "" || parsed.Path != "") && parsed.RawQuery == "" && parsed.Fragment == "" {
		return nil
	}
	if err := validateTursoURL(rawURL); err != nil {
		return fmt.Errorf("TURSO_URL must be a file, libsql, or HTTPS URL to start the development server")
	}
	return nil
}

func validateDevelopmentRedisURL(rawURL string) error {
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || (parsed.Scheme != "redis" && parsed.Scheme != "rediss") || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("REDIS_URL must be a redis or rediss URL to start the development server")
	}
	return nil
}

func validateBootstrapUser(prefix string, user BootstrapUser) error {
	if strings.TrimSpace(user.Username) == "" {
		return fmt.Errorf("%s_USERNAME is required in production", prefix)
	}
	if strings.TrimSpace(user.Password) == "" {
		return fmt.Errorf("%s_PASSWORD is required in production", prefix)
	}
	return nil
}

func bootstrapUser(prefix string) BootstrapUser {
	return BootstrapUser{
		Username: normalizeUsername(os.Getenv(prefix + "_USERNAME")),
		Password: os.Getenv(prefix + "_PASSWORD"),
	}
}

func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envDurationOr(name string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func envBoolOr(name string, fallback bool) bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(name)))
	if value == "" {
		return fallback
	}
	return value == "1" || value == "true" || value == "yes" || value == "on"
}

func envIntOr(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return parsed
}

func validateConnectionLimits(config Config) error {
	if config.SMTPMaxConnections < 0 || config.SMTPMaxConnections > 1024 ||
		config.IMAPMaxConnections < 0 || config.IMAPMaxConnections > 1024 {
		return fmt.Errorf("SMTP_MAX_CONNECTIONS and IMAP_MAX_CONNECTIONS must be between 0 and 1024")
	}
	return nil
}

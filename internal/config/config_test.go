package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadReadsAdminStatsInterval(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("ADMIN_STATS_INTERVAL", "2m")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.AdminStatsInterval != 2*time.Minute {
		t.Fatalf("admin stats interval = %v, want 2m", config.AdminStatsInterval)
	}
}

func TestLoadDefaultsAdminStatsInterval(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.AdminStatsInterval != 30*time.Minute {
		t.Fatalf("default admin stats interval = %v, want 30m", config.AdminStatsInterval)
	}
}

func TestLoadReadsMaintenanceIntervals(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("CLEANUP_INTERVAL", "2h")
	t.Setenv("QUOTA_RECONCILE_INTERVAL", "45m")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.CleanupInterval != 2*time.Hour {
		t.Fatalf("cleanup interval = %v, want 2h", config.CleanupInterval)
	}
	if config.QuotaReconcileInterval != 45*time.Minute {
		t.Fatalf("quota reconcile interval = %v, want 45m", config.QuotaReconcileInterval)
	}
}

func TestLoadDefaultsMaintenanceIntervals(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("CLEANUP_INTERVAL", "")
	t.Setenv("QUOTA_RECONCILE_INTERVAL", "")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.CleanupInterval != 30*time.Minute {
		t.Fatalf("default cleanup interval = %v, want 30m", config.CleanupInterval)
	}
	if config.QuotaReconcileInterval != 30*time.Minute {
		t.Fatalf("default quota reconcile interval = %v, want 30m", config.QuotaReconcileInterval)
	}
}

func TestLoadRejectsMissingSecrets(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("SESSION_SECRET", "")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "SESSION_SECRET") {
		t.Fatalf("expected SESSION_SECRET error, got %v", err)
	}
}

func TestLoadDefaultsProtocolConnectionLimits(t *testing.T) {
	setValidEnv(t)
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.SMTPMaxConnections != 32 || config.IMAPMaxConnections != 64 {
		t.Fatalf("connection limits = %d/%d, want 32/64", config.SMTPMaxConnections, config.IMAPMaxConnections)
	}
}

func TestLoadReadsProtocolConnectionLimits(t *testing.T) {
	setValidEnv(t)
	t.Setenv("SMTP_MAX_CONNECTIONS", "8")
	t.Setenv("IMAP_MAX_CONNECTIONS", "16")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.SMTPMaxConnections != 8 || config.IMAPMaxConnections != 16 {
		t.Fatalf("connection limits = %d/%d, want 8/16", config.SMTPMaxConnections, config.IMAPMaxConnections)
	}
}

func TestLoadRejectsOutOfRangeProtocolConnectionLimits(t *testing.T) {
	setValidEnv(t)
	t.Setenv("SMTP_MAX_CONNECTIONS", "2048")
	if _, err := Load(); err == nil {
		t.Fatal("expected out-of-range SMTP connection limit to be rejected")
	}
}

func TestLoadRejectsMissingActivationCodePepper(t *testing.T) {
	setValidEnv(t)
	t.Setenv("ACTIVATION_CODE_PEPPER", "")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "ACTIVATION_CODE_PEPPER") {
		t.Fatalf("expected ACTIVATION_CODE_PEPPER error, got %v", err)
	}
}

func TestLoadRejectsIncompleteBootstrapAccounts(t *testing.T) {
	setValidEnv(t)
	t.Setenv("BOOTSTRAP_USER_3_PASSWORD", "")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "BOOTSTRAP_USER_3_PASSWORD") {
		t.Fatalf("expected BOOTSTRAP_USER_3_PASSWORD error, got %v", err)
	}
}

func TestLoadRejectsPublicOriginWithPath(t *testing.T) {
	setValidEnv(t)
	t.Setenv("PUBLIC_ORIGIN", "https://control.mail.example.com/console")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "PUBLIC_ORIGIN") {
		t.Fatalf("expected PUBLIC_ORIGIN error, got %v", err)
	}
}

func TestLoadRejectsNonCanonicalPublicOrigin(t *testing.T) {
	for _, origin := range []string{
		"https://control.mail.example.com/",
		"https://control.mail.example.com:443",
		"https://CONTROL.mail.example.com",
		"https://control.mail.example.com:00001",
	} {
		t.Run(origin, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("PUBLIC_ORIGIN", origin)

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "PUBLIC_ORIGIN") {
				t.Fatalf("expected canonical PUBLIC_ORIGIN error, got %v", err)
			}
		})
	}
}

func TestLoadValidatesPublicOriginPortRange(t *testing.T) {
	for _, test := range []struct {
		name    string
		origin  string
		wantErr bool
	}{
		{name: "zero", origin: "https://control.mail.example.com:0", wantErr: true},
		{name: "minimum", origin: "https://control.mail.example.com:1"},
		{name: "maximum", origin: "https://control.mail.example.com:65535"},
		{name: "above maximum", origin: "https://control.mail.example.com:65536", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("PUBLIC_ORIGIN", test.origin)
			_, err := Load()
			if test.wantErr && (err == nil || !strings.Contains(err.Error(), "PUBLIC_ORIGIN")) {
				t.Fatalf("expected PUBLIC_ORIGIN port error, got %v", err)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("valid PUBLIC_ORIGIN rejected: %v", err)
			}
		})
	}
}

func TestLoadRejectsUnknownAppEnv(t *testing.T) {
	for _, test := range []struct {
		name   string
		appEnv string
	}{
		{name: "empty", appEnv: ""},
		{name: "unknown", appEnv: "staging"},
		{name: "wrong case", appEnv: "Production"},
		{name: "trailing space", appEnv: "production "},
	} {
		t.Run(test.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv("APP_ENV", test.appEnv)

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "APP_ENV") {
				t.Fatalf("expected APP_ENV error, got %v", err)
			}
		})
	}
}

func TestLoadRejectsInvalidMailDomain(t *testing.T) {
	setValidEnv(t)
	t.Setenv("MAIL_DOMAIN", "mail_domain")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "MAIL_DOMAIN") {
		t.Fatalf("expected MAIL_DOMAIN error, got %v", err)
	}
}

func TestLoadRejectsInvalidServiceURLs(t *testing.T) {
	for _, test := range []struct {
		name  string
		key   string
		value string
	}{
		{name: "Turso", key: "TURSO_URL", value: "postgres://database.example.com"},
		{name: "Redis", key: "REDIS_URL", value: "https://cache.example.com"},
	} {
		t.Run(test.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(test.key, test.value)

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), test.key) {
				t.Fatalf("expected %s error, got %v", test.key, err)
			}
		})
	}
}

func TestLoadRejectsPlaintextRedisInProduction(t *testing.T) {
	setValidEnv(t)
	t.Setenv("REDIS_URL", "redis://cache.example.com:6379")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "REDIS_URL") {
		t.Fatalf("expected REDIS_URL TLS error, got %v", err)
	}
}

func TestLoadRejectsDuplicateNormalizedBootstrapUsernames(t *testing.T) {
	setValidEnv(t)
	t.Setenv("BOOTSTRAP_USER_1_USERNAME", " Admin ")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "BOOTSTRAP") {
		t.Fatalf("expected bootstrap username error, got %v", err)
	}
}

func TestLoadReadsProductionConfiguration(t *testing.T) {
	setValidEnv(t)

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	if got.AppEnv != "production" {
		t.Errorf("AppEnv = %q, want production", got.AppEnv)
	}
	if got.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, want :8080", got.HTTPAddr)
	}
	if got.WebDistDir != "web/dist" {
		t.Errorf("WebDistDir = %q, want web/dist", got.WebDistDir)
	}
	if got.PublicOrigin != "https://control.mail.example.com" {
		t.Errorf("PublicOrigin = %q, want https://control.mail.example.com", got.PublicOrigin)
	}
	if got.MailDomain != "mail.example.com" {
		t.Errorf("MailDomain = %q, want mail.example.com", got.MailDomain)
	}
	if got.SMTPHostname != "smtp.mail.example.com" {
		t.Errorf("SMTPHostname = %q, want smtp.mail.example.com", got.SMTPHostname)
	}
	if got.IMAPHostname != "imap.mail.example.com" {
		t.Errorf("IMAPHostname = %q, want imap.mail.example.com", got.IMAPHostname)
	}
	if got.TursoURL != "libsql://example.turso.io" {
		t.Errorf("TursoURL = %q, want libsql://example.turso.io", got.TursoURL)
	}
	if got.TursoAuthToken != "turso-token" {
		t.Error("TursoAuthToken was not loaded")
	}
	if got.RedisURL != "rediss://example.upstash.io:6379" {
		t.Errorf("RedisURL = %q, want rediss://example.upstash.io:6379", got.RedisURL)
	}
	if got.SessionSecret != "session-secret" {
		t.Error("SessionSecret was not loaded")
	}
	if got.ActivationCodePepper != "activation-code-pepper" {
		t.Error("ActivationCodePepper was not loaded")
	}
	if got.BootstrapAdmin.Username != "admin" {
		t.Errorf("BootstrapAdmin.Username = %q, want admin", got.BootstrapAdmin.Username)
	}
	if got.BootstrapAdmin.Password != "admin-password" {
		t.Error("BootstrapAdmin.Password was not loaded")
	}
	if len(got.BootstrapUsers) != 3 {
		t.Fatalf("BootstrapUsers length = %d, want 3", len(got.BootstrapUsers))
	}
	if got.BootstrapUsers[0].Username != "user-1" {
		t.Errorf("BootstrapUsers[0].Username = %q, want user-1", got.BootstrapUsers[0].Username)
	}
	if got.BootstrapUsers[2].Password != "user-3-password" {
		t.Error("BootstrapUsers[2].Password was not loaded")
	}
}

func TestValidateServerRejectsIncompleteDevelopmentConfiguration(t *testing.T) {
	configuration := Config{AppEnv: "development", HTTPAddr: ":8080"}
	if err := ValidateServer(configuration); err == nil {
		t.Fatal("ValidateServer accepted missing development dependencies")
	}
}

func TestValidateServerAllowsDevelopmentRedisAndLocalDatabase(t *testing.T) {
	configuration := Config{
		AppEnv: "development", HTTPAddr: ":8080", PublicOrigin: "http://localhost:8080",
		MailDomain: "mail.test", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		SMTPAddr: ":2525", IMAPAddr: ":1143",
		SMTPPort: 587, IMAPPort: 993,
		TursoURL: "file:control-plane.db", RedisURL: "redis://localhost:6379",
		SessionSecret:        "development-session-secret",
		ActivationCodePepper: "development-activation-code-pepper",
		BootstrapAdmin:       BootstrapUser{Username: "admin", Password: "admin-password"},
		BootstrapUsers: []BootstrapUser{
			{Username: "user-1", Password: "user-1-password"},
			{Username: "user-2", Password: "user-2-password"},
			{Username: "user-3", Password: "user-3-password"},
		},
	}
	if err := ValidateServer(configuration); err != nil {
		t.Fatalf("ValidateServer rejected valid development configuration: %v", err)
	}
}

func TestValidateServerRequiresGlobalProtocolHostnamesInDevelopment(t *testing.T) {
	configuration := Config{
		AppEnv: "development", HTTPAddr: ":8080", PublicOrigin: "http://localhost:8080",
		MailDomain: "mail.test", SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
		SMTPAddr: ":2525", IMAPAddr: ":1143",
		SMTPPort: 587, IMAPPort: 993,
		TursoURL: "file:control-plane.db", RedisURL: "redis://localhost:6379",
		SessionSecret:        "development-session-secret",
		ActivationCodePepper: "development-activation-code-pepper",
		BootstrapAdmin:       BootstrapUser{Username: "admin", Password: "admin-password"},
		BootstrapUsers: []BootstrapUser{
			{Username: "user-1", Password: "user-1-password"},
			{Username: "user-2", Password: "user-2-password"},
			{Username: "user-3", Password: "user-3-password"},
		},
	}
	for _, field := range []struct {
		name  string
		clear func(*Config)
	}{
		{name: "SMTP_HOSTNAME", clear: func(config *Config) { config.SMTPHostname = "" }},
		{name: "IMAP_HOSTNAME", clear: func(config *Config) { config.IMAPHostname = "" }},
	} {
		t.Run(field.name, func(t *testing.T) {
			invalid := configuration
			field.clear(&invalid)
			if err := ValidateServer(invalid); err == nil || !strings.Contains(err.Error(), field.name) {
				t.Fatalf("ValidateServer error = %v, want %s", err, field.name)
			}
		})
	}
}

func setValidEnv(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENV", "production")
	t.Setenv("HTTP_ADDR", ":8080")
	t.Setenv("PUBLIC_ORIGIN", "https://control.mail.example.com")
	t.Setenv("MAIL_DOMAIN", "mail.example.com")
	t.Setenv("SMTP_HOSTNAME", "smtp.mail.example.com")
	t.Setenv("IMAP_HOSTNAME", "imap.mail.example.com")
	t.Setenv("SMTP_ADDR", ":587")
	t.Setenv("IMAP_ADDR", ":993")
	t.Setenv("PROTOCOL_TLS_CERT", "/etc/mailcrate/tls.crt")
	t.Setenv("PROTOCOL_TLS_KEY", "/etc/mailcrate/tls.key")
	t.Setenv("TURSO_URL", "libsql://example.turso.io")
	t.Setenv("TURSO_AUTH_TOKEN", "turso-token")
	t.Setenv("REDIS_URL", "rediss://example.upstash.io:6379")
	t.Setenv("SESSION_SECRET", "session-secret")
	t.Setenv("ACTIVATION_CODE_PEPPER", "activation-code-pepper")
	t.Setenv("BOOTSTRAP_ADMIN_USERNAME", "admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "admin-password")
	t.Setenv("BOOTSTRAP_USER_1_USERNAME", "user-1")
	t.Setenv("BOOTSTRAP_USER_1_PASSWORD", "user-1-password")
	t.Setenv("BOOTSTRAP_USER_2_USERNAME", "user-2")
	t.Setenv("BOOTSTRAP_USER_2_PASSWORD", "user-2-password")
	t.Setenv("BOOTSTRAP_USER_3_USERNAME", "user-3")
	t.Setenv("BOOTSTRAP_USER_3_PASSWORD", "user-3-password")
}

func TestLoadReadsQuotaPolicy(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("MAILBOX_HOURLY_BASE", "30")
	t.Setenv("MAILBOX_DAILY_UNIT_BASE", "200")
	t.Setenv("MAX_SENDING_MULTIPLIER", "2")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.MailboxHourlyBase != 30 || config.MailboxDailyUnitBase != 200 || config.MaxSendingMultiplier != 2 {
		t.Fatalf("quota policy = %d/%d/%d", config.MailboxHourlyBase, config.MailboxDailyUnitBase, config.MaxSendingMultiplier)
	}
}

func TestLoadDefaultsQuotaPolicy(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.MailboxHourlyBase != 15 || config.MailboxDailyUnitBase != 100 || config.MaxSendingMultiplier != 2 {
		t.Fatalf("default quota policy = %d/%d/%d", config.MailboxHourlyBase, config.MailboxDailyUnitBase, config.MaxSendingMultiplier)
	}
}

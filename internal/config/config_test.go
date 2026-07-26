package config

import (
	"strings"
	"testing"
)

func TestLoadRejectsMissingSecrets(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("SESSION_SECRET", "")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "SESSION_SECRET") {
		t.Fatalf("expected SESSION_SECRET error, got %v", err)
	}
}

func TestLoadRejectsDuplicatePublicAndNodeIdentity(t *testing.T) {
	setValidEnv(t)
	t.Setenv("NODE_ID", "")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "NODE_ID") {
		t.Fatalf("expected NODE_ID error, got %v", err)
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

func TestLoadReadsProductionConfiguration(t *testing.T) {
	setValidEnv(t)

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	if got.AppEnv != "production" || got.HTTPAddr != ":8080" || got.PublicOrigin != "https://control.mail.example.com" {
		t.Fatalf("unexpected server configuration: %#v", got)
	}
	if got.MailDomain != "mail.example.com" || got.NodeID != "node-01" || got.SMTPHostname != "smtp.mail.example.com" || got.IMAPHostname != "imap.mail.example.com" {
		t.Fatalf("unexpected mail configuration: %#v", got)
	}
	if got.TursoURL != "libsql://example.turso.io" || got.TursoAuthToken != "turso-token" || got.RedisURL != "rediss://example.upstash.io:6379" || got.SessionSecret != "session-secret" {
		t.Fatalf("unexpected dependency configuration: %#v", got)
	}
	if got.BootstrapAdmin.Username != "admin" || got.BootstrapAdmin.Password != "admin-password" {
		t.Fatalf("unexpected bootstrap admin: %#v", got.BootstrapAdmin)
	}
	if len(got.BootstrapUsers) != 3 || got.BootstrapUsers[0].Username != "user-1" || got.BootstrapUsers[2].Password != "user-3-password" {
		t.Fatalf("unexpected bootstrap users: %#v", got.BootstrapUsers)
	}
}

func setValidEnv(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENV", "production")
	t.Setenv("HTTP_ADDR", ":8080")
	t.Setenv("PUBLIC_ORIGIN", "https://control.mail.example.com")
	t.Setenv("MAIL_DOMAIN", "mail.example.com")
	t.Setenv("NODE_ID", "node-01")
	t.Setenv("SMTP_HOSTNAME", "smtp.mail.example.com")
	t.Setenv("IMAP_HOSTNAME", "imap.mail.example.com")
	t.Setenv("TURSO_URL", "libsql://example.turso.io")
	t.Setenv("TURSO_AUTH_TOKEN", "turso-token")
	t.Setenv("REDIS_URL", "rediss://example.upstash.io:6379")
	t.Setenv("SESSION_SECRET", "session-secret")
	t.Setenv("BOOTSTRAP_ADMIN_USERNAME", "admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "admin-password")
	t.Setenv("BOOTSTRAP_USER_1_USERNAME", "user-1")
	t.Setenv("BOOTSTRAP_USER_1_PASSWORD", "user-1-password")
	t.Setenv("BOOTSTRAP_USER_2_USERNAME", "user-2")
	t.Setenv("BOOTSTRAP_USER_2_PASSWORD", "user-2-password")
	t.Setenv("BOOTSTRAP_USER_3_USERNAME", "user-3")
	t.Setenv("BOOTSTRAP_USER_3_PASSWORD", "user-3-password")
}

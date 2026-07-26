// Package config loads the service configuration from environment variables.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Config contains all process configuration needed by the control plane.
type Config struct {
	AppEnv         string
	HTTPAddr       string
	PublicOrigin   string
	MailDomain     string
	NodeID         string
	SMTPHostname   string
	IMAPHostname   string
	TursoURL       string
	TursoAuthToken string
	RedisURL       string
	SessionSecret  string
	BootstrapAdmin BootstrapUser
	BootstrapUsers []BootstrapUser
}

// BootstrapUser is an account created when the service is first initialized.
type BootstrapUser struct {
	Username string
	Password string
}

// Load reads configuration from the environment. Production requires all
// service dependencies and the administrator plus three user bootstrap accounts.
func Load() (Config, error) {
	appEnv, appEnvSet := os.LookupEnv("APP_ENV")
	if !appEnvSet {
		appEnv = "development"
	}

	config := Config{
		AppEnv:         appEnv,
		HTTPAddr:       envOr("HTTP_ADDR", ":8080"),
		PublicOrigin:   os.Getenv("PUBLIC_ORIGIN"),
		MailDomain:     os.Getenv("MAIL_DOMAIN"),
		NodeID:         os.Getenv("NODE_ID"),
		SMTPHostname:   os.Getenv("SMTP_HOSTNAME"),
		IMAPHostname:   os.Getenv("IMAP_HOSTNAME"),
		TursoURL:       os.Getenv("TURSO_URL"),
		TursoAuthToken: os.Getenv("TURSO_AUTH_TOKEN"),
		RedisURL:       os.Getenv("REDIS_URL"),
		SessionSecret:  os.Getenv("SESSION_SECRET"),
		BootstrapAdmin: bootstrapUser("BOOTSTRAP_ADMIN"),
		BootstrapUsers: []BootstrapUser{
			bootstrapUser("BOOTSTRAP_USER_1"),
			bootstrapUser("BOOTSTRAP_USER_2"),
			bootstrapUser("BOOTSTRAP_USER_3"),
		},
	}

	if err := validateAppEnv(config.AppEnv); err != nil {
		return Config{}, err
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

	if err := validateOrigin(config.PublicOrigin); err != nil {
		return err
	}
	if err := validateMailDomain(config.MailDomain); err != nil {
		return err
	}
	if err := validateTursoURL(config.TursoURL); err != nil {
		return err
	}
	if err := validateRedisURL(config.RedisURL); err != nil {
		return err
	}

	for _, value := range []struct {
		name  string
		value string
	}{
		{"NODE_ID", config.NodeID},
		{"SMTP_HOSTNAME", config.SMTPHostname},
		{"IMAP_HOSTNAME", config.IMAPHostname},
		{"TURSO_AUTH_TOKEN", config.TursoAuthToken},
	} {
		if strings.TrimSpace(value.value) == "" {
			return fmt.Errorf("%s is required in production", value.name)
		}
	}

	bootstrapUsers := append([]BootstrapUser{config.BootstrapAdmin}, config.BootstrapUsers...)
	if len(bootstrapUsers) != 4 {
		return fmt.Errorf("exactly four bootstrap users are required in production")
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
			return fmt.Errorf("BOOTSTRAP usernames must be unique in production")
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
	parsed, err := url.ParseRequestURI(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" {
		return fmt.Errorf("PUBLIC_ORIGIN must be an absolute HTTPS origin in production")
	}
	return nil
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

func validateTursoURL(rawURL string) error {
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || (parsed.Scheme != "libsql" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("TURSO_URL must be a libsql or HTTPS URL in production")
	}
	return nil
}

func validateRedisURL(rawURL string) error {
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || (parsed.Scheme != "redis" && parsed.Scheme != "rediss") || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("REDIS_URL must be a redis or rediss URL in production")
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

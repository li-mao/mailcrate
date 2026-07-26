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
	config := Config{
		AppEnv:         envOr("APP_ENV", "development"),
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

	if config.AppEnv != "production" {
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

	for _, value := range []struct {
		name  string
		value string
	}{
		{"MAIL_DOMAIN", config.MailDomain},
		{"NODE_ID", config.NodeID},
		{"SMTP_HOSTNAME", config.SMTPHostname},
		{"IMAP_HOSTNAME", config.IMAPHostname},
		{"TURSO_URL", config.TursoURL},
		{"TURSO_AUTH_TOKEN", config.TursoAuthToken},
		{"REDIS_URL", config.RedisURL},
	} {
		if strings.TrimSpace(value.value) == "" {
			return fmt.Errorf("%s is required in production", value.name)
		}
	}

	if err := validateBootstrapUser("BOOTSTRAP_ADMIN", config.BootstrapAdmin); err != nil {
		return err
	}
	for index, user := range config.BootstrapUsers {
		if err := validateBootstrapUser(fmt.Sprintf("BOOTSTRAP_USER_%d", index+1), user); err != nil {
			return err
		}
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
		Username: os.Getenv(prefix + "_USERNAME"),
		Password: os.Getenv(prefix + "_PASSWORD"),
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// Package httpapi exposes the control-plane JSON API.
package httpapi

import (
	"net/http"

	"github.com/limao/mailsendbox/internal/cache"
	"github.com/limao/mailsendbox/internal/service"
)

const defaultMaxBodyBytes int64 = 64 << 10

// Config controls security policy at the HTTP boundary.
type Config struct {
	AppEnv        string
	PublicOrigin  string
	SessionSecret string
	MaxBodyBytes  int64
	SecureCookies bool
}

// NewRouter constructs the authentication routes and their security
// middleware. Configuration validation happens before this boundary.
func NewRouter(auth *service.AuthService, limiter cache.Cache, configuration Config) http.Handler {
	if configuration.MaxBodyBytes <= 0 {
		configuration.MaxBodyBytes = defaultMaxBodyBytes
	}
	secureCookies := configuration.SecureCookies || configuration.AppEnv == "production"
	handler := &authHandler{auth: auth, limiter: limiter, secureCookies: secureCookies}
	routes := http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v1/session":
			handler.session(response, request)
		case "/api/v1/me":
			handler.me(response, request)
		default:
			writeAPIError(response, request, http.StatusNotFound, "not_found", "resource not found")
		}
	})

	var routed http.Handler = routes
	routed = bodyLimit(configuration.MaxBodyBytes, routed)
	routed = csrfProtection(configuration.PublicOrigin, []byte(configuration.SessionSecret), secureCookies, routed)
	routed = strictCORS(configuration.PublicOrigin, routed)
	routed = recoverPanics(routed)
	routed = requestID(routed)
	routed = securityHeaders(configuration.AppEnv == "production", routed)
	return routed
}

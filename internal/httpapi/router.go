// Package httpapi exposes the control-plane JSON API.
package httpapi

import (
	"net/http"
	"strings"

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

// NewRouter constructs the web and node-control routes with their security
// middleware. Configuration validation happens before this boundary.
func NewRouter(auth *service.AuthService, nodes *service.NodeService, batches *service.BatchService, codes *service.CodeService, admins *service.AdminService, limiter cache.Cache, configuration Config) http.Handler {
	if configuration.MaxBodyBytes <= 0 {
		configuration.MaxBodyBytes = defaultMaxBodyBytes
	}
	secureCookies := configuration.SecureCookies || configuration.AppEnv == "production"
	handler := &authHandler{auth: auth, limiter: limiter, secureCookies: secureCookies}
	nodeHandler := &adminNodeHandler{auth: auth, nodes: nodes}
	batchHandler := &batchHandler{auth: auth, batches: batches}
	codeHandler := &codeHandler{auth: auth, codes: codes}
	adminUsers := &adminUserHandler{auth: auth, admins: admins}
	webRoutes := http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v1/session":
			handler.session(response, request)
		case "/api/v1/me":
			handler.me(response, request)
		case "/api/v1/batch":
			batchHandler.current(response, request)
		case "/api/v1/admin/nodes":
			nodeHandler.collection(response, request)
		case "/api/v1/admin/activation-codes":
			codeHandler.generate(response, request)
		case "/api/v1/admin/users":
			adminUsers.collection(response, request)
		case "/api/v1/formal-activation":
			codeHandler.activate(response, request)
		default:
			if id, ok := pathIdentifier(request.URL.Path, "/api/v1/admin/activation-codes/", ""); ok {
				codeHandler.disable(response, request, id)
				return
			}
			if id, ok := pathIdentifier(request.URL.Path, "/api/v1/mailboxes/", "/password-reset"); ok {
				batchHandler.passwordReset(response, request, id)
				return
			}
			if id, ok := pathIdentifier(request.URL.Path, "/api/v1/admin/nodes/", "/secret-reset"); ok {
				nodeHandler.secretReset(response, request, id)
				return
			}
			if id, ok := pathIdentifier(request.URL.Path, "/api/v1/admin/nodes/", ""); ok {
				nodeHandler.item(response, request, id)
				return
			}
			writeAPIError(response, request, http.StatusNotFound, "not_found", "resource not found")
		}
	})

	var web http.Handler = webRoutes
	web = csrfProtection(configuration.PublicOrigin, []byte(configuration.SessionSecret), secureCookies, web)
	web = strictCORS(configuration.PublicOrigin, web)
	routes := http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if id, ok := pathIdentifier(request.URL.Path, "/api/v1/nodes/", "/health"); ok {
			nodeHandler.health(response, request, id)
			return
		}
		web.ServeHTTP(response, request)
	})

	var routed http.Handler = routes
	routed = bodyLimit(configuration.MaxBodyBytes, routed)
	routed = recoverPanics(routed)
	routed = requestID(routed)
	routed = securityHeaders(configuration.AppEnv == "production", routed)
	return routed
}

func pathIdentifier(path, prefix, suffix string) (string, bool) {
	value, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return "", false
	}
	if suffix != "" {
		value, ok = strings.CutSuffix(value, suffix)
		if !ok {
			return "", false
		}
	}
	return value, value != "" && !strings.Contains(value, "/")
}

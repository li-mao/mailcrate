package httpapi

import (
	"errors"
	"net/http"

	"github.com/limao/mailcrate/internal/service"
)

type githubAuthHandler struct {
	github        *service.GithubOAuth
	secureCookies bool
}

func (h *githubAuthHandler) providers(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{
		"github": h.github != nil && h.github.Enabled(),
	})
}

func (h *githubAuthHandler) login(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if h.github == nil || !h.github.Enabled() {
		writeAPIError(response, request, http.StatusNotFound, "not_found", "GitHub login is not enabled")
		return
	}
	_, authorizeURL, err := h.github.Begin(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	http.Redirect(response, request, authorizeURL, http.StatusFound)
}

func (h *githubAuthHandler) callback(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if h.github == nil || !h.github.Enabled() {
		writeAPIError(response, request, http.StatusNotFound, "not_found", "GitHub login is not enabled")
		return
	}
	state := request.URL.Query().Get("state")
	code := request.URL.Query().Get("code")
	session, err := h.github.Complete(request.Context(), state, code)
	if errors.Is(err, service.ErrGithubOAuthState) {
		http.Redirect(response, request, "/login?error=oauth_expired", http.StatusFound)
		return
	}
	if err != nil {
		http.Redirect(response, request, "/login?error=oauth_failed", http.StatusFound)
		return
	}
	setSessionCookie(response, session, h.secureCookies)
	http.Redirect(response, request, "/dashboard", http.StatusFound)
}

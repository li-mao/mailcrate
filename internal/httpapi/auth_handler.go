package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/service"
)

type authHandler struct {
	auth          *service.AuthService
	limiter       cache.Cache
	secureCookies bool
}

func (h *authHandler) session(response http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodPost:
		h.login(response, request)
	case http.MethodDelete:
		h.logout(response, request)
	default:
		response.Header().Set("Allow", "POST, DELETE")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

func (h *authHandler) me(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	cookie, err := request.Cookie(SessionCookieName)
	if err != nil {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	user, err := h.auth.Authenticate(request.Context(), cookie.Value)
	if errors.Is(err, service.ErrUnauthenticated) {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{
		"id": user.ID, "username": user.Username, "role": user.Role,
	})
}

func (h *authHandler) login(response http.ResponseWriter, request *http.Request) {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeAPIError(response, request, http.StatusUnsupportedMediaType, "content_type_invalid", "Content-Type must be application/json")
		return
	}
	var credentials struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&credentials); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return
	}
	if err := ensureJSONEnd(decoder); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return
	}
	if err := enforceLoginRateLimit(request.Context(), h.limiter, request.RemoteAddr, credentials.Username); err != nil {
		if errors.Is(err, errLoginRateLimited) {
			response.Header().Set("Retry-After", "900")
			writeAPIError(response, request, http.StatusTooManyRequests, "rate_limited", "too many login attempts")
			return
		}
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	session, err := h.auth.Login(request.Context(), credentials.Username, credentials.Password, credentials.Code)
	if errors.Is(err, service.ErrTOTPRequired) {
		writeAPIError(response, request, http.StatusUnauthorized, "two_factor_required", "two-factor authentication code required")
		return
	}
	if errors.Is(err, service.ErrInvalidCredentials) {
		writeAPIError(response, request, http.StatusUnauthorized, "credentials_invalid", "invalid username or password")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	setSessionCookie(response, session, h.secureCookies)
	response.WriteHeader(http.StatusNoContent)
}

func setSessionCookie(response http.ResponseWriter, session service.Session, secureCookies bool) {
	maxAge := int(time.Until(session.ExpiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(response, &http.Cookie{
		Name: SessionCookieName, Value: session.Token, Path: "/", Expires: session.ExpiresAt,
		MaxAge: maxAge, HttpOnly: true, Secure: secureCookies, SameSite: http.SameSiteLaxMode,
	})
}

func (h *authHandler) logout(response http.ResponseWriter, request *http.Request) {
	http.SetCookie(response, &http.Cookie{
		Name: SessionCookieName, Value: "", Path: "/", Expires: time.Unix(1, 0).UTC(),
		MaxAge: -1, HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode,
	})
	if cookie, err := request.Cookie(SessionCookieName); err == nil {
		if err := h.auth.Logout(request.Context(), cookie.Value); err != nil {
			writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
			return
		}
	}
	response.WriteHeader(http.StatusNoContent)
}

func ensureJSONEnd(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func requireJSON(response http.ResponseWriter, request *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeAPIError(response, request, http.StatusUnsupportedMediaType, "content_type_invalid", "Content-Type must be application/json")
		return false
	}
	return true
}

func decodeStrictJSON(response http.ResponseWriter, request *http.Request, destination any) bool {
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return false
	}
	if err := ensureJSONEnd(decoder); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return false
	}
	return true
}

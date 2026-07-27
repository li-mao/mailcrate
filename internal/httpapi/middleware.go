package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/limao/mailsendbox/internal/domain"
)

const (
	SessionCookieName = "mailsendbox_session"
	CSRFCookieName    = "mailsendbox_csrf"
	CSRFHeaderName    = "X-CSRF-Token"
)

type requestIDKey struct{}

func securityHeaders(production bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		response.Header().Set("X-Content-Type-Options", "nosniff")
		response.Header().Set("Referrer-Policy", "no-referrer")
		response.Header().Set("X-Frame-Options", "DENY")
		response.Header().Set("Cache-Control", "no-store")
		if production {
			response.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(response, request)
	})
}

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		id, err := domain.Generate(12)
		if err != nil {
			id = "unavailable"
		}
		response.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(request.Context(), requestIDKey{}, id)
		next.ServeHTTP(response, request.WithContext(ctx))
	})
}

func strictCORS(publicOrigin string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		origin := request.Header.Get("Origin")
		if origin != "" {
			response.Header().Add("Vary", "Origin")
			if origin != publicOrigin {
				writeAPIError(response, request, http.StatusForbidden, "origin_forbidden", "request origin is not allowed")
				return
			}
			response.Header().Set("Access-Control-Allow-Origin", publicOrigin)
			response.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		if request.Method == http.MethodOptions {
			if origin == "" {
				writeAPIError(response, request, http.StatusForbidden, "origin_required", "request origin is required")
				return
			}
			response.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			response.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-CSRF-Token")
			response.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(response, request)
	})
}

func csrfProtection(publicOrigin string, secret []byte, secureCookies bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		cookieValue := validCSRFCookie(request, secret)
		if cookieValue == "" {
			cookieValue = newCSRFToken(secret)
			http.SetCookie(response, &http.Cookie{
				Name: CSRFCookieName, Value: cookieValue, Path: "/", Secure: secureCookies,
				HttpOnly: false, SameSite: http.SameSiteLaxMode,
			})
		}
		if changesState(request.Method) {
			if request.Header.Get("Origin") != publicOrigin {
				writeAPIError(response, request, http.StatusForbidden, "origin_forbidden", "request origin is not allowed")
				return
			}
			headerValue := request.Header.Get(CSRFHeaderName)
			if cookieValue == "" || subtle.ConstantTimeCompare([]byte(headerValue), []byte(cookieValue)) != 1 {
				writeAPIError(response, request, http.StatusForbidden, "csrf_invalid", "CSRF token is invalid")
				return
			}
		}
		next.ServeHTTP(response, request)
	})
}

func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		defer func() {
			if recover() != nil {
				writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(response, request)
	})
}

func bodyLimit(limit int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Body != nil {
			request.Body = http.MaxBytesReader(response, request.Body, limit)
		}
		next.ServeHTTP(response, request)
	})
}

func changesState(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func newCSRFToken(secret []byte) string {
	raw, err := domain.Generate(24)
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(raw))
	return raw + "." + hex.EncodeToString(mac.Sum(nil))
}

func validCSRFCookie(request *http.Request, secret []byte) string {
	cookie, err := request.Cookie(CSRFCookieName)
	if err != nil || !validCSRFToken(cookie.Value, secret) {
		return ""
	}
	return cookie.Value
}

func validCSRFToken(token string, secret []byte) bool {
	raw, signature, ok := strings.Cut(token, ".")
	if !ok || raw == "" {
		return false
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(raw))
	return hmac.Equal(provided, mac.Sum(nil))
}

func writeAPIError(response http.ResponseWriter, request *http.Request, status int, code, message string) {
	writeJSON(response, status, map[string]any{
		"error": map[string]string{
			"code": code, "message": message, "request_id": requestIDFrom(request.Context()),
		},
	})
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func requestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

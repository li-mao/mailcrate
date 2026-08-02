package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
)

type totpHandler struct {
	auth  *service.AuthService
	totps *service.TOTPService
}

func (h *totpHandler) collection(response http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		h.status(response, request)
	case http.MethodPost:
		h.enroll(response, request)
	case http.MethodDelete:
		h.disable(response, request)
	default:
		response.Header().Set("Allow", "GET, POST, DELETE")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

func (h *totpHandler) confirm(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		response.Header().Set("Allow", "POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	user, ok := h.adminUser(response, request)
	if !ok {
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return
	}
	if err := ensureJSONEnd(decoder); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return
	}
	if err := h.totps.Confirm(request.Context(), user.ID, body.Code); errors.Is(err, service.ErrTOTPInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "totp_invalid", "two-factor authentication code invalid")
		return
	} else if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (h *totpHandler) status(response http.ResponseWriter, request *http.Request) {
	user, ok := h.adminUser(response, request)
	if !ok {
		return
	}
	enabled, err := h.totps.Status(request.Context(), user.ID)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"enabled": enabled})
}

func (h *totpHandler) enroll(response http.ResponseWriter, request *http.Request) {
	user, ok := h.adminUser(response, request)
	if !ok {
		return
	}
	secret, uri, err := h.totps.Enroll(request.Context(), user.ID)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"secret": secret, "uri": uri})
}

func (h *totpHandler) disable(response http.ResponseWriter, request *http.Request) {
	user, ok := h.adminUser(response, request)
	if !ok {
		return
	}
	if err := h.totps.Disable(request.Context(), user.ID); err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (h *totpHandler) adminUser(response http.ResponseWriter, request *http.Request) (domain.User, bool) {
	cookie, err := request.Cookie(SessionCookieName)
	if err != nil {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return domain.User{}, false
	}
	user, err := h.auth.Authenticate(request.Context(), cookie.Value)
	if errors.Is(err, service.ErrUnauthenticated) {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return domain.User{}, false
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return domain.User{}, false
	}
	if user.Role != domain.RoleAdmin {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return domain.User{}, false
	}
	return user, true
}

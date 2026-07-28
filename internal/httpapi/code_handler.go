package httpapi

import (
	"errors"
	"net/http"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
)

type codeHandler struct {
	auth  *service.AuthService
	codes *service.CodeService
}

func (h *codeHandler) generate(response http.ResponseWriter, request *http.Request) {
	user, ok := h.authenticate(response, request)
	if !ok {
		return
	}
	if user.Role != domain.RoleAdmin {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return
	}
	if request.Method != http.MethodPost {
		response.Header().Set("Allow", "POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if h.codes == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	if !requireJSON(response, request) {
		return
	}
	var input struct {
		Count int `json:"count"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	codes, err := h.codes.GenerateActivationCodes(request.Context(), user.ID, input.Count)
	if errors.Is(err, service.ErrActivationCodeCountInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "count must be between 1 and 100")
		return
	}
	if errors.Is(err, service.ErrActivationForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusCreated, map[string]any{"codes": codes})
}

func (h *codeHandler) activate(response http.ResponseWriter, request *http.Request) {
	user, ok := h.authenticate(response, request)
	if !ok {
		return
	}
	if user.Role != domain.RoleUser {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "formal activation is unavailable to administrators")
		return
	}
	if request.Method != http.MethodPost {
		response.Header().Set("Allow", "POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if h.codes == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	if !requireJSON(response, request) {
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	batch, credentials, err := h.codes.ActivateFormal(request.Context(), user.ID, input.Code)
	if errors.Is(err, service.ErrActivationRejected) {
		writeAPIError(response, request, http.StatusConflict, "activation_rejected", "formal activation could not be completed")
		return
	}
	if errors.Is(err, service.ErrActivationForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "formal activation is unavailable to administrators")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"batch": batch, "credentials": credentials})
}

func (h *codeHandler) authenticate(response http.ResponseWriter, request *http.Request) (domain.User, bool) {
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
	return user, true
}

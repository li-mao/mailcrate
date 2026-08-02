package httpapi

import (
	"errors"
	"io"
	"net/http"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
)

type codeHandler struct {
	auth  *service.AuthService
	codes *service.CodeService
}

func (h *codeHandler) disable(response http.ResponseWriter, request *http.Request, codeID string) {
	user, ok := h.authenticate(response, request)
	if !ok {
		return
	}
	if user.Role != domain.RoleAdmin {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return
	}
	if request.Method != http.MethodDelete {
		response.Header().Set("Allow", "DELETE")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	body, err := io.ReadAll(request.Body)
	if err != nil || len(body) != 0 {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body must be empty")
		return
	}
	if h.codes == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	if err := h.codes.DisableActivationCode(request.Context(), user.ID, codeID); errors.Is(err, service.ErrActivationCodeNotDisableable) {
		writeAPIError(response, request, http.StatusConflict, "activation_code_not_disableable", "activation code could not be disabled")
		return
	} else if errors.Is(err, service.ErrActivationForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return
	} else if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	response.WriteHeader(http.StatusNoContent)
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
		Kind  domain.ActivationCodeKind `json:"kind"`
		Count int                       `json:"count"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	codes, err := h.codes.GenerateActivationCodes(request.Context(), user.ID, input.Kind, input.Count)
	if errors.Is(err, service.ErrActivationCodeCountInvalid) || errors.Is(err, service.ErrActivationCodeKindInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "kind and count are invalid")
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
	batch, err := h.codes.ActivateFormal(request.Context(), user.ID, input.Code)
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
	writeJSON(response, http.StatusOK, map[string]any{"batch": batch})
}

func (h *codeHandler) upgrade(response http.ResponseWriter, request *http.Request) {
	user, ok := h.authenticate(response, request)
	if !ok {
		return
	}
	if user.Role != domain.RoleUser {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "formal upgrade is unavailable to administrators")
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
	batch, err := h.codes.UpgradeToFormal(request.Context(), user.ID)
	if errors.Is(err, service.ErrActivationRejected) {
		writeAPIError(response, request, http.StatusConflict, "formal_upgrade_unavailable", "formal upgrade requires a live trial batch")
		return
	}
	if errors.Is(err, service.ErrActivationForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "formal upgrade is unavailable to administrators")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"batch": batch})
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

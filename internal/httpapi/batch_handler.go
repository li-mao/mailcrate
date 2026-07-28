package httpapi

import (
	"errors"
	"io"
	"net/http"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
)

type batchHandler struct {
	auth    *service.AuthService
	batches *service.BatchService
}

func (h *batchHandler) current(response http.ResponseWriter, request *http.Request) {
	user, ok := h.authenticate(response, request)
	if !ok {
		return
	}
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if h.batches == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	batch, credentials, err := h.batches.EnsureTrial(request.Context(), user.ID)
	if errors.Is(err, service.ErrBatchForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "mailbox batches are unavailable to administrators")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	if credentials == nil {
		credentials = []service.OneTimeCredential{}
	}
	writeJSON(response, http.StatusOK, map[string]any{"batch": batch, "credentials": credentials})
}

func (h *batchHandler) passwordReset(response http.ResponseWriter, request *http.Request, mailboxID string) {
	user, ok := h.authenticate(response, request)
	if !ok {
		return
	}
	if request.Method != http.MethodPost {
		response.Header().Set("Allow", "POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	body, err := io.ReadAll(request.Body)
	if err != nil || len(body) != 0 {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body must be empty")
		return
	}
	if h.batches == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	credential, err := h.batches.ResetMailboxPassword(request.Context(), user.ID, mailboxID)
	if errors.Is(err, service.ErrBatchForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "mailbox batches are unavailable to administrators")
		return
	}
	if errors.Is(err, service.ErrMailboxNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "mailbox_not_found", "mailbox not found")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"credential": credential})
}

func (h *batchHandler) authenticate(response http.ResponseWriter, request *http.Request) (domain.User, bool) {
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

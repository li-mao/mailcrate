package httpapi

import (
	"errors"
	"net/http"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
)

type capacityHandler struct {
	auth     *service.AuthService
	capacity *service.CapacityService
}

func (h *capacityHandler) redeem(response http.ResponseWriter, request *http.Request) {
	user, ok := (&codeHandler{auth: h.auth}).authenticate(response, request)
	if !ok {
		return
	}
	if user.Role != domain.RoleUser {
		writeAPIError(response, request, http.StatusForbidden, "capacity_forbidden", "capacity redemption is unavailable")
		return
	}
	if request.Method != http.MethodPost {
		response.Header().Set("Allow", "POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if h.capacity == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	if !requireJSON(response, request) {
		return
	}
	var input struct {
		Days         int      `json:"days"`
		MailboxUnits int      `json:"mailbox_units"`
		SendingUnits int      `json:"sending_units"`
		Codes        []string `json:"codes"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	batch, err := h.capacity.Redeem(request.Context(), user.ID, service.CapacityRequest{
		Days: input.Days, MailboxUnits: input.MailboxUnits, SendingUnits: input.SendingUnits, Codes: input.Codes,
	})
	switch {
	case errors.Is(err, service.ErrCapacityRequestInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "capacity_request_invalid", "capacity request is invalid")
	case errors.Is(err, service.ErrCapacityForbidden):
		writeAPIError(response, request, http.StatusForbidden, "capacity_forbidden", "capacity redemption is unavailable")
	case errors.Is(err, service.ErrCapacityRejected):
		writeAPIError(response, request, http.StatusConflict, "capacity_rejected", "capacity redemption could not be completed")
	case err != nil:
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
	default:
		writeJSON(response, http.StatusOK, map[string]any{"batch": batch})
	}
}

package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/limao/mailcrate/internal/service"
)

type adminUserHandler struct {
	auth   *service.AuthService
	admins *service.AdminService
}

func (h *adminUserHandler) collection(response http.ResponseWriter, request *http.Request) {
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
	actor, err := h.auth.Authenticate(request.Context(), cookie.Value)
	if errors.Is(err, service.ErrUnauthenticated) {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	if err != nil || h.admins == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	limit, _ := strconv.Atoi(request.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(request.URL.Query().Get("offset"))
	query := request.URL.Query().Get("q")
	users, hasMore, total, err := h.admins.ListUsers(request.Context(), actor.ID, limit, offset, query)
	if errors.Is(err, service.ErrAdminForbidden) {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"users": users, "has_more": hasMore, "total": total})
}

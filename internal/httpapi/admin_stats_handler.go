package httpapi

import (
	"errors"
	"net/http"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
)

// AdminStatsProvider serves the periodic admin runtime snapshot.
type AdminStatsProvider interface {
	Snapshot() service.AdminStats
}

type adminStatsHandler struct {
	auth  *service.AuthService
	stats AdminStatsProvider
}

func (h *adminStatsHandler) snapshot(response http.ResponseWriter, request *http.Request) {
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
	if err != nil || h.stats == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	if user.Role != domain.RoleAdmin {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"stats": h.stats.Snapshot()})
}

package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
)

type adminNodeHandler struct {
	auth  *service.AuthService
	nodes *service.NodeService
}

type nodeResponse struct {
	ID                   string    `json:"id"`
	SMTPHostname         string    `json:"smtp_hostname"`
	IMAPHostname         string    `json:"imap_hostname"`
	UserCapacity         int       `json:"user_capacity"`
	AcceptingAssignments bool      `json:"accepting_assignments"`
	Healthy              bool      `json:"healthy"`
	AssignedUsers        int       `json:"assigned_users"`
	CreatedAt            time.Time `json:"created_at"`
	Secret               string    `json:"secret,omitempty"`
}

func (h *adminNodeHandler) collection(response http.ResponseWriter, request *http.Request) {
	if !h.requireAdmin(response, request) {
		return
	}
	switch request.Method {
	case http.MethodGet:
		h.list(response, request)
	case http.MethodPost:
		h.register(response, request)
	default:
		response.Header().Set("Allow", "GET, POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

func (h *adminNodeHandler) item(response http.ResponseWriter, request *http.Request, id string) {
	if !h.requireAdmin(response, request) {
		return
	}
	if request.Method != http.MethodPatch {
		response.Header().Set("Allow", "PATCH")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !requireJSON(response, request) {
		return
	}
	var input struct {
		SMTPHostname         *string `json:"smtp_hostname"`
		IMAPHostname         *string `json:"imap_hostname"`
		UserCapacity         *int    `json:"user_capacity"`
		AcceptingAssignments *bool   `json:"accepting_assignments"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	node, err := h.nodes.Update(request.Context(), id, service.UpdateNodeInput{
		SMTPHostname: input.SMTPHostname, IMAPHostname: input.IMAPHostname,
		UserCapacity: input.UserCapacity, AcceptingAssignments: input.AcceptingAssignments,
	})
	if errors.Is(err, service.ErrNodeNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "node_not_found", "node not found")
		return
	}
	if err != nil {
		writeNodeServiceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, nodeToResponse(node, false))
}

func (h *adminNodeHandler) list(response http.ResponseWriter, request *http.Request) {
	nodes, err := h.nodes.List(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	result := make([]nodeResponse, len(nodes))
	for index, node := range nodes {
		result[index] = nodeToResponse(node, false)
	}
	writeJSON(response, http.StatusOK, map[string]any{"nodes": result})
}

func (h *adminNodeHandler) register(response http.ResponseWriter, request *http.Request) {
	if !requireJSON(response, request) {
		return
	}
	var input struct {
		ID                   string `json:"id"`
		SMTPHostname         string `json:"smtp_hostname"`
		IMAPHostname         string `json:"imap_hostname"`
		UserCapacity         int    `json:"user_capacity"`
		AcceptingAssignments bool   `json:"accepting_assignments"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	node, err := h.nodes.Register(request.Context(), service.RegisterNodeInput{
		ID: input.ID, SMTPHostname: input.SMTPHostname, IMAPHostname: input.IMAPHostname,
		UserCapacity: input.UserCapacity, AcceptingAssignments: input.AcceptingAssignments,
	})
	if errors.Is(err, service.ErrNodeAlreadyExists) {
		writeAPIError(response, request, http.StatusConflict, "node_already_exists", "node already exists")
		return
	}
	if err != nil {
		writeNodeServiceError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, nodeToResponse(node, true))
}

func (h *adminNodeHandler) requireAdmin(response http.ResponseWriter, request *http.Request) bool {
	cookie, err := request.Cookie(SessionCookieName)
	if err != nil {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return false
	}
	user, err := h.auth.Authenticate(request.Context(), cookie.Value)
	if errors.Is(err, service.ErrUnauthenticated) {
		writeAPIError(response, request, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return false
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return false
	}
	if user.Role != domain.RoleAdmin {
		writeAPIError(response, request, http.StatusForbidden, "forbidden", "administrator access required")
		return false
	}
	return true
}

func (h *adminNodeHandler) health(response http.ResponseWriter, request *http.Request, id string) {
	if request.Method != http.MethodPost {
		response.Header().Set("Allow", "POST")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !requireJSON(response, request) {
		return
	}
	var input struct {
		Healthy *bool `json:"healthy"`
	}
	if !decodeStrictJSON(response, request, &input) {
		return
	}
	if input.Healthy == nil {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body is invalid")
		return
	}
	authorization := request.Header.Get("Authorization")
	secret, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok || secret == "" || strings.ContainsAny(secret, " \t\r\n") {
		writeAPIError(response, request, http.StatusUnauthorized, "node_unauthenticated", "node authentication required")
		return
	}
	if _, err := h.nodes.ReportHealth(request.Context(), id, secret, *input.Healthy); errors.Is(err, service.ErrNodeUnauthenticated) {
		writeAPIError(response, request, http.StatusUnauthorized, "node_unauthenticated", "node authentication required")
		return
	} else if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (h *adminNodeHandler) secretReset(response http.ResponseWriter, request *http.Request, id string) {
	if !h.requireAdmin(response, request) {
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
	node, err := h.nodes.ResetSecret(request.Context(), id)
	if errors.Is(err, service.ErrNodeNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "node_not_found", "node not found")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
		return
	}
	writeJSON(response, http.StatusOK, nodeToResponse(node, true))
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

func writeNodeServiceError(response http.ResponseWriter, request *http.Request, err error) {
	if errors.Is(err, service.ErrNodeInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "node_invalid", "node configuration is invalid")
		return
	}
	if errors.Is(err, service.ErrNodeUserCapacityBelowAssigned) {
		writeAPIError(response, request, http.StatusConflict, "node_user_capacity_conflict", "user capacity is below assigned users")
		return
	}
	writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable", "service temporarily unavailable")
}

func nodeToResponse(node domain.Node, includeSecret bool) nodeResponse {
	result := nodeResponse{
		ID: node.ID, SMTPHostname: node.SMTPHostname, IMAPHostname: node.IMAPHostname,
		UserCapacity: node.UserCapacity, AcceptingAssignments: node.AcceptingAssignments,
		Healthy: node.Healthy, AssignedUsers: node.AssignedUsers, CreatedAt: node.CreatedAt,
	}
	if includeSecret {
		result.Secret = node.Secret
	}
	return result
}

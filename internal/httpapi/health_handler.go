package httpapi

import (
	"context"
	"io"
	"net/http"
	"time"
)

const defaultReadinessTimeout = 2 * time.Second

// ReadinessChecker is the minimal dependency contract used by /health/ready.
type ReadinessChecker interface {
	Ping(context.Context) error
}

type healthHandler struct {
	database ReadinessChecker
	redis    ReadinessChecker
	timeout  time.Duration
}

func (h healthHandler) live(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !requireEmptyHealthBody(response, request) {
		return
	}
	writeJSON(response, http.StatusOK, map[string]string{"status": "ok"})
}

func (h healthHandler) ready(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		writeAPIError(response, request, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !requireEmptyHealthBody(response, request) {
		return
	}
	timeout := h.timeout
	if timeout <= 0 {
		timeout = defaultReadinessTimeout
	}
	databaseResult, databaseContext, cancelDatabase := probeReadiness(request.Context(), timeout, h.database)
	defer cancelDatabase()
	redisResult, redisContext, cancelRedis := probeReadiness(request.Context(), timeout, h.redis)
	defer cancelRedis()
	databaseStatus := awaitReadiness(databaseContext, databaseResult)
	redisStatus := awaitReadiness(redisContext, redisResult)
	status := "ok"
	code := http.StatusOK
	if databaseStatus != "ok" || redisStatus != "ok" {
		status = "unavailable"
		code = http.StatusServiceUnavailable
	}
	writeJSON(response, code, map[string]any{
		"status": status,
		"dependencies": map[string]string{
			"libsql": databaseStatus,
			"redis":  redisStatus,
		},
	})
}

func probeReadiness(parent context.Context, timeout time.Duration, checker ReadinessChecker) (<-chan string, context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	result := make(chan string, 1)
	go func() {
		result <- readinessStatus(ctx, checker)
	}()
	return result, ctx, cancel
}

func awaitReadiness(ctx context.Context, result <-chan string) string {
	select {
	case status := <-result:
		return status
	default:
	}
	select {
	case status := <-result:
		return status
	case <-ctx.Done():
		select {
		case status := <-result:
			return status
		default:
			return "unavailable"
		}
	}
}

func requireEmptyHealthBody(response http.ResponseWriter, request *http.Request) bool {
	if request.Body == nil {
		return true
	}
	body, err := io.ReadAll(request.Body)
	if err != nil || len(body) != 0 {
		writeAPIError(response, request, http.StatusBadRequest, "request_invalid", "request body must be empty")
		return false
	}
	return true
}

func readinessStatus(ctx context.Context, checker ReadinessChecker) string {
	if checker == nil || checker.Ping(ctx) != nil {
		return "unavailable"
	}
	return "ok"
}

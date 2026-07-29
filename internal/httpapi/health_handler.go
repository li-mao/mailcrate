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
	databaseResult := probeReadiness(request.Context(), timeout, h.database)
	redisResult := probeReadiness(request.Context(), timeout, h.redis)
	databaseStatus := <-databaseResult
	redisStatus := <-redisResult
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

func probeReadiness(parent context.Context, timeout time.Duration, checker ReadinessChecker) <-chan string {
	result := make(chan string, 1)
	go func() {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		result <- readinessStatus(ctx, checker)
	}()
	return result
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

package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/limao/mailsendbox/internal/metrics"
)

func TestMetricsEndpointReportsRequestCounts(t *testing.T) {
	registry := metrics.New()
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		PublicOrigin:  testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy",
		Metrics:       registry,
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/nonexistent", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing route status = %d, want 404", recorder.Code)
	}

	metricsResponse := httptest.NewRecorder()
	router.ServeHTTP(metricsResponse, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := metricsResponse.Body.String()
	if metricsResponse.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, body = %s", metricsResponse.Code, body)
	}
	if !strings.Contains(body, `mailsendbox_http_requests_total{method="GET",status="404"} 1`) {
		t.Fatalf("metrics body missing request counter:\n%s", body)
	}
}

func TestMetricsEndpointRejectsNonGet(t *testing.T) {
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		PublicOrigin:  testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy",
		Metrics:       metrics.New(),
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("metrics POST status = %d, want 405", recorder.Code)
	}
}

package metrics

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExpositionGroupsCountersAndGauges(t *testing.T) {
	metrics := New()
	metrics.Inc("mailsendbox_http_requests_total", "method", "POST", "status", "401")
	metrics.Inc("mailsendbox_http_requests_total", "method", "POST", "status", "401")
	metrics.Inc("mailsendbox_http_requests_total", "method", "GET", "status", "200")
	metrics.Set("mailsendbox_smtp_active_connections", 2)

	recorder := httptest.NewRecorder()
	metrics.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := recorder.Body.String()
	for _, want := range []string{
		"# TYPE mailsendbox_http_requests_total counter",
		`mailsendbox_http_requests_total{method="POST",status="401"} 2`,
		`mailsendbox_http_requests_total{method="GET",status="200"} 1`,
		"# TYPE mailsendbox_smtp_active_connections gauge",
		"mailsendbox_smtp_active_connections 2",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("exposition missing %q in:\n%s", want, body)
		}
	}
}

func TestTrackListenerCountsAcceptedAndActiveConnections(t *testing.T) {
	registry := New()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	listener := registry.TrackListener(raw, "mailsendbox_smtp_connections_total", "mailsendbox_smtp_active_connections")
	accepted := make(chan net.Conn, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()

	conn, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	serverConn := <-accepted
	if value := registry.counters["mailsendbox_smtp_connections_total"]; value != 1 {
		t.Fatalf("total = %v, want 1", value)
	}
	if value := registry.gauges["mailsendbox_smtp_active_connections"]; value != 1 {
		t.Fatalf("active = %v, want 1", value)
	}
	serverConn.Close()
	conn.Close()
	if value := registry.gauges["mailsendbox_smtp_active_connections"]; value != 0 {
		t.Fatalf("active after close = %v, want 0", value)
	}
}

package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
	"github.com/limao/mailcrate/internal/store"
	"github.com/limao/mailcrate/internal/store/libsql"
)

type fakeAdminStats struct {
	snapshot service.AdminStats
}

func (f *fakeAdminStats) Snapshot() service.AdminStats {
	return f.snapshot
}

func TestAdminStatsEndpointRequiresAdminAndReturnsSnapshot(t *testing.T) {
	database, err := libsql.Open(context.Background(), "file:"+t.TempDir()+"/admin-stats.db", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	addBatchAPIUser(t, database, "admin-1", domain.RoleAdmin, "admin-password")
	addBatchAPIUser(t, database, "user-1", domain.RoleUser, "user-password")
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auth, err := service.NewAuthService(database, sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeAdminStats{snapshot: service.AdminStats{
		IntervalSeconds: 1800,
		Database:        store.DatabaseStats{Users: 2},
	}}
	router := NewRouter(auth, nil, nil, nil, nil, sessions, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret: "test-session-secret-with-enough-entropy", Stats: provider,
	})

	admin := codeAPILogin(t, router, "admin-1", "admin-password")
	response := codeAPIJSONRequest(t, router, admin, http.MethodGet, "/api/v1/admin/stats", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"users":2`) {
		t.Fatalf("admin stats response = %d, %s", response.Code, response.Body.String())
	}

	user := codeAPILogin(t, router, "user-1", "user-password")
	response = codeAPIJSONRequest(t, router, user, http.MethodGet, "/api/v1/admin/stats", "")
	if response.Code != http.StatusForbidden {
		t.Fatalf("user stats status = %d, want 403", response.Code)
	}

	anonymous := codeAPIJSONRequest(t, router, nil, http.MethodGet, "/api/v1/admin/stats", "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous stats status = %d, want 401", anonymous.Code)
	}
}

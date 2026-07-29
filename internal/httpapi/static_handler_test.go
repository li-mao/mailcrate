package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSPAHandlerServesIndexRoutesAndAssets(t *testing.T) {
	root := t.TempDir()
	writeStaticFixture(t, root, "index.html", "<!doctype html><div id=app>control plane</div>")
	writeStaticFixture(t, root, "assets/app.js", "console.log('control plane')")
	largeAsset := strings.Repeat("x", 80<<10)
	writeStaticFixture(t, root, "assets/large.js", largeAsset)
	handler, err := NewSPAHandler(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/", "/dashboard", "/admin/nodes"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "control plane") || response.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("SPA response for %q = %d %q %q", path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
		}
	}

	asset := httptest.NewRecorder()
	handler.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if asset.Code != http.StatusOK || asset.Body.String() != "console.log('control plane')" || !strings.HasPrefix(asset.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("asset response = %d %q %q", asset.Code, asset.Header().Get("Content-Type"), asset.Body.String())
	}
	large := httptest.NewRecorder()
	handler.ServeHTTP(large, httptest.NewRequest(http.MethodGet, "/assets/large.js", nil))
	if large.Code != http.StatusOK || large.Body.Len() != len(largeAsset) {
		t.Fatalf("large asset response = %d bytes=%d", large.Code, large.Body.Len())
	}

	missingAsset := httptest.NewRecorder()
	handler.ServeHTTP(missingAsset, httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil))
	if missingAsset.Code != http.StatusNotFound || strings.Contains(missingAsset.Body.String(), "control plane") {
		t.Fatalf("missing asset response = %d %q", missingAsset.Code, missingAsset.Body.String())
	}
}

func TestSPAHandlerRejectsTraversalAndMissingIndex(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "dist")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	writeStaticFixture(t, root, "index.html", "safe index")
	writeStaticFixture(t, parent, "secret.txt", "must-not-be-served")
	handler, err := NewSPAHandler(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"/%2e%2e/secret.txt", "/..%2fsecret.txt", "/assets\\..\\secret.txt"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "must-not-be-served") {
			t.Fatalf("traversal response for %q = %d %q", target, response.Code, response.Body.String())
		}
	}

	if _, err := NewSPAHandler(t.TempDir()); err == nil {
		t.Fatal("SPA handler accepted a directory without index.html")
	}
}

func TestSPAHandlerRejectsSymlinksOutsideStaticRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "dist")
	if err := os.MkdirAll(filepath.Join(root, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeStaticFixture(t, root, "index.html", "safe index")
	secretPath := filepath.Join(parent, "deployment-secret.txt")
	if err := os.WriteFile(secretPath, []byte("outside-root-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(root, "assets", "leak.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSPAHandler(root); err == nil {
		t.Fatal("SPA handler accepted an asset symlink")
	}

	symlinkedIndexRoot := filepath.Join(parent, "symlinked-index")
	if err := os.Mkdir(symlinkedIndexRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(symlinkedIndexRoot, "index.html")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSPAHandler(symlinkedIndexRoot); err == nil {
		t.Fatal("SPA handler accepted a symlinked index")
	}
}

func TestSPAHandlerRejectsOpenedRootIdentityMismatch(t *testing.T) {
	root := t.TempDir()
	writeStaticFixture(t, root, "index.html", "expected root")
	external := t.TempDir()
	writeStaticFixture(t, external, "index.html", "external root must not be read")

	var opened *os.Root
	handler, err := newSPAHandler(root, func(string) (*os.Root, error) {
		var openErr error
		opened, openErr = os.OpenRoot(external)
		return opened, openErr
	})
	if err == nil {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		t.Fatalf("SPA handler accepted mismatched root: %d %q", response.Code, response.Body.String())
	}
	if opened == nil {
		t.Fatal("test opener did not return a root handle")
	}
	if _, statErr := opened.Stat("."); statErr == nil {
		t.Fatal("SPA handler did not close mismatched root")
	}
}

func TestRouterKeepsAPIAndHealthPrecedenceOverSPA(t *testing.T) {
	root := t.TempDir()
	writeStaticFixture(t, root, "index.html", "SPA INDEX SENTINEL")
	largeAsset := strings.Repeat("y", 80<<10)
	writeStaticFixture(t, root, "assets/large.js", largeAsset)
	static, err := NewSPAHandler(root)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(nil, nil, nil, nil, nil, nil, Config{
		AppEnv: "development", PublicOrigin: testOrigin,
		SessionSecret:     "static-test-session-secret",
		DatabaseReadiness: &readinessProbe{}, RedisReadiness: &readinessProbe{},
		Static: static,
	})

	for _, path := range []string{"/api", "/api/v1/messages", "/health/unknown"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "SPA INDEX SENTINEL") || response.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("reserved route %q response = %d %q %q", path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
		}
	}

	health := httptest.NewRecorder()
	router.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/health/live", nil))
	if health.Code != http.StatusOK || strings.Contains(health.Body.String(), "SPA INDEX SENTINEL") || health.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("health response = %d %q", health.Code, health.Body.String())
	}

	spa := httptest.NewRecorder()
	router.ServeHTTP(spa, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
	if spa.Code != http.StatusOK || !strings.Contains(spa.Body.String(), "SPA INDEX SENTINEL") {
		t.Fatalf("SPA route response = %d %q", spa.Code, spa.Body.String())
	}

	large := httptest.NewRecorder()
	router.ServeHTTP(large, httptest.NewRequest(http.MethodGet, "/assets/large.js", nil))
	if large.Code != http.StatusOK || large.Body.Len() != len(largeAsset) || large.Header().Get("X-Request-ID") == "" || large.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("large routed asset response = %d bytes=%d headers=%#v", large.Code, large.Body.Len(), large.Header())
	}
}

func writeStaticFixture(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

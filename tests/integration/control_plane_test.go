package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/limao/mailcrate/internal/application"
	"github.com/limao/mailcrate/internal/config"
	"github.com/limao/mailcrate/internal/httpapi"
)

const integrationOrigin = "http://console.test"

func TestControlPlaneLifecycle(t *testing.T) {
	app := startTestApplication(t)
	user := newBrowserClient(app.Handler())
	user.login(t, "user-1", "integration-user-1-password")

	missing := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, missing, http.StatusNotFound)

	trialResponse := user.request(t, http.MethodPost, "/api/v1/batch", "", "")
	requireStatus(t, trialResponse, http.StatusOK)
	trial := decodeBatchResponse(t, trialResponse)
	if trial.Batch.Kind != "trial" || len(trial.Batch.Mailboxes) != 2 || trial.Batch.Mailboxes[0].Password == nil {
		t.Fatalf("trial response = %#v", trial)
	}
	assertNoLegacyCredentials(t, trialResponse)
	assertNoPasswordHash(t, trialResponse)

	refresh := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, refresh, http.StatusOK)
	refreshed := decodeBatchResponse(t, refresh)
	if refreshed.Batch.ID != trial.Batch.ID || len(refreshed.Batch.Mailboxes) != 2 {
		t.Fatalf("refreshed batch = %#v, want same batch", refreshed)
	}
	assertCurrentMailboxPasswords(t, trial, refreshed)
	assertNoPasswordHash(t, refresh)
	assertNoMailContentFields(t, refresh.Body.Bytes())

	oldPassword := *mailboxByID(t, trial.Batch.Mailboxes, trial.Batch.Mailboxes[0].ID).Password
	resetResponse := user.request(t, http.MethodPost, "/api/v1/mailboxes/"+trial.Batch.Mailboxes[0].ID+"/password-reset", "", "")
	requireStatus(t, resetResponse, http.StatusOK)
	reset := decodeMailboxCredential(t, resetResponse)
	if reset.MailboxID != trial.Batch.Mailboxes[0].ID || reset.Password == "" || reset.Password == oldPassword {
		t.Fatalf("reset credential = %#v, old password = %q", reset, oldPassword)
	}
	postReset := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, postReset, http.StatusOK)
	postResetBatch := decodeBatchResponse(t, postReset)
	resetMailbox := mailboxByID(t, postResetBatch.Batch.Mailboxes, reset.MailboxID)
	if resetMailbox.Password == nil || *resetMailbox.Password != reset.Password {
		t.Fatalf("post-reset mailbox = %#v, want password %q", resetMailbox, reset.Password)
	}
	assertNoPasswordHash(t, postReset)

	admin := newBrowserClient(app.Handler())
	admin.login(t, "admin", "integration-admin-password")
	adminBatch := admin.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, adminBatch, http.StatusForbidden)

	formalResponse := user.request(t, http.MethodPost, "/api/v1/formal-upgrade", "", "")
	requireStatus(t, formalResponse, http.StatusOK)
	formal := decodeBatchResponse(t, formalResponse)
	if formal.Batch.Kind != "formal" || len(formal.Batch.Mailboxes) != 5 || formal.Batch.Mailboxes[0].Password == nil {
		t.Fatalf("formal response = %#v", formal)
	}
	if formal.Batch.ID == trial.Batch.ID {
		t.Fatal("formal activation retained the trial batch")
	}
	assertNoLegacyCredentials(t, formalResponse)
	assertNoPasswordHash(t, formalResponse)

	formalCurrentResponse := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, formalCurrentResponse, http.StatusOK)
	formalCurrent := decodeBatchResponse(t, formalCurrentResponse)
	assertCurrentMailboxPasswords(t, formal, formalCurrent)
	assertNoPasswordHash(t, formalCurrentResponse)

	generatedUnit := admin.request(t, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":1}`, "application/json")
	requireStatus(t, generatedUnit, http.StatusCreated)
	unitCode := decodeGeneratedCode(t, generatedUnit)
	capacityResponse := user.request(t, http.MethodPost, "/api/v1/capacity-redemptions", fmt.Sprintf(`{"days":1,"mailbox_units":1,"sending_units":1,"codes":[%q]}`, unitCode), "application/json")
	requireStatus(t, capacityResponse, http.StatusOK)
	capacity := decodeBatchResponse(t, capacityResponse)
	if capacity.Batch.Kind != "custom" || capacity.Batch.ID == formal.Batch.ID || len(capacity.Batch.Mailboxes) != 5 {
		t.Fatalf("capacity response = %#v, want new custom batch with five mailboxes", capacity.Batch)
	}
	if capacity.Batch.Capacity.MailboxUnits != 1 || capacity.Batch.Capacity.SendingUnits != 1 || capacity.Batch.Capacity.RemainingDays != 1 {
		t.Fatalf("capacity summary = %#v, want U=1 S=1 R=1", capacity.Batch.Capacity)
	}
	for _, old := range formal.Batch.Mailboxes {
		for _, current := range capacity.Batch.Mailboxes {
			if current.ID == old.ID {
				t.Fatalf("formal mailbox %q retained in custom batch", old.ID)
			}
		}
	}
	capacityCurrentResponse := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, capacityCurrentResponse, http.StatusOK)
	capacityCurrent := decodeBatchResponse(t, capacityCurrentResponse)
	if capacityCurrent.Batch.ID != capacity.Batch.ID || capacityCurrent.Batch.Kind != "custom" || len(capacityCurrent.Batch.Mailboxes) != 5 {
		t.Fatalf("current custom batch = %#v, want redeemed custom batch", capacityCurrent.Batch)
	}
	assertCurrentMailboxPasswords(t, capacity, capacityCurrent)
	assertNoPasswordHash(t, capacityCurrentResponse)

	extensionCodesResponse := admin.request(t, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":3}`, "application/json")
	requireStatus(t, extensionCodesResponse, http.StatusCreated)
	extensionCodes := decodeGeneratedCodes(t, extensionCodesResponse)
	extensionResponse := user.request(t, http.MethodPost, "/api/v1/capacity-redemptions",
		fmt.Sprintf(`{"days":2,"mailbox_units":2,"sending_units":1,"codes":[%q,%q,%q]}`,
			extensionCodes[0], extensionCodes[1], extensionCodes[2]), "application/json")
	requireStatus(t, extensionResponse, http.StatusOK)
	extension := decodeBatchResponse(t, extensionResponse)
	if extension.Batch.Kind != "custom" || extension.Batch.ID != capacity.Batch.ID || len(extension.Batch.Mailboxes) != 10 {
		t.Fatalf("extension response = %#v, want the same custom batch with ten mailboxes", extension.Batch)
	}
	if extension.Batch.Capacity.MailboxUnits != 2 || extension.Batch.Capacity.SendingUnits != 1 || extension.Batch.Capacity.RemainingDays != 2 {
		t.Fatalf("extension summary = %#v, want U=2 S=1 R=2", extension.Batch.Capacity)
	}
	for _, mailbox := range capacity.Batch.Mailboxes {
		current := mailboxByID(t, extension.Batch.Mailboxes, mailbox.ID)
		if mailbox.Password == nil || current.Password == nil || *current.Password != *mailbox.Password {
			t.Fatalf("extension did not preserve mailbox %q", mailbox.ID)
		}
	}
	postExtensionResponse := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, postExtensionResponse, http.StatusOK)
	postExtension := decodeBatchResponse(t, postExtensionResponse)
	if postExtension.Batch.ID != extension.Batch.ID || len(postExtension.Batch.Mailboxes) != 10 ||
		postExtension.Batch.Capacity.RemainingDays != 2 {
		t.Fatalf("current after extension = %#v", postExtension.Batch)
	}
	assertCurrentMailboxPasswords(t, extension, postExtension)
	assertNoPasswordHash(t, postExtensionResponse)

	repeated := user.request(t, http.MethodPost, "/api/v1/formal-upgrade", "", "")
	requireStatus(t, repeated, http.StatusConflict)
	afterRepeated := user.request(t, http.MethodGet, "/api/v1/batch", "", "")
	requireStatus(t, afterRepeated, http.StatusOK)
	afterRepeatedBatch := decodeBatchResponse(t, afterRepeated)
	if got := afterRepeatedBatch.Batch.ID; got != extension.Batch.ID {
		t.Fatalf("batch after repeated activation = %q, want %q", got, extension.Batch.ID)
	}
	assertCurrentMailboxPasswords(t, extension, afterRepeatedBatch)
	assertNoPasswordHash(t, afterRepeated)

	for _, path := range []string{
		"/api/v1/messages",
		"/api/v1/messages/message-1",
		"/api/v1/mailboxes/mailbox-1/messages",
		"/api/v1/mailboxes/mailbox-1/messages/message-1",
	} {
		response := user.request(t, http.MethodGet, path, "", "")
		requireStatus(t, response, http.StatusNotFound)
		assertNoMailContentFields(t, response.Body.Bytes())
	}
}

func TestHealthUsesRealApplicationDependencies(t *testing.T) {
	app := startTestApplication(t)
	client := newBrowserClient(app.Handler())

	live := client.request(t, http.MethodGet, "/health/live", "", "")
	requireStatus(t, live, http.StatusOK)
	ready := client.request(t, http.MethodGet, "/health/ready", "", "")
	requireStatus(t, ready, http.StatusOK)
	if ready.Body.String() != "{\"dependencies\":{\"libsql\":\"ok\",\"redis\":\"ok\"},\"status\":\"ok\"}\n" {
		t.Fatalf("ready body = %q", ready.Body.String())
	}

	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	failedReady := client.request(t, http.MethodGet, "/health/ready", "", "")
	requireStatus(t, failedReady, http.StatusServiceUnavailable)
	if failedReady.Body.String() != "{\"dependencies\":{\"libsql\":\"unavailable\",\"redis\":\"unavailable\"},\"status\":\"unavailable\"}\n" {
		t.Fatalf("failed ready body = %q", failedReady.Body.String())
	}
	liveAfterDependencyClose := client.request(t, http.MethodGet, "/health/live", "", "")
	requireStatus(t, liveAfterDependencyClose, http.StatusOK)
}

func TestTwoApplicationsShareSessionAndTrialWithoutNodeAffinity(t *testing.T) {
	redisServer := miniredis.RunT(t)
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<!doctype html><title>mailcrate.dev</title><div id=app></div>"), 0o600); err != nil {
		t.Fatal(err)
	}
	configuration := testApplicationConfig(
		"file:"+filepath.Join(t.TempDir(), "shared-control-plane.db"),
		"redis://"+redisServer.Addr(),
		staticDir,
	)
	first, err := application.New(context.Background(), configuration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := application.New(context.Background(), configuration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })

	client := newBrowserClient(first.Handler())
	client.login(t, "user-1", "integration-user-1-password")
	client.handler = second.Handler()
	me := client.request(t, http.MethodGet, "/api/v1/me", "", "")
	requireStatus(t, me, http.StatusOK)
	trial := client.request(t, http.MethodPost, "/api/v1/batch", "", "")
	requireStatus(t, trial, http.StatusOK)
	if batch := decodeBatchResponse(t, trial); batch.Batch.Kind != "trial" || len(batch.Batch.Mailboxes) != 2 {
		t.Fatalf("cross-application trial = %#v", batch)
	}
}

func startTestApplication(t *testing.T) *application.Application {
	t.Helper()
	redisServer := miniredis.RunT(t)
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<!doctype html><title>mailcrate.dev</title><div id=app></div>"), 0o600); err != nil {
		t.Fatal(err)
	}
	databaseURL := "file:" + filepath.Join(t.TempDir(), "control-plane.db")
	app, err := application.New(context.Background(), testApplicationConfig(databaseURL, "redis://"+redisServer.Addr(), staticDir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	return app
}

func testApplicationConfig(databaseURL, redisURL, staticDir string) config.Config {
	return config.Config{
		AppEnv:               "development",
		HTTPAddr:             "127.0.0.1:0",
		PublicOrigin:         integrationOrigin,
		MailDomain:           "mail.test",
		SMTPHostname:         "smtp.mail.test",
		IMAPHostname:         "imap.mail.test",
		TursoURL:             databaseURL,
		RedisURL:             redisURL,
		SessionSecret:        "integration-session-secret",
		ActivationCodePepper: "integration-activation-pepper",
		WebDistDir:           staticDir,
		BootstrapAdmin: config.BootstrapUser{
			Username: "admin", Password: "integration-admin-password",
		},
		BootstrapUsers: []config.BootstrapUser{
			{Username: "user-1", Password: "integration-user-1-password"},
			{Username: "user-2", Password: "integration-user-2-password"},
			{Username: "user-3", Password: "integration-user-3-password"},
		},
	}
}

type browserClient struct {
	handler http.Handler
	cookies map[string]*http.Cookie
}

func newBrowserClient(handler http.Handler) *browserClient {
	return &browserClient{handler: handler, cookies: make(map[string]*http.Cookie)}
}

func (c *browserClient) login(t *testing.T, username, password string) {
	t.Helper()
	c.request(t, http.MethodGet, "/api/v1/me", "", "")
	response := c.request(t, http.MethodPost, "/api/v1/session", fmt.Sprintf(`{"username":%q,"password":%q}`, username, password), "application/json")
	requireStatus(t, response, http.StatusNoContent)
	if c.cookies[httpapi.SessionCookieName] == nil {
		t.Fatal("login did not set a session cookie")
	}
}

func (c *browserClient) request(t *testing.T, method, path, body, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	return c.requestWithHeader(t, method, path, body, contentType, "", "")
}

func (c *browserClient) requestWithHeader(t *testing.T, method, path, body, contentType, header, value string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
		request.Header.Set("Origin", integrationOrigin)
		if csrf := c.cookies[httpapi.CSRFCookieName]; csrf != nil {
			request.Header.Set(httpapi.CSRFHeaderName, csrf.Value)
		}
	}
	if header != "" {
		request.Header.Set(header, value)
	}
	for _, cookie := range c.cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			delete(c.cookies, cookie.Name)
		} else {
			c.cookies[cookie.Name] = cookie
		}
	}
	return response
}

type batchResponse struct {
	Batch struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		Mailboxes []struct {
			ID       string  `json:"id"`
			Address  string  `json:"address"`
			Password *string `json:"password"`
		} `json:"mailboxes"`
		Capacity struct {
			MailboxUnits  int `json:"mailbox_units"`
			SendingUnits  int `json:"sending_units"`
			RemainingDays int `json:"remaining_days"`
		} `json:"capacity"`
	} `json:"batch"`
}

type mailboxCredential struct {
	MailboxID string `json:"mailbox_id"`
	Address   string `json:"address"`
	Password  string `json:"password"`
}

func decodeBatchResponse(t *testing.T, response *httptest.ResponseRecorder) batchResponse {
	t.Helper()
	var body batchResponse
	decodeJSON(t, response, &body)
	return body
}

func decodeMailboxCredential(t *testing.T, response *httptest.ResponseRecorder) mailboxCredential {
	t.Helper()
	var body struct {
		Credential mailboxCredential `json:"credential"`
	}
	decodeJSON(t, response, &body)
	return body.Credential
}

func assertNoLegacyCredentials(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, exists := body["credentials"]; exists {
		t.Fatalf("legacy credentials field present: %s", response.Body.String())
	}
}

func assertCurrentMailboxPasswords(t *testing.T, expected, current batchResponse) {
	t.Helper()
	if len(current.Batch.Mailboxes) != len(expected.Batch.Mailboxes) {
		t.Fatalf("current mailbox count = %d, want %d", len(current.Batch.Mailboxes), len(expected.Batch.Mailboxes))
	}
	for _, mailbox := range expected.Batch.Mailboxes {
		currentMailbox := mailboxByID(t, current.Batch.Mailboxes, mailbox.ID)
		if mailbox.Password == nil || currentMailbox.Password == nil || *currentMailbox.Password != *mailbox.Password {
			t.Fatalf("current mailbox %q password = %#v, want %#v", mailbox.ID, currentMailbox.Password, mailbox.Password)
		}
	}
}

func mailboxByID(t *testing.T, mailboxes []struct {
	ID       string  `json:"id"`
	Address  string  `json:"address"`
	Password *string `json:"password"`
}, mailboxID string) struct {
	ID       string  `json:"id"`
	Address  string  `json:"address"`
	Password *string `json:"password"`
} {
	t.Helper()
	for _, mailbox := range mailboxes {
		if mailbox.ID == mailboxID {
			return mailbox
		}
	}
	t.Fatalf("mailbox %q not found in %#v", mailboxID, mailboxes)
	return struct {
		ID       string  `json:"id"`
		Address  string  `json:"address"`
		Password *string `json:"password"`
	}{}
}

func assertNoPasswordHash(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(strings.ToLower(response.Body.String()), "password_hash") {
		t.Fatalf("response leaked password hash: %s", response.Body.String())
	}
}

func decodeGeneratedCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Codes []struct {
			Code string `json:"code"`
		} `json:"codes"`
	}
	decodeJSON(t, response, &body)
	if len(body.Codes) != 1 || body.Codes[0].Code == "" {
		t.Fatalf("generated code response = %#v", body)
	}
	return body.Codes[0].Code
}

func decodeGeneratedCodes(t *testing.T, response *httptest.ResponseRecorder) []string {
	t.Helper()
	var body struct {
		Codes []struct {
			Code string `json:"code"`
		} `json:"codes"`
	}
	decodeJSON(t, response, &body)
	if len(body.Codes) == 0 {
		t.Fatalf("generated code response = %#v", body)
	}
	codes := make([]string, len(body.Codes))
	for index := range body.Codes {
		codes[index] = body.Codes[index].Code
	}
	return codes
}

func decodeJSON(t *testing.T, response *httptest.ResponseRecorder, destination any) {
	t.Helper()
	if err := json.Unmarshal(response.Body.Bytes(), destination); err != nil {
		t.Fatalf("decode response %d %q: %v", response.Code, response.Body.String(), err)
	}
}

func requireStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, want, response.Body.String())
	}
}

func assertNoMailContentFields(t *testing.T, body []byte) {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	forbidden := map[string]bool{
		"subject": true, "body": true, "html": true, "raw": true,
		"raw_message": true, "messages": true, "attachments": true,
	}
	var visit func(any)
	visit = func(current any) {
		switch typed := current.(type) {
		case map[string]any:
			for key, nested := range typed {
				if forbidden[strings.ToLower(key)] {
					t.Fatalf("response exposed forbidden mail content field %q", key)
				}
				visit(nested)
			}
		case []any:
			for _, nested := range typed {
				visit(nested)
			}
		}
	}
	visit(value)
}

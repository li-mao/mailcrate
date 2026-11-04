package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
	"github.com/limao/mailcrate/internal/store"
)

func TestCapacityHTTPMaximumMailboxRedemptionReturnsDecodableResponse(t *testing.T) {
	preparer := &fastHTTPMailboxPreparer{}
	harness := newCodeAPIHarness(t, preparer)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)
	codes := generateUnitCodesThroughAPI(t, harness.router, admin, 99)
	payload, err := json.Marshal(map[string]any{"days": 1, "mailbox_units": 99, "sending_units": 1, "codes": codes})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", string(payload))
	if response.Code != http.StatusOK {
		t.Fatalf("maximum status = %d, body = %s", response.Code, response.Body.String())
	}
	batch := decodeCapacityBatch(t, response)
	if batch.Kind != domain.BatchCustom || len(batch.Mailboxes) != 495 || batch.Capacity == nil ||
		batch.Capacity.MailboxUnits != 99 || batch.Capacity.SendingUnits != 1 || batch.Capacity.RemainingDays != 1 {
		t.Fatalf("maximum response = kind %q, %d mailboxes, %#v", batch.Kind, len(batch.Mailboxes), batch.Capacity)
	}
	if elapsed := time.Since(started); elapsed >= 5*time.Second {
		t.Fatalf("fast maximum handler elapsed = %v, want <5s", elapsed)
	}
}

func TestCapacityHTTPBodyLimitAllowsMaximumCodeCount(t *testing.T) {
	harness := newCodeAPIHarnessWithBodyLimit(t, 1<<20, &fastHTTPMailboxPreparer{})
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)

	codes := make([]string, 0, 99*2*30)
	for len(codes) < cap(codes) {
		count := cap(codes) - len(codes)
		if count > 100 {
			count = 100
		}
		codes = append(codes, generateUnitCodesThroughAPI(t, harness.router, admin, count)...)
	}
	payload := `{"days":30,"mailbox_units":99,"sending_units":2,"codes":[` + quotedCodes(codes) + `]}`
	if len(payload) <= 64<<10 || len(payload) >= 1<<20 {
		t.Fatalf("maximum payload size = %d bytes, want between 64 KiB and 1 MiB", len(payload))
	}
	response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", payload)
	if response.Code != http.StatusOK {
		t.Fatalf("maximum-code capacity status = %d, body = %s", response.Code, response.Body.String())
	}
	batch := decodeCapacityBatch(t, response)
	if batch.Kind != domain.BatchCustom || len(batch.Mailboxes) != 99*5 || batch.Capacity == nil ||
		batch.Capacity.MailboxUnits != 99 || batch.Capacity.SendingUnits != 2 || batch.Capacity.RemainingDays != 30 {
		t.Fatalf("maximum-code response = kind %q, %d mailboxes, %#v", batch.Kind, len(batch.Mailboxes), batch.Capacity)
	}
}

func TestConcurrentCapacityHTTPSameCodeHasOneWinner(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)
	code := generateUnitCodeThroughAPI(t, harness.router, admin)
	body := `{"days":1,"mailbox_units":1,"sending_units":1,"codes":["` + code + `"]}`
	start := make(chan struct{})
	statuses := make(chan int, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			statuses <- codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", body).Code
		}()
	}
	close(start)
	workers.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != 1 {
		t.Fatalf("concurrent statuses = %#v", counts)
	}
}

func TestCapacityHTTPFormalToCustomReplacesBatch(t *testing.T) {
	harness := newCodeAPIHarness(t, &fastHTTPMailboxPreparer{})
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)
	formal := decodeCapacityBatch(t, codeAPIJSONRequest(t, harness.router, user, http.MethodGet, "/api/v1/batch", ""))
	codes := generateUnitCodesThroughAPI(t, harness.router, admin, 8)
	response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":2,"mailbox_units":2,"sending_units":2,"codes":[`+quotedCodes(codes)+`]}`)
	if response.Code != http.StatusOK {
		t.Fatalf("capacity redemption = %d, want 200; body = %s", response.Code, response.Body.String())
	}
	batch := decodeCapacityBatch(t, response)
	if batch.Kind != domain.BatchCustom || batch.ID == formal.ID || len(batch.Mailboxes) != 10 {
		t.Fatalf("capacity response = kind %q id %q mailboxes %d, want new custom batch with 10 mailboxes",
			batch.Kind, batch.ID, len(batch.Mailboxes))
	}
	if batch.Capacity == nil || batch.Capacity.MailboxUnits != 2 || batch.Capacity.SendingUnits != 2 ||
		batch.Capacity.RemainingDays != 2 {
		t.Fatalf("capacity summary = %#v, want U=2 S=2 R=2", batch.Capacity)
	}
	if batch.Quota.MailboxHourlyLimit != 30 || batch.Quota.BatchDailyLimit != 400 || len(batch.Daily) != 2 {
		t.Fatalf("quota = %#v daily=%d, want 30/hour, 400/day over two days", batch.Quota, len(batch.Daily))
	}
	for _, mailbox := range formal.Mailboxes {
		for _, current := range batch.Mailboxes {
			if current.ID == mailbox.ID {
				t.Fatalf("formal mailbox %q retained in custom batch", mailbox.ID)
			}
		}
	}
}

func TestCapacityHTTPCustomExtensionChargesDeltaAndKeepsMailboxes(t *testing.T) {
	harness := newCodeAPIHarness(t, &fastHTTPMailboxPreparer{})
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)
	initialCodes := generateUnitCodesThroughAPI(t, harness.router, admin, 1)
	initialResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":1,"mailbox_units":1,"sending_units":1,"codes":[`+quotedCodes(initialCodes)+`]}`)
	if initialResponse.Code != http.StatusOK {
		t.Fatalf("initial custom capacity = %d: %s", initialResponse.Code, initialResponse.Body.String())
	}
	initial := decodeCapacityBatch(t, initialResponse)
	initialMailboxes := make(map[string]string, len(initial.Mailboxes))
	for _, mailbox := range initial.Mailboxes {
		if mailbox.Password == nil {
			t.Fatalf("initial mailbox %q has no password", mailbox.ID)
		}
		initialMailboxes[mailbox.ID] = *mailbox.Password
	}

	// U*S*R grows from 1*1*1 to 2*1*2, so exactly three codes are due.
	extensionCodes := generateUnitCodesThroughAPI(t, harness.router, admin, 3)
	response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":2,"mailbox_units":2,"sending_units":1,"codes":[`+quotedCodes(extensionCodes)+`]}`)
	if response.Code != http.StatusOK {
		t.Fatalf("custom extension = %d, want 200; body = %s", response.Code, response.Body.String())
	}
	batch := decodeCapacityBatch(t, response)
	if batch.Kind != domain.BatchCustom || batch.ID != initial.ID || len(batch.Mailboxes) != 10 {
		t.Fatalf("extended response = kind %q id %q mailboxes %d, want same custom batch with 10 mailboxes",
			batch.Kind, batch.ID, len(batch.Mailboxes))
	}
	if batch.Capacity == nil || batch.Capacity.MailboxUnits != 2 || batch.Capacity.SendingUnits != 1 ||
		batch.Capacity.RemainingDays != 2 {
		t.Fatalf("extended capacity = %#v, want U=2 S=1 R=2", batch.Capacity)
	}
	for _, mailbox := range batch.Mailboxes {
		if password, retained := initialMailboxes[mailbox.ID]; retained {
			if mailbox.Password == nil || *mailbox.Password != password {
				t.Fatalf("existing mailbox %q password changed during extension", mailbox.ID)
			}
			delete(initialMailboxes, mailbox.ID)
		}
	}
	if len(initialMailboxes) != 0 {
		t.Fatalf("mailboxes removed during extension: %#v", initialMailboxes)
	}
}

func TestCapacityRedemptionHTTPMapsStableErrorsWithoutLeakingCodes(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	unit := generateUnitCodeThroughAPI(t, harness.router, admin)

	tests := []struct {
		name, body, code string
		wantStatus       int
	}{
		{name: "invalid request", body: `{"days":1,"mailbox_units":1,"sending_units":1,"codes":["bad"]}`, code: "capacity_request_invalid", wantStatus: http.StatusBadRequest},
		{name: "trial rejected", body: `{"days":1,"mailbox_units":1,"sending_units":1,"codes":["` + unit + `"]}`, code: "capacity_rejected", wantStatus: http.StatusConflict},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", test.body)
			if response.Code != test.wantStatus || decodeAPIError(t, response).Code != test.code {
				t.Fatalf("response = %d, %s", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), unit) || strings.Contains(strings.ToLower(response.Body.String()), "password") {
				t.Fatalf("sensitive error response = %s", response.Body.String())
			}
		})
	}
	adminResponse := codeAPIJSONRequest(t, harness.router, admin, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":1,"mailbox_units":1,"sending_units":1,"codes":["`+unit+`"]}`)
	if adminResponse.Code != http.StatusForbidden || decodeAPIError(t, adminResponse).Code != "capacity_forbidden" {
		t.Fatalf("admin response = %d, %s", adminResponse.Code, adminResponse.Body.String())
	}
}

func TestCapacityHTTPAdversarialErrorsAreUniformAndSecret(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)

	unit := generateUnitCodeRecordThroughAPI(t, harness.router, admin)
	unauthenticated := codeAPIJSONRequest(t, harness.router, nil, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":1,"mailbox_units":1,"sending_units":1,"codes":["`+unit.Code+`"]}`)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, %s", unauthenticated.Code, unauthenticated.Body.String())
	}

	invalid := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":2,"mailbox_units":0,"sending_units":1,"codes":["`+unit.Code+`"]}`)
	assertCapacitySecretError(t, invalid, http.StatusBadRequest, "capacity_request_invalid", unit.Code)

	forbidden := codeAPIJSONRequest(t, harness.router, admin, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":1,"mailbox_units":1,"sending_units":1,"codes":["`+unit.Code+`"]}`)
	assertCapacitySecretError(t, forbidden, http.StatusForbidden, "capacity_forbidden", unit.Code)

	disabled := generateUnitCodeRecordThroughAPI(t, harness.router, admin)
	if response := codeAPIEmptyRequest(t, harness.router, admin, http.MethodDelete, "/api/v1/admin/activation-codes/"+disabled.ID); response.Code != http.StatusNoContent {
		t.Fatal(response.Body.String())
	}
	disabledResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":1,"mailbox_units":1,"sending_units":1,"codes":["`+disabled.Code+`"]}`)
	assertCapacitySecretError(t, disabledResponse, http.StatusConflict, "capacity_rejected", disabled.Code)

	expiredCode := "AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AA"
	expiresAt := time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)
	hash := sha256.New()
	hash.Write([]byte("http-test-activation-code-pepper"))
	hash.Write([]byte{0})
	hash.Write([]byte(strings.ReplaceAll(expiredCode, "-", "")))
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertActivationCode(context.Background(), domain.ActivationCode{ID: "expired-http-unit", CodeHash: hash.Sum(nil), Kind: domain.ActivationCodeUnit, CreatedAt: expiresAt.Add(-time.Hour), ExpiresAt: &expiresAt})
	}); err != nil {
		t.Fatal(err)
	}
	expiredResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions",
		`{"days":1,"mailbox_units":1,"sending_units":1,"codes":["`+expiredCode+`"]}`)
	assertCapacitySecretError(t, expiredResponse, http.StatusConflict, "capacity_rejected", expiredCode)

	replay := generateUnitCodeRecordThroughAPI(t, harness.router, admin)
	body := `{"days":1,"mailbox_units":1,"sending_units":1,"codes":["` + replay.Code + `"]}`
	if response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", body); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	replayResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", body)
	assertCapacitySecretError(t, replayResponse, http.StatusConflict, "capacity_rejected", replay.Code)
}

func assertCapacitySecretError(t *testing.T, response *httptest.ResponseRecorder, status int, code, submitted string) {
	t.Helper()
	if response.Code != status || decodeAPIError(t, response).Code != code {
		t.Fatalf("response = %d, %s", response.Code, response.Body.String())
	}
	lower := strings.ToLower(response.Body.String())
	for _, secret := range []string{strings.ToLower(submitted), "password", "internal"} {
		if strings.Contains(lower, secret) {
			t.Fatalf("error leaked %q: %s", secret, response.Body.String())
		}
	}
}

func generateUnitCodeRecordThroughAPI(t *testing.T, router http.Handler, admin *http.Cookie) service.PlainCode {
	t.Helper()
	response := codeAPIJSONRequest(t, router, admin, http.MethodPost, "/api/v1/admin/activation-codes", `{"count":1}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("generation = %d, %s", response.Code, response.Body.String())
	}
	var body struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Codes) != 1 {
		t.Fatalf("body = %#v, %v", body, err)
	}
	return body.Codes[0]
}

func generateUnitCodesThroughAPI(t *testing.T, router http.Handler, admin *http.Cookie, count int) []string {
	t.Helper()
	response := codeAPIJSONRequest(t, router, admin, http.MethodPost, "/api/v1/admin/activation-codes", fmt.Sprintf(`{"count":%d}`, count))
	if response.Code != http.StatusCreated {
		t.Fatalf("generation = %d, %s", response.Code, response.Body.String())
	}
	var body struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Codes) != count {
		t.Fatalf("generation body = %d codes, %v; want %d", len(body.Codes), err, count)
	}
	codes := make([]string, len(body.Codes))
	for index := range body.Codes {
		codes[index] = body.Codes[index].Code
	}
	return codes
}

func upgradeUserThroughAPI(t *testing.T, router http.Handler, user *http.Cookie) {
	t.Helper()
	if response := codeAPIJSONRequest(t, router, user, http.MethodPost, "/api/v1/formal-upgrade", ""); response.Code != http.StatusOK {
		t.Fatalf("formal upgrade = %d, %s", response.Code, response.Body.String())
	}
}

func decodeCapacityBatch(t *testing.T, response *httptest.ResponseRecorder) service.BatchView {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Batch
}

func quotedCodes(codes []string) string {
	quoted := make([]string, len(codes))
	for index, code := range codes {
		quoted[index] = `"` + code + `"`
	}
	return strings.Join(quoted, ",")
}

type fastHTTPMailboxPreparer struct{ calls atomic.Int32 }

func (p *fastHTTPMailboxPreparer) Prepare(ctx context.Context, mailDomain string, now time.Time) (domain.Mailbox, error) {
	if err := ctx.Err(); err != nil {
		return domain.Mailbox{}, err
	}
	index := p.calls.Add(1)
	password := "fast-http-password"
	local := fmt.Sprintf("fast-http-%03d", index)
	return domain.Mailbox{ID: local, LocalPart: local, Address: local + "@" + mailDomain, PasswordHash: "fast-http-hash", PasswordPlaintext: &password, CreatedAt: now}, nil
}

func TestCapacityRedemptionHTTPEnforcesBoundaryBeforeConsumingCode(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	upgradeUserThroughAPI(t, harness.router, user)
	unit := generateUnitCodeThroughAPI(t, harness.router, admin)
	body := `{"days":1,"mailbox_units":1,"sending_units":1,"codes":["` + unit + `"]}`
	tests := []struct {
		name, method, body        string
		contentType, origin, csrf bool
		want                      int
	}{
		{name: "method", method: http.MethodGet, body: body, contentType: true, origin: true, csrf: true, want: http.StatusMethodNotAllowed},
		{name: "content type", method: http.MethodPost, body: body, origin: true, csrf: true, want: http.StatusUnsupportedMediaType},
		{name: "strict json", method: http.MethodPost, body: `{"days":1,"mailbox_units":1,"sending_units":1,"codes":[],"extra":true}`, contentType: true, origin: true, csrf: true, want: http.StatusBadRequest},
		{name: "origin", method: http.MethodPost, body: body, contentType: true, csrf: true, want: http.StatusForbidden},
		{name: "csrf", method: http.MethodPost, body: body, contentType: true, origin: true, want: http.StatusForbidden},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := codeAPIRawRequest(t, harness.router, user, test.method, "/api/v1/capacity-redemptions", test.body, test.contentType, test.origin, test.csrf)
			if response.Code != test.want {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.want, response.Body.String())
			}
		})
	}
	valid := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", body)
	if valid.Code != http.StatusOK {
		t.Fatalf("code consumed by rejected boundary = %d, %s", valid.Code, valid.Body.String())
	}
}

func generateUnitCodeThroughAPI(t *testing.T, router http.Handler, admin *http.Cookie) string {
	t.Helper()
	return generateUnitCodeRecordThroughAPI(t, router, admin).Code
}

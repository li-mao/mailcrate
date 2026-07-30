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

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
	"github.com/limao/mailsendbox/internal/store"
)

func TestCapacityHTTPMaximumMailboxRedemptionReturnsDecodableResponse(t *testing.T) {
	preparer := &fastHTTPMailboxPreparer{}
	harness := newCodeAPIHarness(t, preparer)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	formal := generateCodeRecordThroughAPI(t, harness.router, admin)
	if response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+formal.Code+`"}`); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	generated := codeAPIJSONRequest(t, harness.router, admin, http.MethodPost, "/api/v1/admin/activation-codes", `{"kind":"unit","count":99}`)
	if generated.Code != http.StatusCreated {
		t.Fatal(generated.Body.String())
	}
	var generatedBody struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.Unmarshal(generated.Body.Bytes(), &generatedBody); err != nil {
		t.Fatal(err)
	}
	codes := make([]string, len(generatedBody.Codes))
	for index := range generatedBody.Codes {
		codes[index] = generatedBody.Codes[index].Code
	}
	payload, err := json.Marshal(map[string]any{"purpose": "mailbox", "codes": codes})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", string(payload))
	if response.Code != http.StatusOK {
		t.Fatalf("maximum status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Batch.Mailboxes) != 500 || body.Batch.Capacity == nil || body.Batch.Capacity.MailboxUnits != 99 {
		t.Fatalf("maximum response = %d mailboxes, %#v", len(body.Batch.Mailboxes), body.Batch.Capacity)
	}
	if elapsed := time.Since(started); elapsed >= 5*time.Second {
		t.Fatalf("fast maximum handler elapsed = %v, want <5s", elapsed)
	}
}

func TestConcurrentCapacityHTTPSameCodeHasOneWinner(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	formal := generateCodeRecordThroughAPI(t, harness.router, admin)
	if response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+formal.Code+`"}`); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	code := generateUnitCodeThroughAPI(t, harness.router, admin)
	body := `{"purpose":"sending","codes":["` + code + `"],"start_date":"2026-07-28","day_count":1,"layer_count":1}`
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

func TestCapacityRedemptionHTTPReturnsUpdatedBatch(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	formal := generateCodeRecordThroughAPI(t, harness.router, admin)
	if response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+formal.Code+`"}`); response.Code != http.StatusOK {
		t.Fatalf("formal activation = %d, %s", response.Code, response.Body.String())
	}
	unit := generateUnitCodeThroughAPI(t, harness.router, admin)
	response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+unit+`"]}`)
	if response.Code != http.StatusOK {
		t.Fatalf("capacity redemption = %d, want 200; body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Batch service.BatchView `json:"batch"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Batch.Kind != domain.BatchFormal || len(body.Batch.Mailboxes) != 10 || body.Batch.Capacity.MailboxUnits != 1 || len(body.Batch.Daily) != 7 {
		t.Fatalf("capacity response = %#v", body.Batch)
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
		{name: "invalid request", body: `{"purpose":"mailbox","codes":["bad"]}`, code: "capacity_request_invalid", wantStatus: http.StatusBadRequest},
		{name: "trial rejected", body: `{"purpose":"mailbox","codes":["` + unit + `"]}`, code: "capacity_rejected", wantStatus: http.StatusConflict},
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
	adminResponse := codeAPIJSONRequest(t, harness.router, admin, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+unit+`"]}`)
	if adminResponse.Code != http.StatusForbidden || decodeAPIError(t, adminResponse).Code != "capacity_forbidden" {
		t.Fatalf("admin response = %d, %s", adminResponse.Code, adminResponse.Body.String())
	}
}

func TestCapacityHTTPAdversarialErrorsAreUniformAndSecret(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	formal := generateCodeRecordThroughAPI(t, harness.router, admin)
	if response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+formal.Code+`"}`); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}

	unit := generateCodeRecordOfKindThroughAPI(t, harness.router, admin, "unit")
	unauthenticated := codeAPIJSONRequest(t, harness.router, nil, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+unit.Code+`"]}`)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, %s", unauthenticated.Code, unauthenticated.Body.String())
	}

	invalid := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"sending","codes":["`+unit.Code+`"],"start_date":"2026-07-28","day_count":2,"layer_count":1}`)
	assertCapacitySecretError(t, invalid, http.StatusBadRequest, "capacity_request_invalid", unit.Code)

	forbidden := codeAPIJSONRequest(t, harness.router, admin, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+unit.Code+`"]}`)
	assertCapacitySecretError(t, forbidden, http.StatusForbidden, "capacity_forbidden", unit.Code)

	wrongKind := generateCodeRecordOfKindThroughAPI(t, harness.router, admin, "formal")
	wrongKindResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+wrongKind.Code+`"]}`)
	assertCapacitySecretError(t, wrongKindResponse, http.StatusConflict, "capacity_rejected", wrongKind.Code)

	disabled := generateCodeRecordOfKindThroughAPI(t, harness.router, admin, "unit")
	if response := codeAPIEmptyRequest(t, harness.router, admin, http.MethodDelete, "/api/v1/admin/activation-codes/"+disabled.ID); response.Code != http.StatusNoContent {
		t.Fatal(response.Body.String())
	}
	disabledResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+disabled.Code+`"]}`)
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
	expiredResponse := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/capacity-redemptions", `{"purpose":"mailbox","codes":["`+expiredCode+`"]}`)
	assertCapacitySecretError(t, expiredResponse, http.StatusConflict, "capacity_rejected", expiredCode)

	replay := generateCodeRecordOfKindThroughAPI(t, harness.router, admin, "unit")
	body := `{"purpose":"sending","codes":["` + replay.Code + `"],"start_date":"2026-07-28","day_count":1,"layer_count":1}`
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

func generateCodeRecordOfKindThroughAPI(t *testing.T, router http.Handler, admin *http.Cookie, kind string) service.PlainCode {
	t.Helper()
	response := codeAPIJSONRequest(t, router, admin, http.MethodPost, "/api/v1/admin/activation-codes", fmt.Sprintf(`{"kind":%q,"count":1}`, kind))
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

func TestCapacityRedemptionHTTPEnforcesBoundaryBeforeConsumingCode(t *testing.T) {
	harness := newCodeAPIHarness(t)
	admin := codeAPILogin(t, harness.router, "admin-1", "admin-password")
	user := codeAPILogin(t, harness.router, "user-1", "user-password")
	formal := generateCodeRecordThroughAPI(t, harness.router, admin)
	if response := codeAPIJSONRequest(t, harness.router, user, http.MethodPost, "/api/v1/formal-activation", `{"code":"`+formal.Code+`"}`); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	unit := generateUnitCodeThroughAPI(t, harness.router, admin)
	body := `{"purpose":"mailbox","codes":["` + unit + `"]}`
	tests := []struct {
		name, method, body        string
		contentType, origin, csrf bool
		want                      int
	}{
		{name: "method", method: http.MethodGet, body: body, contentType: true, origin: true, csrf: true, want: http.StatusMethodNotAllowed},
		{name: "content type", method: http.MethodPost, body: body, origin: true, csrf: true, want: http.StatusUnsupportedMediaType},
		{name: "strict json", method: http.MethodPost, body: `{"purpose":"mailbox","codes":[],"extra":true}`, contentType: true, origin: true, csrf: true, want: http.StatusBadRequest},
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
	response := codeAPIJSONRequest(t, router, admin, http.MethodPost, "/api/v1/admin/activation-codes", `{"kind":"unit","count":1}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("unit generation = %d, %s", response.Code, response.Body.String())
	}
	var body struct {
		Codes []service.PlainCode `json:"codes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Codes) != 1 {
		t.Fatalf("unit generation body = %#v, %v", body, err)
	}
	return body.Codes[0].Code
}

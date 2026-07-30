package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/service"
)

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

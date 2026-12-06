package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testID       = "11111111-1234-1234-1234-111111111111"
	testReceiver = "22222222-1234-1234-1234-222222222222"
	testKey      = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func call(handler http.Handler, method, path, body string, keys ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, key := range keys {
		request.Header.Add("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func expectResponse(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("got status %d, want %d, body %s", response.Code, status, response.Body.String())
	}
	if code == "" {
		return
	}
	var body struct {
		Error struct{ Code string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error.Code != code {
		t.Fatalf("got %s, want error code %s", response.Body.String(), code)
	}
}

func TestHTTPValidation(t *testing.T) {
	checkHTTPValidation(t, routes(nil))
}

func checkHTTPValidation(t *testing.T, handler http.Handler) {
	t.Helper()
	deposit := "/accounts/" + testID + "/deposits"
	for _, test := range []struct {
		name, method, path, body, code string
		status                         int
		keys                           []string
	}{
		{"missing key", "POST", deposit, `{"amount_paise":1}`, "invalid_idempotency_key", 400, nil},
		{"malformed key", "POST", deposit, `{"amount_paise":1}`, "invalid_idempotency_key", 400, []string{"not-uuid"}},
		{"duplicate header", "POST", deposit, `{"amount_paise":1}`, "invalid_idempotency_key", 400, []string{testKey, testKey}},
		{"zero", "POST", deposit, `{"amount_paise":0}`, "invalid_amount", 400, []string{testKey}},
		{"negative", "POST", deposit, `{"amount_paise":-1}`, "invalid_amount", 400, []string{testKey}},
		{"decimal", "POST", deposit, `{"amount_paise":1.0}`, "invalid_amount", 400, []string{testKey}},
		{"exponent", "POST", deposit, `{"amount_paise":1e0}`, "invalid_amount", 400, []string{testKey}},
		{"string", "POST", deposit, `{"amount_paise":"1"}`, "invalid_amount", 400, []string{testKey}},
		{"null", "POST", deposit, `{"amount_paise":null}`, "invalid_amount", 400, []string{testKey}},
		{"above cap", "POST", deposit, `{"amount_paise":9007199254740992}`, "invalid_amount", 400, []string{testKey}},
		{"overflow", "POST", deposit, `{"amount_paise":9223372036854775808}`, "invalid_amount", 400, []string{testKey}},
		{"duplicate field", "POST", deposit, `{"amount_paise":1,"amount_paise":2}`, "invalid_request", 400, []string{testKey}},
		{"malformed JSON", "POST", deposit, `{"amount_paise":`, "invalid_request", 400, []string{testKey}},
		{"trailing JSON", "POST", deposit, `{"amount_paise":1} {}`, "invalid_request", 400, []string{testKey}},
		{"unknown field", "POST", deposit, `{"amount_paise":1,"extra":0}`, "invalid_request", 400, []string{testKey}},
		{"oversize body", "POST", deposit, strings.Repeat(" ", maxBodyBytes+1), "body_too_large", 413, []string{testKey}},
		{"bad path UUID", "GET", "/accounts/invalid/balance", "", "invalid_account_id", 400, nil},
		{"nonempty creation", "POST", "/accounts", `{"initial_balance":1}`, "invalid_request", 400, nil},
		{"transfer self", "POST", "/transfers", transferJSON(testID, testID, 1), "self_transfer", 400, []string{testKey}},
		{"transfer missing key", "POST", "/transfers", transferJSON(testID, testReceiver, 1), "invalid_idempotency_key", 400, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			expectResponse(t, call(handler, test.method, test.path, test.body, test.keys...), test.status, test.code)
		})
	}
}

func TestHTTPRoutingAndMediaType(t *testing.T) {
	checkHTTPRoutingAndMediaType(t, routes(nil))
}

func checkHTTPRoutingAndMediaType(t *testing.T, handler http.Handler) {
	t.Helper()
	expectResponse(t, call(handler, "GET", "/health", ""), 200, "")
	response := call(handler, "PUT", "/health", "")
	expectResponse(t, response, 405, "method_not_allowed")
	if got := response.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q", got)
	}
	request := httptest.NewRequest("POST", "/transfers", strings.NewReader("{}"))
	request.Header.Set("Idempotency-Key", testKey)
	request.Header.Set("Content-Type", "text/plain")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	expectResponse(t, response, 415, "unsupported_media_type")
}

func TestDatabaseRetryResponses(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{context.DeadlineExceeded, "temporarily_unavailable"},
		{fmt.Errorf("%w: %w", errCommit, context.DeadlineExceeded), "outcome_unknown"},
	} {
		response := httptest.NewRecorder()
		handleDBError(response, test.err)
		expectResponse(t, response, 503, test.code)
	}
}

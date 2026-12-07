package main

import (
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"testing"
)

func checkConcurrentConservation(t *testing.T, handler http.Handler) {
	t.Helper()
	const accounts, initial, rounds, concurrency = 6, 1000, 48, 4
	ids := make([]string, accounts)
	balances := make([]int64, accounts)
	expectedTotal := int64(0)
	type walletWrite struct {
		from, to int
		amount   int64
		key      string
	}
	type receipt struct {
		ID     string `json:"transaction_id"`
		Amount int64  `json:"amount_paise"`
	}
	receiptFor := func(response *httptest.ResponseRecorder, amount int64) receipt {
		t.Helper()
		expectResponse(t, response, 200, "")
		var value receipt
		if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil ||
			normalizeUUID(value.ID) == "" || value.Amount != amount {
			t.Fatalf("unexpected receipt: %s", response.Body)
		}
		return value
	}
	for i := range ids {
		ids[i] = create(t, handler)
		receiptFor(deposit(handler, ids[i], newKey(t), initial), initial)
		balances[i] = initial
		expectedTotal += initial
	}
	post := func(op walletWrite) *httptest.ResponseRecorder {
		if op.from < 0 {
			return deposit(handler, ids[op.to], op.key, op.amount)
		}
		return call(handler, http.MethodPost, "/transfers", transferJSON(ids[op.from], ids[op.to], op.amount), op.key)
	}

	rng := rand.New(rand.NewSource(417))
	ops := make([]walletWrite, rounds)
	schedule := make([]int, 0, rounds*2)
	for i := range ops {
		to := rng.Intn(accounts)
		from := -1
		if i%2 == 1 {
			from = (to + 1 + rng.Intn(accounts-1)) % accounts
		}
		ops[i] = walletWrite{from, to, int64(1 + rng.Intn(24)), newKey(t)}
		schedule = append(schedule, i)
		if i%3 == 0 {
			schedule = append(schedule, i)
		}
	}
	rng.Shuffle(len(schedule), func(i, j int) { schedule[i], schedule[j] = schedule[j], schedule[i] })
	responses := make([]*httptest.ResponseRecorder, len(schedule))
	for offset := 0; offset < len(schedule); offset += concurrency {
		parallel(min(concurrency, len(schedule)-offset), func(i int) {
			responses[offset+i] = post(ops[schedule[offset+i]])
		})
	}
	recorded := make(map[string]string, rounds)
	transactionKeys := make(map[string]string, rounds)
	for i, response := range responses {
		op := ops[schedule[i]]
		value := receiptFor(response, op.amount)
		if prior, exists := recorded[op.key]; exists {
			if prior != response.Body.String() {
				t.Fatal("the same key returned a different receipt")
			}
			continue
		}
		if prior, exists := transactionKeys[value.ID]; exists {
			t.Fatalf("transaction UUID reused by distinct operation keys %s and %s", prior, op.key)
		}
		transactionKeys[value.ID] = op.key
		recorded[op.key] = response.Body.String()
		balances[op.to] += op.amount
		if op.from < 0 {
			expectedTotal += op.amount
		} else {
			balances[op.from] -= op.amount
		}
	}
	if len(recorded) != rounds {
		t.Fatalf("got %d distinct receipts, want %d", len(recorded), rounds)
	}
	for _, op := range ops {
		response := post(op)
		receiptFor(response, op.amount)
		if response.Body.String() != recorded[op.key] {
			t.Fatal("an accepted key lost its original receipt")
		}
	}

	key := newKey(t)
	conflict := []walletWrite{{-1, 0, 5, key}, {-1, 1, 9, key}}
	contenders := make([]*httptest.ResponseRecorder, len(conflict))
	parallel(len(conflict), func(i int) { contenders[i] = post(conflict[i]) })
	winner := 0
	if contenders[1].Code == 200 {
		winner = 1
	}
	first, second := conflict[winner], conflict[1-winner]
	receiptFor(contenders[winner], first.amount)
	expectResponse(t, contenders[1-winner], 409, "idempotency_conflict")
	replay := post(first)
	receiptFor(replay, first.amount)
	if replay.Body.String() != contenders[winner].Body.String() {
		t.Fatal("competing key winner did not retain its receipt")
	}
	expectResponse(t, post(second), 409, "idempotency_conflict")
	balances[first.to] += first.amount
	expectedTotal += first.amount

	var actualTotal int64
	for i, id := range ids {
		response := call(handler, http.MethodGet, "/accounts/"+id+"/balance", "")
		expectResponse(t, response, 200, "")
		var account accountResponse
		if err := json.Unmarshal(response.Body.Bytes(), &account); err != nil ||
			account.ID != id || account.Balance != balances[i] {
			t.Fatalf("account %d balance want %d, got %s", i, balances[i], response.Body)
		}
		actualTotal += account.Balance
	}
	if actualTotal != expectedTotal {
		t.Fatalf("wallets sum to %d, unique accepted deposits sum to %d", actualTotal, expectedTotal)
	}
	t.Logf("seed 417, %d wallets, %d unique mixed writes, %d scheduled replays, %d later replays, one conflicting key race, conserved %d paise",
		accounts, rounds, len(schedule)-rounds, len(ops), actualTotal)
}

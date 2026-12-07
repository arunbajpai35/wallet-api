package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func transferJSON(sender, receiver string, amount int64) string {
	return fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount_paise":%d}`, sender, receiver, amount)
}

func deposit(handler http.Handler, id, key string, amount int64) *httptest.ResponseRecorder {
	return call(handler, "POST", "/accounts/"+id+"/deposits", fmt.Sprintf(`{"amount_paise":%d}`, amount), key)
}

func create(t *testing.T, handler http.Handler) string {
	t.Helper()
	response := call(handler, "POST", "/accounts", "")
	expectResponse(t, response, 201, "")
	var account accountResponse
	if err := json.Unmarshal(response.Body.Bytes(), &account); err != nil || normalizeUUID(account.ID) == "" || account.Balance != 0 {
		t.Fatalf("invalid new account %s", response.Body)
	}
	return account.ID
}

func requireBalance(t *testing.T, handler http.Handler, id string, want int64) {
	t.Helper()
	response := call(handler, "GET", "/accounts/"+id+"/balance", "")
	expectResponse(t, response, 200, "")
	var account accountResponse
	if err := json.Unmarshal(response.Body.Bytes(), &account); err != nil || account.ID != id || account.Balance != want {
		t.Fatalf("want balance %d for %s, got %s", want, id, response.Body)
	}
}

func TestPostgresWallet(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	schemaName := "wallet_test_" + hex.EncodeToString(randomBytes(t, 8))
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schemaName); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schemaName+" CASCADE"); err != nil {
			t.Errorf("drop temporary schema %s: %v", schemaName, err)
		}
	}()
	open := func() *pgxpool.Pool {
		config, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		config.ConnConfig.RuntimeParams["search_path"] = schemaName
		config.MaxConns = 8
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		if err := prepareDB(ctx, pool); err != nil {
			t.Fatal(err)
		}
		return pool
	}

	pool := open()
	defer pool.Close()
	handler := routes(pool)
	wallet := checkWalletHTTP(t, handler, 16, 20)
	a, b := wallet.sender, wallet.receiver

	checkWalletCeiling(t, handler)
	t.Run("store UUIDs", func(t *testing.T) { checkStoreUUIDs(t, ctx, pool, handler) })
	t.Run("concurrent conservation", func(t *testing.T) { checkConcurrentConservation(t, handler) })

	// Reject the credit after the sender update, in this test schema only.
	_, err = pool.Exec(ctx, `CREATE FUNCTION reject_credit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'integration test failure after debit'; END $$;
		CREATE TRIGGER fail_credit BEFORE UPDATE ON accounts FOR EACH ROW
		WHEN (new.balance_paise > old.balance_paise) EXECUTE FUNCTION reject_credit();`)
	if err != nil {
		t.Fatal(err)
	}
	rollbackKey := newKey(t)
	rollbackBody := transferJSON(a, b, 17)
	expectResponse(t, call(handler, "POST", "/transfers", rollbackBody, rollbackKey), 500, "internal_error")
	requireBalance(t, handler, a, 93)
	requireBalance(t, handler, b, 107)
	if _, err := pool.Exec(ctx, "DROP TRIGGER fail_credit ON accounts"); err != nil {
		t.Fatal(err)
	}
	// Send the operation, discard its body, then retry from a fresh app pool.
	expectResponse(t, call(handler, "POST", "/transfers", rollbackBody, rollbackKey), 200, "")
	pool.Close()
	reopened := open()
	defer reopened.Close()
	handler = routes(reopened)
	requireBalance(t, handler, a, 76)
	requireBalance(t, handler, b, 124)
	replayed := call(handler, "POST", "/transfers", transferJSON(a, b, 100), wallet.transferKey)
	expectResponse(t, replayed, 200, "")
	if replayed.Body.String() != wallet.originalReceipt {
		t.Fatal("restart changed the original transfer receipt")
	}
	expectResponse(t, call(handler, "POST", "/transfers", rollbackBody, rollbackKey), 200, "")
	requireBalance(t, handler, a, 76)
	requireBalance(t, handler, b, 124)
}

type walletFixture struct {
	sender, receiver, transferKey, originalReceipt string
}

func checkWalletHTTP(t *testing.T, handler http.Handler, duplicateCount, oppositeCount int) walletFixture {
	t.Helper()
	expectResponse(t, call(handler, "GET", "/health", ""), 200, "")
	a, b := create(t, handler), create(t, handler)
	missing := newKey(t)
	expectResponse(t, call(handler, "GET", "/accounts/"+missing+"/balance", ""), 404, "account_not_found")
	depositKey, transferKey := newKey(t), newKey(t)
	expectResponse(t, deposit(handler, missing, newKey(t), 1), 404, "account_not_found")
	failed := call(handler, "POST", "/transfers", transferJSON(a, b, 100), transferKey)
	expectResponse(t, failed, 409, "insufficient_funds")
	requireBalance(t, handler, a, 0)
	requireBalance(t, handler, b, 0)

	first := deposit(handler, a, depositKey, 100)
	expectResponse(t, first, 200, "")
	expectResponse(t, call(handler, "POST", "/transfers", transferJSON(a, missing, 100), newKey(t)), 404, "account_not_found")
	requireBalance(t, handler, a, 100)
	transfer := call(handler, "POST", "/transfers", transferJSON(a, b, 100), transferKey)
	expectResponse(t, transfer, 200, "")
	var transferred struct {
		TransactionID string `json:"transaction_id"`
		Amount        int64  `json:"amount_paise"`
	}
	if err := json.Unmarshal(transfer.Body.Bytes(), &transferred); err != nil ||
		normalizeUUID(transferred.TransactionID) == "" || transferred.Amount != 100 {
		t.Fatalf("invalid transfer receipt %s", transfer.Body)
	}
	requireBalance(t, handler, a, 0)
	requireBalance(t, handler, b, 100)
	retry := call(handler, "POST", "/accounts/"+strings.ToUpper(a)+"/deposits",
		`{ "amount_paise" : 100 }`, strings.ToUpper(depositKey))
	expectResponse(t, retry, 200, "")
	if retry.Body.String() != first.Body.String() {
		t.Fatal("normalized replay changed the deposit receipt")
	}
	expectResponse(t, deposit(handler, a, depositKey, 1), 409, "idempotency_conflict")
	expectResponse(t, call(handler, "POST", "/transfers", transferJSON(b, a, 1), depositKey), 409, "idempotency_conflict")

	duplicateKey := newKey(t)
	receipts := make([]*httptest.ResponseRecorder, duplicateCount)
	parallel(len(receipts), func(index int) {
		receipts[index] = deposit(handler, a, duplicateKey, 100)
	})
	for _, receipt := range receipts {
		expectResponse(t, receipt, 200, "")
		if receipt.Body.String() != receipts[0].Body.String() {
			t.Fatal("concurrent duplicates produced distinct receipts")
		}
	}
	requireBalance(t, handler, a, 100)

	keys := make([]string, oppositeCount)
	for index := range keys {
		keys[index] = newKey(t)
	}
	transfers := make([]*httptest.ResponseRecorder, len(keys))
	parallel(len(keys), func(index int) {
		from, to := a, b
		if index%2 == 1 {
			from, to = b, a
		}
		transfers[index] = call(handler, "POST", "/transfers", transferJSON(from, to, 1), keys[index])
	})
	for _, response := range transfers {
		expectResponse(t, response, 200, "")
	}
	requireBalance(t, handler, a, 100)
	requireBalance(t, handler, b, 100)

	duplicateTransferKey := newKey(t)
	duplicateTransferBody := transferJSON(a, b, 7)
	duplicates := make([]*httptest.ResponseRecorder, duplicateCount)
	parallel(len(duplicates), func(index int) {
		duplicates[index] = call(handler, "POST", "/transfers", duplicateTransferBody, duplicateTransferKey)
	})
	for _, response := range duplicates {
		expectResponse(t, response, 200, "")
		if response.Body.String() != duplicates[0].Body.String() {
			t.Fatal("concurrent duplicate transfers produced distinct receipts")
		}
	}
	requireBalance(t, handler, a, 93)
	requireBalance(t, handler, b, 107)
	expectResponse(t, call(handler, "POST", "/transfers", transferJSON(a, b, 8), duplicateTransferKey), 409, "idempotency_conflict")

	// The two transfers are individually affordable, but at most one can succeed.
	source, firstRecipient, secondRecipient := create(t, handler), create(t, handler), create(t, handler)
	expectResponse(t, deposit(handler, source, newKey(t), 100_000), 200, "")
	recipients := []string{firstRecipient, secondRecipient}
	overspendKeys := []string{newKey(t), newKey(t)}
	overspend := make([]*httptest.ResponseRecorder, 2)
	parallel(len(overspend), func(index int) {
		overspend[index] = call(handler, "POST", "/transfers",
			transferJSON(source, recipients[index], 80_000), overspendKeys[index])
	})
	if overspend[0].Code != 200 && overspend[1].Code != 200 {
		t.Fatal("neither concurrent transfer succeeded")
	}
	winner := 0
	if overspend[1].Code == 200 {
		winner = 1
	}
	expectResponse(t, overspend[winner], 200, "")
	expectResponse(t, overspend[1-winner], 409, "insufficient_funds")
	requireBalance(t, handler, source, 20_000)
	requireBalance(t, handler, recipients[winner], 80_000)
	requireBalance(t, handler, recipients[1-winner], 0)

	return walletFixture{a, b, transferKey, transfer.Body.String()}
}

func checkWalletCeiling(t *testing.T, handler http.Handler) {
	t.Helper()
	sender, ceiling := create(t, handler), create(t, handler)
	expectResponse(t, deposit(handler, sender, newKey(t), 1), 200, "")
	expectResponse(t, deposit(handler, ceiling, newKey(t), maxPaise), 200, "")
	expectResponse(t, deposit(handler, ceiling, newKey(t), 1), 409, "balance_limit_exceeded")
	expectResponse(t, call(handler, "POST", "/transfers", transferJSON(sender, ceiling, 1), newKey(t)), 409, "balance_limit_exceeded")
	requireBalance(t, handler, sender, 1)
	requireBalance(t, handler, ceiling, maxPaise)
}

func parallel(count int, run func(int)) {
	var group sync.WaitGroup
	start := make(chan struct{})
	for index := range count {
		group.Go(func() {
			<-start
			run(index)
		})
	}
	close(start)
	group.Wait()
}

func randomBytes(t *testing.T, size int) []byte {
	t.Helper()
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		t.Fatal(err)
	}
	return value
}

func newKey(t *testing.T) string {
	t.Helper()
	value := hex.EncodeToString(randomBytes(t, 16))
	return value[:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:]
}

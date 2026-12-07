package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type preDispatchError struct{ error }

func (preDispatchError) SafeToRetry() bool { return true }

func TestClassifyCommitError(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		unknown bool
	}{
		{"rollback command tag", pgx.ErrTxCommitRollback, false},
		{"pre-dispatch cancellation", preDispatchError{context.Canceled}, false},
		{"serialization failure", &pgconn.PgError{Severity: "ERROR", Code: "40001"}, false},
		{"deadlock", &pgconn.PgError{Severity: "ERROR", Code: "40P01"}, false},
		{"unknown completion", &pgconn.PgError{Severity: "ERROR", Code: "40003"}, true},
		{"unknown resolution", &pgconn.PgError{Severity: "ERROR", Code: "08007"}, true},
		{"connection failure", &pgconn.PgError{Severity: "ERROR", Code: "08006"}, true},
		{"server shutdown", &pgconn.PgError{Severity: "FATAL", Code: "57P01"}, true},
		{"unclassified server error", &pgconn.PgError{Severity: "ERROR", Code: "XX000"}, true},
		{"timeout", context.DeadlineExceeded, true},
		{"connection closed", io.EOF, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := fmt.Errorf("commit: %w", tc.err)
			got := classifyCommitError(wrapped)
			if errors.Is(got, errCommit) != tc.unknown || !errors.Is(got, tc.err) {
				t.Fatalf("classifyCommitError(%v) = %v, want unknown=%t and original cause", wrapped, got, tc.unknown)
			}
		})
	}
}

func TestMoveMoneyRejectsInvalidOperation(t *testing.T) {
	const account = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	const receiver = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	tests := []struct {
		name string
		key  string
		op   operation
	}{
		{"invalid key", "bad", operation{"deposit", account, "", 1}},
		{"invalid account", account, operation{"deposit", "bad", "", 1}},
		{"invalid receiver", account, operation{"transfer", account, "bad", 1}},
		{"zero amount", account, operation{"deposit", account, "", 0}},
		{"negative amount", account, operation{"transfer", account, receiver, -1}},
		{"amount over limit", account, operation{"deposit", account, "", maxPaise + 1}},
		{"unknown kind", account, operation{"withdrawal", account, "", 1}},
		{"deposit with receiver", account, operation{"deposit", account, receiver, 1}},
		{"deposit with malformed receiver", account, operation{"deposit", account, "bad", 1}},
		{"transfer without receiver", account, operation{"transfer", account, "", 1}},
		{"self transfer with mixed case", account, operation{"transfer", account, strings.ToUpper(account), 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Invalid operations must be rejected before using the database.
			if _, err := moveMoney(t.Context(), nil, tc.key, tc.op); !errors.Is(err, errOperation) {
				t.Fatalf("moveMoney returned %v, want invalid operation", err)
			}
		})
	}
}

func checkStoreUUIDs(t *testing.T, ctx context.Context, pool *pgxpool.Pool, handler http.Handler) {
	t.Helper()
	a, b := create(t, handler), create(t, handler)
	expectResponse(t, deposit(handler, a, newKey(t), 100), 200, "")
	expectResponse(t, deposit(handler, b, newKey(t), 40), 200, "")

	depositKey := newKey(t)
	deposited, err := moveMoney(ctx, pool, strings.ToUpper(depositKey), operation{"deposit", strings.ToUpper(a), "", 10})
	if err != nil || deposited.balance != 110 {
		t.Fatalf("uppercase deposit returned %+v, %v", deposited, err)
	}
	replayedDeposit, err := moveMoney(ctx, pool, depositKey, operation{"deposit", a, "", 10})
	if err != nil || replayedDeposit != deposited {
		t.Fatalf("lowercase deposit replay returned %+v, %v, want %+v", replayedDeposit, err, deposited)
	}

	transferKey := newKey(t)
	transferred, err := moveMoney(ctx, pool, strings.ToUpper(transferKey),
		operation{"transfer", strings.ToUpper(a), strings.ToUpper(b), 25})
	if err != nil || transferred.balance != 85 || transferred.receiverBalance == nil || *transferred.receiverBalance != 65 {
		t.Fatalf("uppercase transfer returned %+v, %v", transferred, err)
	}
	replayedTransfer, err := moveMoney(ctx, pool, transferKey, operation{"transfer", a, b, 25})
	if err != nil || replayedTransfer.id != transferred.id || replayedTransfer.balance != 85 ||
		replayedTransfer.receiverBalance == nil || *replayedTransfer.receiverBalance != 65 {
		t.Fatalf("lowercase transfer replay returned %+v, %v, want original receipt %+v", replayedTransfer, err, transferred)
	}
	requireBalance(t, handler, a, 85)
	requireBalance(t, handler, b, 65)
}

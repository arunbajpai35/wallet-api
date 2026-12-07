package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

const maxPaise int64 = 1<<53 - 1

var (
	errMissing   = errors.New("account not found")
	errFunds     = errors.New("insufficient funds")
	errLimit     = errors.New("balance limit exceeded")
	errConflict  = errors.New("idempotency key already used for a different operation")
	errCommit    = errors.New("commit outcome unknown")
	errOperation = errors.New("invalid money operation")
)

type operation struct {
	kind     string
	account  string
	receiver string
	amount   int64
}

type receipt struct {
	id              string
	balance         int64
	receiverBalance *int64
}

func prepareDB(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Serialize startup DDL across service instances sharing the database.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(731624, 1)"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

func moveMoney(ctx context.Context, pool *pgxpool.Pool, key string, op operation) (receipt, error) {
	key = normalizeUUID(key)
	op.account = normalizeUUID(op.account)
	if key == "" || op.account == "" || op.amount < 1 || op.amount > maxPaise {
		return receipt{}, errOperation
	}
	switch op.kind {
	case "deposit":
		if op.receiver != "" {
			return receipt{}, errOperation
		}
	case "transfer":
		op.receiver = normalizeUUID(op.receiver)
		if op.receiver == "" || op.receiver == op.account {
			return receipt{}, errOperation
		}
	default:
		return receipt{}, errOperation
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return receipt{}, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()

	// A hash collision only serializes unrelated keys. The full UUID remains the unique key.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))", key); err != nil {
		return receipt{}, err
	}
	var previous operation
	var result receipt
	err = tx.QueryRow(ctx, `SELECT kind, account_id::text, coalesce(receiver_id::text, ''),
		amount_paise, transaction_id::text, balance_paise, receiver_balance_paise
		FROM receipts WHERE idempotency_key = $1::text::uuid`, key).Scan(
		&previous.kind, &previous.account, &previous.receiver, &previous.amount,
		&result.id, &result.balance, &result.receiverBalance)
	if err == nil {
		if previous != op {
			return receipt{}, errConflict
		}
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return receipt{}, err
	}

	ids := []string{op.account}
	if op.receiver != "" {
		ids = append(ids, op.receiver)
	}
	rows, err := tx.Query(ctx, `SELECT id::text, balance_paise FROM accounts
		WHERE id = ANY($1::text[]::uuid[]) ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return receipt{}, err
	}
	type account struct {
		ID      string
		Balance int64
	}
	locked, err := pgx.CollectRows(rows, pgx.RowToStructByPos[account])
	if err != nil {
		return receipt{}, err
	}
	balance := make(map[string]int64, len(locked))
	for _, account := range locked {
		balance[account.ID] = account.Balance
	}
	for _, id := range ids {
		if _, exists := balance[id]; !exists {
			return receipt{}, errMissing
		}
	}

	creditAccount := op.account
	if op.receiver != "" {
		if balance[op.account] < op.amount {
			return receipt{}, errFunds
		}
		creditAccount = op.receiver
	}
	if balance[creditAccount] > maxPaise-op.amount {
		return receipt{}, errLimit
	}
	if op.receiver != "" {
		balance[op.account] -= op.amount
		if _, err := tx.Exec(ctx, "UPDATE accounts SET balance_paise = $2 WHERE id = $1::text::uuid",
			op.account, balance[op.account]); err != nil {
			return receipt{}, err
		}
	}
	balance[creditAccount] += op.amount
	if _, err := tx.Exec(ctx, "UPDATE accounts SET balance_paise = $2 WHERE id = $1::text::uuid",
		creditAccount, balance[creditAccount]); err != nil {
		return receipt{}, err
	}
	result.balance = balance[op.account]
	if op.receiver != "" {
		value := balance[op.receiver]
		result.receiverBalance = &value
	}
	err = tx.QueryRow(ctx, `INSERT INTO receipts
		(idempotency_key, kind, account_id, receiver_id, amount_paise, balance_paise, receiver_balance_paise)
		VALUES ($1::text::uuid, $2, $3::text::uuid, NULLIF($4::text, '')::uuid, $5, $6, $7) RETURNING transaction_id::text`,
		key, op.kind, op.account, op.receiver, op.amount, result.balance, result.receiverBalance).Scan(&result.id)
	if err != nil {
		return receipt{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return receipt{}, classifyCommitError(err)
	}
	return result, nil
}

func classifyCommitError(err error) error {
	if errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return err
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		// These PostgreSQL errors explicitly report a transaction rollback.
		switch postgresError.Code {
		case "40001", "40P01":
			return err
		}
	}
	return fmt.Errorf("%w: %w", errCommit, err)
}

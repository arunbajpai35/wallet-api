package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxBodyBytes = 8 << 10

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func normalizeUUID(value string) string {
	if !uuidPattern.MatchString(value) {
		return ""
	}
	return strings.ToLower(value)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func problem(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

type accountResponse struct {
	ID      string `json:"account_id"`
	Balance int64  `json:"balance_paise"`
}

func routes(pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /accounts", func(w http.ResponseWriter, r *http.Request) {
		fields, err := readObject(w, r, true)
		if err != nil {
			return
		}
		if len(fields) != 0 {
			problem(w, 400, "invalid_request", "expected an empty body or object")
			return
		}
		var result accountResponse
		err = pool.QueryRow(r.Context(), "INSERT INTO accounts DEFAULT VALUES RETURNING id::text, balance_paise").
			Scan(&result.ID, &result.Balance)
		if err != nil {
			handleDBError(w, err)
			return
		}
		writeJSON(w, 201, result)
	})
	mux.HandleFunc("GET /accounts/{id}/balance", func(w http.ResponseWriter, r *http.Request) {
		id := normalizeUUID(r.PathValue("id"))
		if id == "" {
			problem(w, 400, "invalid_account_id", "account ID must be a UUID")
			return
		}
		result := accountResponse{ID: id}
		err := pool.QueryRow(r.Context(), "SELECT balance_paise FROM accounts WHERE id = $1::text::uuid", id).
			Scan(&result.Balance)
		if err != nil {
			handleDBError(w, err)
			return
		}
		writeJSON(w, 200, result)
	})
	mux.HandleFunc("POST /accounts/{id}/deposits", moneyHandler(pool, "deposit"))
	mux.HandleFunc("POST /transfers", moneyHandler(pool, "transfer"))
	for path, allow := range map[string]string{
		"/health": "GET, HEAD", "/accounts": "POST",
		"/accounts/{id}/balance": "GET, HEAD", "/accounts/{id}/deposits": "POST",
		"/transfers": "POST",
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			problem(w, 405, "method_not_allowed", "method not allowed")
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		problem(w, 404, "not_found", "route not found")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func moneyHandler(pool *pgxpool.Pool, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		keys := r.Header.Values("Idempotency-Key")
		var key string
		if len(keys) == 1 {
			key = normalizeUUID(strings.TrimSpace(keys[0]))
		}
		if key == "" {
			problem(w, 400, "invalid_idempotency_key", "exactly one UUID Idempotency-Key is required")
			return
		}
		fields, err := readObject(w, r, false)
		if err != nil {
			return
		}
		op := operation{kind: kind}
		if kind == "deposit" {
			op.account = normalizeUUID(r.PathValue("id"))
			if len(fields) != 1 {
				problem(w, 400, "invalid_request", "expected only amount_paise")
				return
			}
		} else {
			op.account = uuidField(fields["sender_account_id"])
			op.receiver = uuidField(fields["receiver_account_id"])
			if len(fields) != 3 {
				problem(w, 400, "invalid_request", "expected sender_account_id, receiver_account_id and amount_paise")
				return
			}
		}
		if op.account == "" || (kind == "transfer" && op.receiver == "") {
			problem(w, 400, "invalid_account_id", "account ID must be a UUID")
			return
		}
		if op.account == op.receiver {
			problem(w, 400, "self_transfer", "sender and receiver must differ")
			return
		}
		op.amount, err = strconv.ParseInt(string(fields["amount_paise"]), 10, 64)
		if err != nil || op.amount < 1 || op.amount > maxPaise {
			problem(w, 400, "invalid_amount", "amount_paise must be a JSON integer from 1 to 9007199254740991")
			return
		}
		result, err := moveMoney(r.Context(), pool, key, op)
		if err != nil {
			handleDBError(w, err)
			return
		}
		if kind == "deposit" {
			writeJSON(w, 200, struct {
				TransactionID string `json:"transaction_id"`
				Amount        int64  `json:"amount_paise"`
				accountResponse
			}{result.id, op.amount, accountResponse{op.account, result.balance}})
			return
		}
		writeJSON(w, 200, map[string]any{
			"transaction_id": result.id, "amount_paise": op.amount,
			"sender_account_id": op.account, "receiver_account_id": op.receiver,
			"sender_balance_paise": result.balance, "receiver_balance_paise": result.receiverBalance,
		})
	}
}

func uuidField(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return normalizeUUID(value)
}

func readObject(w http.ResponseWriter, r *http.Request, emptyOK bool) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			problem(w, 413, "body_too_large", "request body exceeds 8192 bytes")
		} else {
			problem(w, 400, "invalid_request", "could not read request body")
		}
		return nil, err
	}
	fields := make(map[string]json.RawMessage)
	if emptyOK && len(body) == 0 {
		return fields, nil
	}
	if len(body) > 0 {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			problem(w, 415, "unsupported_media_type", "Content-Type must be application/json")
			return nil, errors.New("unsupported media type")
		}
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	err = decodeObject(decoder, fields)
	if err != nil {
		problem(w, 400, "invalid_request", "expected one JSON object with distinct field names")
		return nil, err
	}
	return fields, nil
}

func decodeObject(decoder *json.Decoder, fields map[string]json.RawMessage) error {
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("expected object")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok || fields[name] != nil {
			return errors.New("invalid or duplicate field name")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected trailing input")
	}
	return nil
}

func handleDBError(w http.ResponseWriter, err error) {
	var connectionError *pgconn.ConnectError
	var postgresError *pgconn.PgError
	switch {
	case errors.Is(err, errCommit):
		slog.Error("wallet commit failed", "error", err)
		problem(w, 503, "outcome_unknown", "retry with the same Idempotency-Key")
	case errors.Is(err, errMissing), errors.Is(err, pgx.ErrNoRows):
		problem(w, 404, "account_not_found", "account not found")
	case errors.Is(err, errFunds):
		problem(w, 409, "insufficient_funds", "insufficient funds")
	case errors.Is(err, errLimit):
		problem(w, 409, "balance_limit_exceeded", "balance limit exceeded")
	case errors.Is(err, errConflict):
		problem(w, 409, "idempotency_conflict", "idempotency key already used for a different operation")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.As(err, &connectionError), pgconn.SafeToRetry(err),
		errors.As(err, &postgresError) && (strings.HasPrefix(postgresError.Code, "08") ||
			strings.HasPrefix(postgresError.Code, "40") || postgresError.Code == "57P01" ||
			postgresError.Code == "57P02" || postgresError.Code == "57P03"):
		slog.Warn("wallet database temporarily unavailable", "error", err)
		problem(w, 503, "temporarily_unavailable", "database temporarily unavailable")
	default:
		slog.Error("wallet database operation failed", "error", err)
		problem(w, 500, "internal_error", "database operation failed")
	}
}

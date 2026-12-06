# Wallet API

A Go HTTP API backed by PostgreSQL for creating accounts, depositing test funds, transferring funds, and reading balances. All amounts are integer paise.

## Live demo

The API runs in Singapore on Render Free (Docker) with Neon Free PostgreSQL. The first request after inactivity can take about a minute. [API base URL](https://wallet-api-110t.onrender.com) · [Health check](https://wallet-api-110t.onrender.com/health)

From this checkout, run the smoke test with `curl`, `jq`, and `uuidgen` installed. It creates two synthetic accounts funded with test paise.

```sh
BASE_URL=https://wallet-api-110t.onrender.com ./scripts/smoke.sh
```

The hosted smoke test passed on commit `94e2b0f`. The transfer replay returned the original receipt, and a rejected overspend left the balances at 70,000 and 80,000 paise.

### Hosted HTTP checks and latency

Run the portable HTTP suite and report measured client latency with this command. Add `WALLET_UPDATE_README=1` before `go test` to refresh the table below after a successful run against the public demo.

```sh
WALLET_TEST_URL=https://wallet-api-110t.onrender.com go test -count=1 -v -run '^TestHostedWallet$'
```

The suite creates fresh synthetic accounts and uses at most four concurrent requests for correctness checks. It covers validation, insufficient funds, exact-balance transfers, concurrent overspending, and duplicate deposits and transfers. Set `WALLET_TEST_CEILING=1` to also fund an isolated synthetic account up to the balance ceiling and verify that further credits fail. Injected database errors and rollback, pool reopen, and simulated 503 responses require the local tests.

To run the local suite first, then all hosted HTTP checks and refresh this README with the observed timings, run from the repository root.

```sh
docker compose up -d --wait db && \
  TEST_DATABASE_URL='postgres://wallet:wallet-local@127.0.0.1:54329/wallet?sslmode=disable' \
  go test -race -count=1 -v ./... && \
  WALLET_TEST_URL=https://wallet-api-110t.onrender.com WALLET_TEST_CEILING=1 WALLET_UPDATE_README=1 \
  go test -count=1 -v -run '^TestHostedWallet$'
```

<!-- hosted-metrics:start -->

Measured 2026-12-06 19:45 UTC against https://wallet-api-110t.onrender.com. A single Go client reused connections and read each response body fully. Each endpoint used one initial observation plus 20 warm sequential requests. p50 and p95 use nearest rank. Timings include network round trips and any connection setup. Health ran first. The service's idle state was unknown.

| Endpoint | First observed | Warm p50 | Warm p95 |
| --- | ---: | ---: | ---: |
| `GET /health` | 137.1 ms | 58.2 ms | 62.1 ms |
| `POST /accounts` | 877.0 ms | 60.5 ms | 326.2 ms |
| `GET /accounts/{id}/balance` | 63.2 ms | 60.5 ms | 319.8 ms |
| `POST /accounts/{id}/deposits` | 85.2 ms | 67.9 ms | 71.9 ms |
| `POST /transfers` | 76.8 ms | 69.1 ms | 79.5 ms |

<!-- hosted-metrics:end -->

## Run locally

Docker Compose starts the API and PostgreSQL.

```sh
docker compose up --build
```

The API listens on `http://localhost:8080`. To exercise creation, deposit, transfer, replay, and balances with `curl`, install `jq` and `uuidgen`, then open a second terminal and run:

```sh
curl -fsS http://localhost:8080/health
./scripts/smoke.sh
```

The smoke check deposits 100,000 and 50,000 paise into two new accounts, transfers 30,000 paise, and replays the transfer. It then checks that a 70,001 paise transfer returns `409 insufficient_funds` and that the balances stay at 70,000 and 80,000 paise. You can point it at another instance by setting `BASE_URL`. The Compose database uses a named volume that survives API and database restarts.

To use a locally installed PostgreSQL 17 without Docker, create an empty database and supply its connection string. Go 1.25 or later is required.

```sh
DATABASE_URL='postgres://wallet:your-password@localhost:5432/wallet?sslmode=disable' go run .
```

`DATABASE_URL` is required. `PORT` defaults to `8080`. The service applies its embedded initial schema at startup. The database role needs permission to create tables in its schema. It also needs permission to read and write the wallet tables.

## HTTP contract

| Request | Body | Success |
| --- | --- | --- |
| `GET /health` | — | `200` with `{"status":"ok"}`. Liveness check without a database query. |
| `POST /accounts` | Empty or `{}` | `201` with `account_id` and `balance_paise: 0`. |
| `POST /accounts/{id}/deposits` | `{"amount_paise": 1000}` | `200` with `transaction_id`, `account_id`, `amount_paise`, and `balance_paise`. |
| `POST /transfers` | `{"sender_account_id":"<uuid>","receiver_account_id":"<uuid>","amount_paise":350}` | `200` with `transaction_id`, both account IDs, `amount_paise`, `sender_balance_paise`, and `receiver_balance_paise`. |
| `GET /accounts/{id}/balance` | — | `200` with `account_id` and `balance_paise`. |

Send `Content-Type: application/json` with a nonempty body. Bodies are limited to 8 KiB. Amounts must be JSON integers between 1 and 9,007,199,254,740,991 inclusive. That same ceiling on each balance keeps the full value exact in standard JavaScript JSON clients. A transfer may spend the entire sender balance. Sender and receiver must differ.

Deposits and transfers require one client-generated UUID in `Idempotency-Key`. Generate a new key for each intended operation. Retry the same operation with the same key after a timeout, a lost response, or a `503`. A successful replay returns the original transaction ID and balances at the time of the operation, even after subsequent writes. UUID casing, JSON field order, and object whitespace do not affect the comparison. Changing any valid operation field or endpoint while reusing a successful key yields `409`. A failed operation leaves its key reusable. Account creation has no idempotency contract.

Errors use `{"error":{"code":"...","message":"..."}}`.

| Status | Codes |
| --- | --- |
| 400 | `invalid_request`, `invalid_account_id`, `invalid_amount`, `invalid_idempotency_key`, `self_transfer` |
| 404 | `account_not_found`, `not_found` |
| 405 | `method_not_allowed`, with an `Allow` header |
| 409 | `insufficient_funds`, `balance_limit_exceeded`, `idempotency_conflict` |
| 413 | `body_too_large` |
| 415 | `unsupported_media_type` |
| 500 | `internal_error` |
| 503 | `temporarily_unavailable`, `outcome_unknown` |

## Correctness and tests

A PostgreSQL transaction locks the idempotency key and checks for a receipt before changing balances. It locks account rows in UUID order, checks funds and the balance ceiling, then writes balances and the receipt before committing. The receipt's primary key covers both write endpoints. Database constraints enforce bounded balances, positive amounts, and unique transaction IDs. An ambiguous commit returns `503 outcome_unknown`. Retrying with the same key can safely establish whether the first attempt committed.

```sh
go test ./...
go vet ./...
docker compose up -d --wait db
TEST_DATABASE_URL='postgres://wallet:wallet-local@127.0.0.1:54329/wallet?sslmode=disable' \
  go test -race -count=1 -v ./...
```

Use a disposable PostgreSQL database with a role that can create schemas. The integration suite creates and drops its own randomly named schema. With `TEST_DATABASE_URL` set, a connection or permission failure fails the test. Coverage includes simultaneous duplicate requests, concurrent overspend, opposite-direction transfers, exact-balance transfer, bounds, reuse of a failed key, rollback after a debit, and replay after reopening the service's database pool.

Docker Compose built and started the API and PostgreSQL 17 locally. The full Go test suite passed under the race detector, including the PostgreSQL integration test. The curl smoke check passed and confirmed balances of 70,000 and 80,000 paise after the rejected overspend. Recovery coverage verifies durable balances and receipts after reopening the application's database pool. Crash recovery for the API process or database remains untested.

## Deploy your own $0 demo

1. Create a [Neon Free project](https://neon.com/pricing). Copy the direct connection string with TLS enabled and retain its SSL and channel binding parameters. Use a dedicated database for the demo.
2. Create a [Render Free web service](https://render.com/docs/free) from this repository and choose Docker. Set `DATABASE_URL` as a secret environment variable in Render. Render supplies `PORT`. Use `/health` as the health check and the included `onrender.com` URL.
3. Use a workspace without a payment method, keep both services on their Free plans, and skip paid add-ons. Render sleeps after inactivity and can take about a minute to wake. Neon compute has monthly limits. Store data in Neon because the Render service filesystem is ephemeral. The `/health` endpoint does not ping Neon.

The public demo uses fictional balances. Anyone with access to the service can create and fund accounts and transfer between accounts they know. Before handling real money, first add authenticated identities and enforce ownership on every debit and balance read. A production wallet also needs deposits triggered by verified payment settlement, rate limits, an immutable ledger and reconciliation, audited migrations, backups with tested restore, and operational monitoring.

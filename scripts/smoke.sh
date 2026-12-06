#!/bin/sh
set -eu

base_url=${BASE_URL:-http://localhost:8080}
sender=$(curl -fsS -X POST "$base_url/accounts" | jq -er '.account_id')
receiver=$(curl -fsS -X POST "$base_url/accounts" | jq -er '.account_id')
deposit_key=$(uuidgen)
transfer_key=$(uuidgen)

deposit=$(curl -fsS -X POST "$base_url/accounts/$sender/deposits" \
  -H 'Content-Type: application/json' -H "Idempotency-Key: $deposit_key" \
  -d '{"amount_paise":100000}')
echo "$deposit" | jq -e --arg id "$sender" \
  '.account_id == $id and .amount_paise == 100000 and .balance_paise == 100000 and (.transaction_id | type == "string")'

curl -fsS -X POST "$base_url/accounts/$receiver/deposits" \
  -H 'Content-Type: application/json' -H "Idempotency-Key: $(uuidgen)" \
  -d '{"amount_paise":50000}' | jq -e '.balance_paise == 50000'

transfer_body=$(jq -nc --arg sender "$sender" --arg receiver "$receiver" \
  '{sender_account_id: $sender, receiver_account_id: $receiver, amount_paise: 30000}')
transfer() {
  curl -fsS -X POST "$base_url/transfers" -H 'Content-Type: application/json' \
    -H "Idempotency-Key: $transfer_key" -d "$transfer_body"
}
receipt=$(transfer)
echo "$receipt" | jq -e --arg sender "$sender" --arg receiver "$receiver" \
  '.sender_account_id == $sender and .receiver_account_id == $receiver and
   .amount_paise == 30000 and .sender_balance_paise == 70000 and .receiver_balance_paise == 80000 and
   (.transaction_id | type == "string")'
test "$(transfer | jq -S -c .)" = "$(echo "$receipt" | jq -S -c .)"

overdraw=$(echo "$transfer_body" | jq -c '.amount_paise = 70001')
failure=$(curl -sS -w '\n%{http_code}' -X POST "$base_url/transfers" \
  -H 'Content-Type: application/json' -H "Idempotency-Key: $(uuidgen)" -d "$overdraw")
test "$(printf '%s\n' "$failure" | tail -n 1)" = "409"
printf '%s\n' "$failure" | sed '$d' | jq -e '.error.code == "insufficient_funds"'

curl -fsS "$base_url/accounts/$sender/balance" | jq -e '.balance_paise == 70000'
curl -fsS "$base_url/accounts/$receiver/balance" | jq -e '.balance_paise == 80000'
echo "Wallet smoke check passed."

CREATE TABLE IF NOT EXISTS accounts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    balance_paise bigint NOT NULL DEFAULT 0 CHECK (balance_paise BETWEEN 0 AND 9007199254740991)
);

CREATE TABLE IF NOT EXISTS receipts (
    idempotency_key uuid PRIMARY KEY,
    transaction_id uuid UNIQUE NOT NULL DEFAULT gen_random_uuid(),
    created_at timestamptz NOT NULL DEFAULT now(),
    kind text NOT NULL CHECK (kind IN ('deposit', 'transfer')),
    account_id uuid NOT NULL REFERENCES accounts(id),
    receiver_id uuid REFERENCES accounts(id),
    amount_paise bigint NOT NULL CHECK (amount_paise BETWEEN 1 AND 9007199254740991),
    balance_paise bigint NOT NULL CHECK (balance_paise BETWEEN 0 AND 9007199254740991),
    receiver_balance_paise bigint CHECK (receiver_balance_paise BETWEEN 0 AND 9007199254740991),
    CHECK ((kind = 'deposit' AND receiver_id IS NULL AND receiver_balance_paise IS NULL) OR
           (kind = 'transfer' AND receiver_id IS NOT NULL AND receiver_id <> account_id
            AND receiver_balance_paise IS NOT NULL))
);

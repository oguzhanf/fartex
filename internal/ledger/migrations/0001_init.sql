CREATE TABLE ledger_meta (
    key text PRIMARY KEY,
    value text NOT NULL
);

INSERT INTO ledger_meta (key, value) VALUES ('created_at', now()::text);

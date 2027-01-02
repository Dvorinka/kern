-- +goose Up
CREATE TABLE instance_settings (
    key        text PRIMARY KEY,
    value      text NOT NULL DEFAULT '',
    ciphertext bytea,
    nonce      bytea,
    is_secret  boolean NOT NULL DEFAULT false,
    revision   bigint NOT NULL DEFAULT 1,
    source     text NOT NULL DEFAULT 'api',
    updated_by uuid REFERENCES users (id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS instance_settings;

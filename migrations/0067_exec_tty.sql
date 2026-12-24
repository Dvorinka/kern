-- +goose Up
-- Optional PTY framing for live exec (R8.2): line-mode stays the default for
-- scripted `kern ssh -c` calls; tty=true allocates a PTY and tracks the
-- client's terminal size for resize forwarding.
ALTER TABLE exec_requests ADD COLUMN IF NOT EXISTS tty boolean NOT NULL DEFAULT false;
ALTER TABLE exec_requests ADD COLUMN IF NOT EXISTS tty_cols integer NOT NULL DEFAULT 80;
ALTER TABLE exec_requests ADD COLUMN IF NOT EXISTS tty_rows integer NOT NULL DEFAULT 24;

-- +goose Down
ALTER TABLE exec_requests DROP COLUMN IF EXISTS tty_rows;
ALTER TABLE exec_requests DROP COLUMN IF EXISTS tty_cols;
ALTER TABLE exec_requests DROP COLUMN IF EXISTS tty;

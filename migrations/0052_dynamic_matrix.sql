-- +goose Up
-- Dynamic matrix jobs start as a single waiting placeholder carrying the raw
-- matrix expression/template. AdvanceRun replaces the placeholder with the
-- expanded matrix jobs once the job's needs are terminal.
ALTER TABLE jobs
    ADD COLUMN dynamic_matrix_expr text NOT NULL DEFAULT '',
    ADD COLUMN dynamic_matrix_spec jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE jobs
    DROP COLUMN dynamic_matrix_expr,
    DROP COLUMN dynamic_matrix_spec;

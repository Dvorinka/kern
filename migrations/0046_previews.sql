-- +goose Up
-- Live previews bind one explicitly declared job-container port to one
-- capability URL. The token itself is never stored; only its hash is. Rows
-- survive the job for audit/history, while state and expiry decide access.
CREATE TABLE previews (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    project_id   uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    run_id       uuid NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    job_id       uuid NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    created_by   uuid REFERENCES users(id) ON DELETE SET NULL,
    port         integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    token_hash   text NOT NULL UNIQUE,
    state        text NOT NULL DEFAULT 'pending'
                 CHECK (state IN ('pending', 'live', 'ended', 'revoked')),
    last_seen_at timestamptz,
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX previews_job_idx ON previews (job_id, state);
CREATE UNIQUE INDEX previews_job_port_active_idx ON previews (job_id, port)
    WHERE revoked_at IS NULL AND state IN ('pending', 'live');
CREATE INDEX previews_org_created_idx ON previews (org_id, created_at DESC);

-- A job container is the only backend a preview can mean. Jobs reach terminal
-- states through several independent paths (runner finish, user cancellation,
-- lease expiry, timeout and orphan sweeps), so the lifecycle invariant belongs
-- beside the status transition rather than in one API handler.
-- +goose StatementBegin
CREATE FUNCTION end_previews_for_terminal_job() RETURNS trigger AS $$
BEGIN
    IF NEW.status IN ('completed', 'cancelled', 'skipped')
       AND OLD.status IS DISTINCT FROM NEW.status THEN
        UPDATE previews SET state = 'ended'
        WHERE job_id = NEW.id AND state IN ('pending', 'live');
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER jobs_end_previews
AFTER UPDATE OF status ON jobs
FOR EACH ROW EXECUTE FUNCTION end_previews_for_terminal_job();

-- +goose Down
DROP TRIGGER jobs_end_previews ON jobs;
DROP FUNCTION end_previews_for_terminal_job();
DROP TABLE previews;

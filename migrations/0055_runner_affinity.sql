-- +goose Up
-- Recent project placement per runner: ClaimJob uses it as a soft tiebreak
-- among equally utilized runners so a job tends to land on the peer whose
-- local cache, mirrors and BuildKit layers ran the same project most recently.
CREATE TABLE runner_project_affinity (
    runner_id   uuid        NOT NULL REFERENCES runners(id) ON DELETE CASCADE,
    project_id  uuid        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    last_job_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (runner_id, project_id)
);

-- +goose Down
DROP TABLE runner_project_affinity;

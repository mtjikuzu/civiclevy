-- +goose Up
CREATE TABLE verification_check (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    application      text        NOT NULL REFERENCES party_application(reference),
    revision         integer     NOT NULL CHECK (revision >= 1),
    provider         text        NOT NULL CHECK (length(provider) > 0),
    cycle            integer     NOT NULL CHECK (cycle >= 1),
    attempt          integer     NOT NULL CHECK (attempt >= 1),
    outcome          text        NOT NULL CHECK (outcome IN (
                         'pending', 'passed', 'failed', 'inapplicable',
                         'missing_evidence', 'blocked', 'unavailable',
                         'timeout', 'malformed'
                     )),
    reason           text        NOT NULL DEFAULT '',
    attempted_at     timestamptz NOT NULL,
    deadline         timestamptz,
    next_retry       timestamptz,
    resolved_at      timestamptz,
    evidence_token   text        NOT NULL DEFAULT '',
    basis_reference  text        NOT NULL DEFAULT '',
    exhausted        boolean     NOT NULL DEFAULT false,
    updated_at       timestamptz NOT NULL,
    CONSTRAINT verification_check_attempt_key
        UNIQUE (application, revision, provider, cycle, attempt),
    CONSTRAINT verification_check_retry_scheduled CHECK (
        next_retry IS NULL OR (outcome IN ('unavailable', 'timeout', 'malformed')
                               AND exhausted = false)
    )
);

CREATE INDEX verification_check_pending_idx
    ON verification_check (deadline) WHERE outcome = 'pending';

CREATE INDEX verification_check_retry_idx
    ON verification_check (next_retry) WHERE next_retry IS NOT NULL;

CREATE INDEX verification_check_latest_idx
    ON verification_check (application, revision, provider, cycle DESC, attempt DESC);

-- +goose Down
DROP TABLE verification_check;

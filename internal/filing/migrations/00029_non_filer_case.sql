-- +goose Up
-- Filing's record of non-filer case requests sent to Enforcement, the
-- obligations each request covers, and the relief checks skipped because the
-- relief hold view was not fresh. One request exists per registration and
-- scope key, so a rerun cannot create a second.
CREATE TABLE filing.non_filer_case_request (
    reference                  text        PRIMARY KEY CHECK (length(reference) > 0),
    registration_reference     text        NOT NULL CHECK (length(registration_reference) > 0),
    taxpayer_reference         text        NOT NULL CHECK (length(taxpayer_reference) > 0),
    tax_type                   text        NOT NULL CHECK (length(tax_type) > 0),
    scope_key                  text        NOT NULL CHECK (length(scope_key) > 0),
    collection_actions_blocked boolean     NOT NULL,
    requested_on               text        NOT NULL
                               CHECK (requested_on ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    CONSTRAINT non_filer_case_request_scope_key
        UNIQUE (registration_reference, scope_key)
);
ALTER TABLE filing.non_filer_case_request OWNER TO civiclevy_owner;

REVOKE ALL ON filing.non_filer_case_request
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.non_filer_case_request
    TO civiclevy_filing_runtime;

CREATE TABLE filing.non_filer_case_request_obligation (
    request    text NOT NULL REFERENCES filing.non_filer_case_request(reference),
    obligation text NOT NULL REFERENCES filing.obligation(reference),
    PRIMARY KEY (request, obligation),
    CONSTRAINT non_filer_case_request_obligation_unique UNIQUE (obligation)
);
ALTER TABLE filing.non_filer_case_request_obligation OWNER TO civiclevy_owner;

REVOKE ALL ON filing.non_filer_case_request_obligation
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.non_filer_case_request_obligation
    TO civiclevy_filing_runtime;

CREATE TABLE filing.relief_check_skip (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_window timestamptz NOT NULL,
    obligation text        NOT NULL REFERENCES filing.obligation(reference),
    reason     text        NOT NULL CHECK (length(reason) > 0),
    CONSTRAINT relief_check_skip_window_obligation_key UNIQUE (run_window, obligation)
);
ALTER TABLE filing.relief_check_skip OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.relief_check_skip_id_seq OWNER TO civiclevy_owner;

CREATE INDEX relief_check_skip_obligation_idx
    ON filing.relief_check_skip (obligation);

REVOKE ALL ON filing.relief_check_skip
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.relief_check_skip_id_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.relief_check_skip
    TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.relief_check_skip_id_seq
    TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.relief_check_skip_obligation_idx;
DROP TABLE filing.relief_check_skip;
DROP TABLE filing.non_filer_case_request_obligation;
DROP TABLE filing.non_filer_case_request;

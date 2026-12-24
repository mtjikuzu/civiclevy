-- +goose Up
-- Members of a group extension request and the eligibility recorded when the
-- request was proposed. A member outside the proposer's scope or without an
-- obligation for the period stays listed with its reason.
CREATE TABLE filing.group_extension_member (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request           text        NOT NULL REFERENCES filing.request(reference),
    tin               text        NOT NULL CHECK (length(tin) > 0),
    obligation        text        NOT NULL DEFAULT '',
    eligibility       text        NOT NULL CHECK (eligibility IN ('eligible', 'ineligible')),
    reason            text        NOT NULL DEFAULT '',
    previous_due_date text        NOT NULL DEFAULT '',
    new_due_date      text        NOT NULL DEFAULT '',
    CONSTRAINT group_extension_member_request_tin_key UNIQUE (request, tin)
);
ALTER TABLE filing.group_extension_member OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.group_extension_member_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.group_extension_member FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.group_extension_member_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE ON filing.group_extension_member TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.group_extension_member_id_seq TO civiclevy_filing_runtime;

CREATE INDEX group_extension_member_request_idx
    ON filing.group_extension_member (request, id);

-- +goose Down
DROP INDEX group_extension_member_request_idx;
DROP TABLE filing.group_extension_member;

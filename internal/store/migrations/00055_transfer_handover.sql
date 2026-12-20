-- +goose Up
-- Handover records the requester, approver and evidence snapshot on a transfer
-- case, grants the receiving office scoped dossier access derived from the
-- transferred state, and creates exactly one acceptance task per transfer.
ALTER TABLE transfer_case
    ADD COLUMN requested_by       text        NOT NULL DEFAULT '',
    ADD COLUMN approved_by        text        NOT NULL DEFAULT '',
    ADD COLUMN approved_at        timestamptz,
    ADD COLUMN evidence_references text[]     NOT NULL DEFAULT '{}'::text[];

ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_state_check;
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_state_check
    CHECK (state IN ('pending', 'transferred'));
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_handover_check CHECK (
        (state = 'pending' AND approved_by = '' AND approved_at IS NULL)
        OR (state = 'transferred' AND length(approved_by) > 0 AND approved_at IS NOT NULL)
    );
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_independent_approver_check CHECK (
        approved_by = '' OR approved_by <> requested_by
    );

CREATE TABLE transfer_dossier_grant (
    transfer   text        NOT NULL REFERENCES transfer_case(reference),
    taxpayer   text        NOT NULL REFERENCES taxpayer(reference),
    office     text        NOT NULL CHECK (length(office) > 0),
    granted_at timestamptz NOT NULL,
    PRIMARY KEY (transfer, office)
);
CREATE INDEX transfer_dossier_grant_office_idx
    ON transfer_dossier_grant (taxpayer, office);

CREATE TABLE transfer_acceptance_task (
    reference           text        PRIMARY KEY CHECK (length(reference) > 0),
    transfer            text        NOT NULL UNIQUE REFERENCES transfer_case(reference),
    taxpayer            text        NOT NULL REFERENCES taxpayer(reference),
    office              text        NOT NULL CHECK (length(office) > 0),
    state               text        NOT NULL CHECK (state IN ('pending')),
    evidence_references text[]      NOT NULL DEFAULT '{}'::text[],
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL
);
CREATE INDEX transfer_acceptance_task_office_idx
    ON transfer_acceptance_task (office, created_at, reference);

-- +goose Down
DROP INDEX IF EXISTS transfer_acceptance_task_office_idx;
DROP TABLE transfer_acceptance_task;
DROP INDEX IF EXISTS transfer_dossier_grant_office_idx;
DROP TABLE transfer_dossier_grant;
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_independent_approver_check;
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_handover_check;
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_state_check;
UPDATE transfer_case
SET state = 'pending', approved_by = '', approved_at = NULL, evidence_references = '{}'::text[]
WHERE state = 'transferred';
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_state_check CHECK (state IN ('pending'));
ALTER TABLE transfer_case
    DROP COLUMN evidence_references,
    DROP COLUMN approved_at,
    DROP COLUMN approved_by,
    DROP COLUMN requested_by;
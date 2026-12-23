-- +goose Up
-- A suspension proposal can carry a pack reason code, an end date and its
-- evidence references. The supervisor's approval copies them into the pending
-- case so expiry warnings, extensions and review run on the routed path.
ALTER TABLE type_registration_status_request
    ADD COLUMN reason_code text NOT NULL DEFAULT '',
    ADD COLUMN end_date date,
    ADD COLUMN evidence_references text[] NOT NULL DEFAULT '{}'::text[],
    ADD CONSTRAINT type_status_request_end_date_reason_check
        CHECK (end_date IS NULL OR length(btrim(reason_code)) > 0);

-- +goose Down
ALTER TABLE type_registration_status_request
    DROP CONSTRAINT type_status_request_end_date_reason_check,
    DROP COLUMN evidence_references,
    DROP COLUMN end_date,
    DROP COLUMN reason_code;

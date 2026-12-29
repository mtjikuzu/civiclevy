-- +goose Up
-- A payout account held by someone other than the taxpayer is recorded at a
-- branch with a pack basis and evidence digest, then needs two officer
-- approvals before verification. Existing accounts keep their current shape.
ALTER TABLE payments.payout_account
    ADD COLUMN third_party                  boolean     NOT NULL DEFAULT false,
    ADD COLUMN third_party_basis            text        NOT NULL DEFAULT '',
    ADD COLUMN third_party_evidence_sha256  text        NOT NULL DEFAULT '',
    ADD COLUMN third_party_approval_state   text        NOT NULL DEFAULT 'not_required',
    ADD COLUMN third_party_recorded_by      text        NOT NULL DEFAULT '',
    ADD COLUMN third_party_recorded_office  text        NOT NULL DEFAULT '',
    ADD COLUMN third_party_recorded_at      timestamptz;

ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_step_up_reference_check;
ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_step_up_reference_check
    CHECK (length(btrim(step_up_reference)) > 0 OR third_party);

ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_third_party_check CHECK (
    (third_party
        AND third_party_approval_state IN ('pending', 'approved')
        AND length(btrim(third_party_basis)) > 0
        AND third_party_evidence_sha256 ~ '^[0-9a-f]{64}$'
        AND length(btrim(third_party_recorded_by)) > 0
        AND length(btrim(third_party_recorded_office)) > 0
        AND third_party_recorded_at IS NOT NULL)
    OR
    (NOT third_party
        AND third_party_basis = ''
        AND third_party_evidence_sha256 = ''
        AND third_party_approval_state = 'not_required'
        AND third_party_recorded_by = ''
        AND third_party_recorded_office = ''
        AND third_party_recorded_at IS NULL)
);

-- +goose Down
ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_third_party_check;
ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_step_up_reference_check;
UPDATE payments.payout_account SET step_up_reference = 'removed' WHERE length(btrim(step_up_reference)) = 0;
ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_step_up_reference_check
    CHECK (length(btrim(step_up_reference)) > 0);
ALTER TABLE payments.payout_account
    DROP COLUMN third_party_recorded_at,
    DROP COLUMN third_party_recorded_office,
    DROP COLUMN third_party_recorded_by,
    DROP COLUMN third_party_approval_state,
    DROP COLUMN third_party_evidence_sha256,
    DROP COLUMN third_party_basis,
    DROP COLUMN third_party;

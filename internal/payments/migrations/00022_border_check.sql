-- +goose Up
-- A tourist claim moves from issue through a border check to an exit validation,
-- an inspection, a rejection or expiry. The rejection reason is kept on the
-- claim so reads show why it stopped.
ALTER TABLE payments.tourist_claim
    ADD COLUMN reason text NOT NULL DEFAULT '' CHECK (length(reason) = 0 OR length(btrim(reason)) > 0);
ALTER TABLE payments.tourist_claim DROP CONSTRAINT tourist_claim_state_check;
ALTER TABLE payments.tourist_claim ADD CONSTRAINT tourist_claim_state_check
    CHECK (state IN ('issued', 'at_border', 'exit_validated', 'inspection_required', 'rejected_border', 'expired'));

-- One border check per claim, opened with the claim's verification code and
-- followed by an inspection when the pack requires one.
CREATE TABLE payments.border_check (
    reference          text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    claim              text        NOT NULL UNIQUE REFERENCES payments.tourist_claim(reference),
    officer            text        NOT NULL CHECK (length(btrim(officer)) > 0),
    residency_rule     text        NOT NULL CHECK (length(btrim(residency_rule)) > 0),
    state              text        NOT NULL CHECK (state IN ('inspection_required', 'exit_validated', 'rejected_border', 'expired')),
    reason             text        NOT NULL DEFAULT '' CHECK (length(reason) = 0 OR length(btrim(reason)) > 0),
    inspection_officer text        NOT NULL DEFAULT '' CHECK (length(inspection_officer) = 0 OR length(btrim(inspection_officer)) > 0),
    opened_at          timestamptz NOT NULL,
    decided_at         timestamptz,
    revision           integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CHECK ((state = 'rejected_border') = (length(btrim(reason)) > 0)),
    CHECK ((state IN ('exit_validated', 'rejected_border')) = (decided_at IS NOT NULL))
);

ALTER TABLE payments.border_check OWNER TO civiclevy_owner;
REVOKE ALL ON payments.border_check FROM PUBLIC, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.border_check TO civiclevy_payments_runtime;
GRANT UPDATE (state, reason, inspection_officer, decided_at, revision)
    ON payments.border_check TO civiclevy_payments_runtime;
GRANT UPDATE (state, reason, revision) ON payments.tourist_claim TO civiclevy_payments_runtime;

-- +goose Down
REVOKE UPDATE (state, reason, revision) ON payments.tourist_claim FROM civiclevy_payments_runtime;
DROP TABLE payments.border_check;
ALTER TABLE payments.tourist_claim DROP CONSTRAINT tourist_claim_state_check;
ALTER TABLE payments.tourist_claim ADD CONSTRAINT tourist_claim_state_check
    CHECK (state IN ('issued'));
ALTER TABLE payments.tourist_claim DROP COLUMN reason;

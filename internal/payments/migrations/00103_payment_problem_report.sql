-- +goose Up
-- A cleared payment reported as a problem moves to return_reported and then
-- settles as reversed, or returns to cleared when the ledger closes the
-- problem without reversing it. Each cleared part records whether the ledger
-- reversed it and carries at most one problem report.
ALTER TABLE payments.payment DROP CONSTRAINT payment_state_check;
ALTER TABLE payments.payment ADD CONSTRAINT payment_state_check
    CHECK (state IN ('received', 'cleared', 'cancelled', 'return_reported', 'reversed'));

ALTER TABLE payments.payment_part_outcome
    ADD COLUMN reversed_at timestamptz;

CREATE TABLE payments.payment_problem_report (
    payment_reference text        NOT NULL REFERENCES payments.payment(reference),
    part_reference    text        NOT NULL UNIQUE
        REFERENCES payments.payment_part_outcome(reference),
    part_number       integer     NOT NULL CHECK (part_number >= 1),
    class             text        NOT NULL CHECK
        (class IN ('dishonoured', 'unclaimed', 'written_back', 'fraudulent')),
    source_party      text        NOT NULL CHECK (source_party IN ('authority', 'taxpayer')),
    state             text        NOT NULL CHECK (state IN ('reported', 'reversed', 'closed')),
    revision          integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    PRIMARY KEY (payment_reference, part_number),
    FOREIGN KEY (payment_reference, part_number)
        REFERENCES payments.payment_part_outcome (payment_reference, part_number)
);

ALTER TABLE payments.payment_problem_report OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payment_problem_report FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.payment_problem_report TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payment_problem_report;
ALTER TABLE payments.payment_part_outcome DROP COLUMN reversed_at;
UPDATE payments.payment SET state = 'cleared'
    WHERE state IN ('return_reported', 'reversed');
ALTER TABLE payments.payment DROP CONSTRAINT payment_state_check;
ALTER TABLE payments.payment ADD CONSTRAINT payment_state_check
    CHECK (state IN ('received', 'cleared', 'cancelled'));

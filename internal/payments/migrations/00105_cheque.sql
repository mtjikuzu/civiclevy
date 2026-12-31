-- +goose Up
-- A cheque register records each cheque's drawer, drawer bank, number, kind
-- and maturity day, its state and the recorded payment it settles. A cheque
-- number is unique within its drawer bank. A cheque recorded on a counter
-- payment joins the deposit slip and becomes deposited; it clears when the
-- bank line that presents it is matched.
CREATE TABLE payments.cheque (
    reference text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    payment text NOT NULL,
    drawer text NOT NULL CHECK (length(btrim(drawer)) > 0),
    drawer_bank text NOT NULL CHECK (length(btrim(drawer_bank)) > 0),
    cheque_number text NOT NULL CHECK (length(btrim(cheque_number)) > 0),
    kind text NOT NULL CHECK (length(btrim(kind)) > 0),
    maturity_day date NOT NULL,
    state text NOT NULL CHECK (state IN ('received', 'deposited', 'cleared')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT cheque_payment_key UNIQUE (payment),
    CONSTRAINT cheque_drawer_bank_number_key UNIQUE (drawer_bank, cheque_number),
    CONSTRAINT cheque_payment_fk FOREIGN KEY (payment)
        REFERENCES payments.payment(reference)
);

CREATE INDEX cheque_state_idx ON payments.cheque (state, reference);

ALTER TABLE payments.cheque OWNER TO civiclevy_owner;
REVOKE ALL ON payments.cheque FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.cheque TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.cheque;

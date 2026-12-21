-- +goose Up
CREATE TABLE vat_frequency_change (
    reference text PRIMARY KEY,
    registration text NOT NULL REFERENCES type_registration(reference),
    previous_frequency text NOT NULL,
    frequency text NOT NULL CHECK (frequency <> previous_frequency),
    proposed_start date NOT NULL,
    state text NOT NULL CHECK (state IN ('pending','returned','commissioner_escalation','approved','rejected','withdrawn')),
    revision integer NOT NULL CHECK (revision > 0),
    proposed_by text NOT NULL,
    recommended_by text,
    decided_by text,
    guard jsonb NOT NULL,
    created_at timestamptz NOT NULL,
    CHECK (recommended_by IS DISTINCT FROM proposed_by),
    CHECK (decided_by IS DISTINCT FROM proposed_by),
    CHECK (decided_by IS NULL OR decided_by IS DISTINCT FROM recommended_by),
    CHECK ((state IN ('approved','rejected')) = (decided_by IS NOT NULL)),
    CHECK (state NOT IN ('commissioner_escalation','approved','rejected') OR recommended_by IS NOT NULL)
);
CREATE UNIQUE INDEX vat_frequency_open ON vat_frequency_change(registration)
    WHERE state IN ('pending','returned','commissioner_escalation');

-- Local Filing receives a dated schedule segment, leaving existing periods intact.
CREATE TABLE filing_frequency_instruction (
    change_ref text PRIMARY KEY REFERENCES vat_frequency_change(reference),
    registration text NOT NULL REFERENCES type_registration(reference),
    frequency text NOT NULL,
    effective_start date NOT NULL,
    applied_at timestamptz NOT NULL,
    UNIQUE (registration, effective_start)
);

-- +goose Down
DROP TABLE filing_frequency_instruction;
DROP TABLE vat_frequency_change;

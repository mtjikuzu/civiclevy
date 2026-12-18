-- +goose Up
-- A suspension case binds one active tax type while its clearance checks run
-- and until an independent final checker executes or closes it. Only one
-- non-terminal case may be pending for a tax type at a time.
CREATE TABLE suspension_case (
    reference     text        PRIMARY KEY CHECK (length(reference) > 0),
    registration  text        NOT NULL REFERENCES type_registration(reference),
    tax_type      text        NOT NULL CHECK (length(tax_type) > 0 AND length(tax_type) <= 40),
    state         text        NOT NULL CHECK (state IN (
                      'opened', 'checks_recorded', 'blocked', 'cleared',
                      'executed', 'rejected', 'withdrawn'
                  )),
    revision      integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    supervisor    text        NOT NULL CHECK (length(supervisor) > 0),
    reason        text        NOT NULL CHECK (length(reason) > 0),
    final_checker text        NOT NULL DEFAULT '',
    executed_at   timestamptz,
    closed_at     timestamptz,
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL
);

CREATE UNIQUE INDEX suspension_case_one_pending_per_type
    ON suspension_case (tax_type)
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared');

CREATE INDEX suspension_case_registration_idx
    ON suspension_case (registration, created_at, reference);

-- One recorded outcome for each of the three clearance checks on a case.
CREATE TABLE suspension_check (
    case_ref     text        NOT NULL REFERENCES suspension_case(reference) ON DELETE CASCADE,
    check_kind   text        NOT NULL CHECK (check_kind IN ('open_cases', 'unposted_returns', 'balances')),
    outcome      text        NOT NULL CHECK (outcome IN ('pending', 'passed', 'failed', 'escalated')),
    detail       jsonb       NOT NULL DEFAULT '{}'::jsonb,
    evaluated_at timestamptz,
    PRIMARY KEY (case_ref, check_kind),
    CONSTRAINT suspension_check_detail_object CHECK (jsonb_typeof(detail) = 'object')
);

-- Pause instructions queued to Filing when a suspension executes.
CREATE TABLE filing_instruction (
    reference       text        PRIMARY KEY CHECK (length(reference) > 0),
    case_ref        text        NOT NULL REFERENCES suspension_case(reference),
    registration    text        NOT NULL REFERENCES type_registration(reference),
    taxpayer        text        NOT NULL REFERENCES taxpayer(reference),
    tax_type        text        NOT NULL CHECK (length(tax_type) > 0),
    instruction     text        NOT NULL CHECK (instruction IN ('pause', 'resume')),
    created_at      timestamptz NOT NULL,
    CONSTRAINT filing_instruction_case_instruction_key UNIQUE (case_ref, instruction)
);

-- Conflicting maintenance and transfers against a tax type are refused at the
-- database layer while a suspension case is pending. Execution marks the case
-- executed before transitioning the registration, so the final suspension
-- update is allowed.
-- +goose StatementBegin
CREATE FUNCTION enforce_suspension_type_lock() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    pending_ref text;
BEGIN
    SELECT reference INTO pending_ref
    FROM suspension_case
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared')
      AND (registration = OLD.reference OR tax_type = OLD.type)
    LIMIT 1;
    IF pending_ref IS NOT NULL THEN
        RAISE EXCEPTION 'suspension_lock: tax type % is locked by suspension case %', OLD.type, pending_ref
            USING ERRCODE = 'CV001';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER type_registration_suspension_lock
    BEFORE UPDATE OR DELETE ON type_registration
    FOR EACH ROW EXECUTE FUNCTION enforce_suspension_type_lock();

-- +goose Down
DROP TRIGGER IF EXISTS type_registration_suspension_lock ON type_registration;
DROP FUNCTION IF EXISTS enforce_suspension_type_lock();
DROP TABLE IF EXISTS filing_instruction;
DROP TABLE IF EXISTS suspension_check;
DROP INDEX IF EXISTS suspension_case_registration_idx;
DROP INDEX IF EXISTS suspension_case_one_pending_per_type;
DROP TABLE IF EXISTS suspension_case;

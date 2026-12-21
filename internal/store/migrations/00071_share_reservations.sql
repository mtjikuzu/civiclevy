-- +goose Up
-- Shared reservations for competing registration workflows. Whole-taxpayer
-- locks have a NULL registration; account locks name the specific registration.
CREATE TABLE registration_reservation (
    taxpayer     text        NOT NULL REFERENCES taxpayer(reference),
    registration text,
    holder_kind  text        NOT NULL CHECK (holder_kind IN (
                     'maintenance', 'document_change', 'type_edit',
                     'suspension', 'closure', 'transfer'
                 )),
    holder_id    text        NOT NULL CHECK (length(holder_id) > 0),
    created_at   timestamptz NOT NULL,
    CHECK (registration IS NULL OR length(registration) > 0)
);

CREATE UNIQUE INDEX registration_reservation_taxpayer_idx
    ON registration_reservation (taxpayer) WHERE registration IS NULL;
CREATE UNIQUE INDEX registration_reservation_account_idx
    ON registration_reservation (taxpayer, registration) WHERE registration IS NOT NULL;

-- Key the pending suspension case to its actual registration, never a shared
-- tax type code, so unrelated holders of the same tax type stay independent.
DROP INDEX IF EXISTS suspension_case_one_pending_per_type;
CREATE UNIQUE INDEX suspension_case_one_pending_per_registration
    ON suspension_case (registration)
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION enforce_suspension_type_lock() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    pending_ref text;
BEGIN
    SELECT reference INTO pending_ref
    FROM suspension_case
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared')
      AND registration = OLD.reference
    LIMIT 1;
    IF pending_ref IS NOT NULL THEN
        RAISE EXCEPTION 'suspension_lock: registration % is locked by suspension case %', OLD.reference, pending_ref
            USING ERRCODE = 'CV001';
    END IF;
    IF OLD.frequency IS NOT NULL AND length(OLD.frequency) > 0
       AND OLD.state IN ('active', 'suspended') THEN
        SELECT c.reference INTO pending_ref
        FROM taxpayer_status_request c
        WHERE c.taxpayer = OLD.taxpayer
          AND c.decision_state = 'pending'
          AND c.proposed_state IN ('deregistered', 'deceased')
        ORDER BY c.created_at, c.reference
        LIMIT 1;
        IF pending_ref IS NOT NULL THEN
            RAISE EXCEPTION 'suspension_lock: registration % is locked by deregistration case %', OLD.reference, pending_ref
                USING ERRCODE = 'CV001';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS suspension_case_one_pending_per_registration;
CREATE UNIQUE INDEX suspension_case_one_pending_per_type
    ON suspension_case (tax_type)
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION enforce_suspension_type_lock() RETURNS trigger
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
    IF OLD.frequency IS NOT NULL AND length(OLD.frequency) > 0
       AND OLD.state IN ('active', 'suspended') THEN
        SELECT c.reference INTO pending_ref
        FROM taxpayer_status_request c
        WHERE c.taxpayer = OLD.taxpayer
          AND c.decision_state = 'pending'
          AND c.proposed_state IN ('deregistered', 'deceased')
        ORDER BY c.created_at, c.reference
        LIMIT 1;
        IF pending_ref IS NOT NULL THEN
            RAISE EXCEPTION 'suspension_lock: tax type % is locked by deregistration case %', OLD.frequency, pending_ref
                USING ERRCODE = 'CV001';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

DROP TABLE registration_reservation;

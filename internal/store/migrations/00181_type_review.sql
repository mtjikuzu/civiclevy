-- +goose Up
-- Existing requests used a single independent checker.
ALTER TABLE type_registration ADD COLUMN review_chain text[] NOT NULL DEFAULT ARRAY['checker']
    CHECK (cardinality(review_chain) > 0 AND review_chain <@ ARRAY['checker','supervisor']);

CREATE TABLE type_review_decision (
    registration text NOT NULL REFERENCES type_registration(reference),
    tier integer NOT NULL CHECK (tier > 0),
    reviewer_role text NOT NULL,
    principal text NOT NULL CHECK (length(principal) > 0),
    decision text NOT NULL CHECK (decision IN ('approved','rejected')),
    reason text NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (registration, tier),
    UNIQUE (registration, principal)
);

ALTER TABLE legal_referral ADD COLUMN registration text REFERENCES type_registration(reference);
DROP INDEX legal_referral_one_open_application;
CREATE UNIQUE INDEX legal_referral_one_open_application ON legal_referral(application)
    WHERE state='open' AND registration IS NULL;
CREATE UNIQUE INDEX legal_referral_one_open_type ON legal_referral(registration)
    WHERE state='open' AND registration IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION reject_type_review_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'type review records are immutable';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER immutable_review_chain BEFORE UPDATE OF review_chain ON type_registration
    FOR EACH ROW WHEN (OLD.review_chain IS DISTINCT FROM NEW.review_chain) EXECUTE FUNCTION reject_type_review_change();
CREATE TRIGGER immutable_referral_target BEFORE UPDATE OF registration ON legal_referral
    FOR EACH ROW WHEN (OLD.registration IS DISTINCT FROM NEW.registration) EXECUTE FUNCTION reject_type_review_change();
CREATE TRIGGER immutable_type_review BEFORE UPDATE OR DELETE ON type_review_decision
    FOR EACH ROW EXECUTE FUNCTION reject_type_review_change();

-- +goose StatementBegin
CREATE FUNCTION check_type_review() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    request type_registration%ROWTYPE;
BEGIN
    SELECT * INTO STRICT request FROM type_registration WHERE reference=NEW.registration FOR UPDATE;
    IF request.state <> 'pending' OR request.review_chain[NEW.tier] IS DISTINCT FROM NEW.reviewer_role
       OR request.requester = NEW.principal
       OR EXISTS (SELECT FROM type_registration_contributor WHERE registration=NEW.registration AND principal=NEW.principal)
       OR EXISTS (SELECT FROM legal_referral WHERE registration=NEW.registration AND state='open')
       OR NEW.tier <> 1 + (SELECT count(*) FROM type_review_decision WHERE registration=NEW.registration AND decision='approved') THEN
        RAISE EXCEPTION 'invalid type review';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER valid_type_review BEFORE INSERT ON type_review_decision
    FOR EACH ROW EXECUTE FUNCTION check_type_review();

-- +goose Down
DROP TABLE type_review_decision;
DROP FUNCTION check_type_review();
DROP TRIGGER immutable_review_chain ON type_registration;
DROP TRIGGER immutable_referral_target ON legal_referral;
DROP FUNCTION reject_type_review_change();
DROP INDEX legal_referral_one_open_application;
ALTER TABLE legal_referral DROP COLUMN registration;
CREATE UNIQUE INDEX legal_referral_one_open_application ON legal_referral(application) WHERE state='open';
ALTER TABLE type_registration DROP COLUMN review_chain;

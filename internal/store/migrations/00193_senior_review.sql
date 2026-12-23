-- +goose Up
ALTER TABLE party_application
    ADD COLUMN escalated_by text NOT NULL DEFAULT '',
    ADD COLUMN partial_approver text NOT NULL DEFAULT '',
    ADD CONSTRAINT independent_escalation CHECK (
        escalated_by = '' OR escalated_by NOT IN (owner, maker)),
    ADD CONSTRAINT independent_partial CHECK (
        partial_approver = '' OR (escalated_by <> '' AND partial_approver NOT IN (owner, maker, escalated_by))),
    ADD CONSTRAINT senior_hold CHECK (
        ('senior_review' = ANY(holds)) = (escalated_by <> '' AND state IN ('submitted','held'))
        AND (escalated_by = '' OR state <> 'submitted'));

-- +goose StatementBegin
CREATE FUNCTION enforce_senior_separation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM party_application_contributor
               WHERE application = NEW.reference AND principal IN (NEW.escalated_by, NEW.partial_approver)) THEN
        RAISE EXCEPTION 'contributor cannot escalate or sign off' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER senior_separation BEFORE UPDATE OF escalated_by, partial_approver ON party_application
    FOR EACH ROW EXECUTE FUNCTION enforce_senior_separation();

-- +goose StatementBegin
CREATE FUNCTION enforce_senior_decision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM party_application a
               WHERE a.reference = NEW.target AND a.revision = NEW.target_revision
                 AND a.escalated_by <> ''
                 AND (NEW.actor IN (a.owner, a.maker, a.escalated_by, a.partial_approver)
                      OR EXISTS (SELECT FROM party_application_contributor c
                                 WHERE c.application = a.reference AND c.principal = NEW.actor))) THEN
        RAISE EXCEPTION 'senior decision requires independent review' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER senior_decision BEFORE INSERT ON registration_decision
    FOR EACH ROW WHEN (NEW.action IN ('approved', 'returned', 'rejected'))
    EXECUTE FUNCTION enforce_senior_decision();

-- +goose Down
DROP TRIGGER senior_decision ON registration_decision;
DROP FUNCTION enforce_senior_decision();
DROP TRIGGER senior_separation ON party_application;
DROP FUNCTION enforce_senior_separation();
ALTER TABLE party_application DROP COLUMN partial_approver, DROP COLUMN escalated_by;

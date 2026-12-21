-- +goose Up
ALTER TABLE legal_referral
    DROP CONSTRAINT legal_referral_state_check,
    DROP CONSTRAINT legal_referral_answer_check,
    ADD COLUMN attachment_digests jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN withdrawal_reason text NOT NULL DEFAULT '',
    ADD CONSTRAINT legal_referral_answer_check CHECK (
        (state IN ('open', 'withdrawn') AND answered_by = '' AND opinion = ''
         AND cardinality(evidence_references) = 0 AND answered_at IS NULL
         AND attachment_digests = '{}'
         AND ((state = 'open' AND withdrawal_reason = '') OR
              (state = 'withdrawn' AND btrim(withdrawal_reason) <> '')))
        OR
        (state = 'answered' AND answered_by <> '' AND opinion <> ''
         AND cardinality(evidence_references) > 0 AND answered_at IS NOT NULL
         AND withdrawal_reason = '')
    );

-- Existing answers predate digests. Preserve them without inventing evidence.
-- +goose StatementBegin
CREATE FUNCTION guard_legal_referral() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.state <> 'open' THEN
            RAISE EXCEPTION 'legal referrals must start open';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP = 'DELETE' OR OLD.state <> 'open' OR NEW.state = 'open'
       OR (NEW.reference, NEW.application, NEW.application_revision, NEW.question,
           NEW.referred_by, NEW.office, NEW.pack_version, NEW.created_at)
          IS DISTINCT FROM
          (OLD.reference, OLD.application, OLD.application_revision, OLD.question,
           OLD.referred_by, OLD.office, OLD.pack_version, OLD.created_at) THEN
        RAISE EXCEPTION 'legal referral is immutable';
    END IF;
    IF NEW.state = 'answered' AND (
        NEW.attachment_digests - NEW.evidence_references <> '{}' OR
        EXISTS (SELECT 1 FROM unnest(NEW.evidence_references) AS ref
                WHERE coalesce(NEW.attachment_digests->>ref, '') !~ '^[a-f0-9]{64}$')
    ) THEN
        RAISE EXCEPTION 'missing or invalid attachment digest';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER legal_referral_guard BEFORE INSERT OR UPDATE OR DELETE ON legal_referral
    FOR EACH ROW EXECUTE FUNCTION guard_legal_referral();

-- +goose Down
-- Refuse to discard evidence when reverting the schema.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM legal_referral WHERE state = 'withdrawn' OR attachment_digests <> '{}') THEN
        RAISE EXCEPTION 'legal dossier evidence exists';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER legal_referral_guard ON legal_referral;
DROP FUNCTION guard_legal_referral();
ALTER TABLE legal_referral DROP CONSTRAINT legal_referral_answer_check,
    DROP COLUMN attachment_digests, DROP COLUMN withdrawal_reason,
    ADD CONSTRAINT legal_referral_state_check CHECK (state IN ('open', 'answered')),
    ADD CONSTRAINT legal_referral_answer_check CHECK (
        (state = 'open' AND answered_by = '' AND opinion = '' AND cardinality(evidence_references) = 0 AND answered_at IS NULL)
        OR (state = 'answered' AND answered_by <> '' AND opinion <> '' AND cardinality(evidence_references) > 0 AND answered_at IS NOT NULL)
    );

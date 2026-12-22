-- +goose Up
-- Explicit screening inputs indexed by the ownership-person blind index.
-- liquidated_debtors counts distinct confirmed debtor companies for one person.
CREATE TABLE risk_person_fact (
    person_key text PRIMARY KEY CHECK (length(person_key) > 0),
    birth_date date,
    disqualified boolean NOT NULL DEFAULT false,
    liquidated_debtors integer NOT NULL DEFAULT 0 CHECK (liquidated_debtors >= 0),
    high_risk boolean NOT NULL DEFAULT false
);

CREATE TABLE application_risk_score (
    application text NOT NULL REFERENCES party_application(reference),
    application_revision integer NOT NULL CHECK (application_revision > 0),
    stage text NOT NULL CHECK (stage IN ('submission','approval')),
    assessed_at timestamptz NOT NULL,
    pack_version text NOT NULL,
    rule_id text NOT NULL,
    tier text NOT NULL CHECK (tier IN ('LOW','MEDIUM','HIGH')),
    total integer NOT NULL CHECK (total >= 0),
    contributions jsonb NOT NULL CHECK (jsonb_typeof(contributions) = 'array'),
    PRIMARY KEY (application, application_revision, stage)
);

CREATE TRIGGER protect_application_risk_score BEFORE UPDATE OR DELETE ON application_risk_score
    FOR EACH ROW EXECUTE FUNCTION reject_risk_assessment_mutation();

-- +goose Down
DROP TABLE application_risk_score;
DROP TABLE risk_person_fact;

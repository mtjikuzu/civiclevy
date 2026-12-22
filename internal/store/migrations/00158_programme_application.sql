-- +goose Up
ALTER TABLE party_application DROP CONSTRAINT party_application_purpose_check,
    ADD CONSTRAINT party_application_purpose_check CHECK (purpose IN
        ('full','light','profile_amendment','conversion','digital_vat','programme')),
    ADD CONSTRAINT programme_owner CHECK (purpose <> 'programme' OR
        (source = 'self_service' AND owner <> '' AND owner = maker));
-- Reserve the evidence draft while its contents are under review.
ALTER TABLE party_application DROP CONSTRAINT party_application_state_check,
    ADD CONSTRAINT party_application_state_check CHECK (state IN
        ('draft','submitted','held','returned','rejected','approved','completed','cancelled','programme'));

CREATE TABLE programme_application (
    reference text PRIMARY KEY REFERENCES party_application(reference),
    evidence_revision integer NOT NULL,
    FOREIGN KEY (reference, evidence_revision) REFERENCES party_application_version(application, revision),
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    programme text NOT NULL CHECK (programme <> ''),
    checklist text[] NOT NULL,
    digests jsonb NOT NULL,
    pack_version text NOT NULL,
    revision integer NOT NULL CHECK (revision > 0),
    state text NOT NULL CHECK (state IN ('submitted','returned','reviewed','approved')),
    submitter text NOT NULL CHECK (submitter <> ''),
    reviewer text CHECK (reviewer <> '' AND reviewer <> submitter),
    reason text NOT NULL,
    approver text CHECK (approver <> '' AND approver <> submitter AND approver <> reviewer),
    accreditation text UNIQUE REFERENCES accreditation_exemption(reference),
    CHECK ((state = 'submitted') = (reviewer IS NULL)),
    CHECK (state <> 'returned' OR btrim(reason) <> ''),
    CHECK ((state = 'approved') = (approver IS NOT NULL)),
    CHECK ((state = 'approved') = (accreditation IS NOT NULL))
);

-- Each pending row is the task for its current stage.
CREATE INDEX programme_review_queue ON programme_application(state, reference)
    WHERE state IN ('submitted','reviewed');

-- +goose Down
UPDATE party_application SET purpose='full',state='cancelled' WHERE purpose='programme';
ALTER TABLE party_application DROP CONSTRAINT programme_owner,
    DROP CONSTRAINT party_application_purpose_check,
    ADD CONSTRAINT party_application_purpose_check CHECK (purpose IN
        ('full','light','profile_amendment','conversion','digital_vat'));
DROP TABLE programme_application;
ALTER TABLE party_application DROP CONSTRAINT party_application_state_check,
    ADD CONSTRAINT party_application_state_check CHECK (state IN
        ('draft','submitted','held','returned','rejected','approved','completed','cancelled'));

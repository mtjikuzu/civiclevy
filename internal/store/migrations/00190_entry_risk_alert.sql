-- +goose Up
-- The two simulated recipient inboxes accept an application reference before
-- TIN allocation. Submission and approval share a delivery key per recipient.
CREATE TABLE entry_risk_alert (
    application text NOT NULL REFERENCES party_application(reference),
    application_revision integer NOT NULL CHECK (application_revision > 0),
    recipient text NOT NULL CHECK (recipient IN ('compliance', 'customs')),
    received_at timestamptz NOT NULL,
    pack_version text NOT NULL,
    PRIMARY KEY (application, application_revision, recipient)
);

CREATE TRIGGER protect_entry_risk_alert BEFORE UPDATE OR DELETE ON entry_risk_alert
    FOR EACH ROW EXECUTE FUNCTION reject_risk_assessment_mutation();

-- +goose Down
DROP TABLE entry_risk_alert;

-- +goose Up
CREATE TABLE type_backdate_authority (
    registration text PRIMARY KEY REFERENCES type_registration(reference),
    approver text NOT NULL CHECK (length(approver) > 0),
    approved_at timestamptz NOT NULL,
    application text NOT NULL,
    revision integer NOT NULL,
    evidence text NOT NULL,
    FOREIGN KEY (application, revision, evidence)
        REFERENCES application_evidence(application, revision, reference)
);

-- +goose Down
DROP TABLE type_backdate_authority;

-- +goose Up
CREATE TABLE application_evidence (
    application text NOT NULL,
    revision integer NOT NULL,
    reference text NOT NULL,
    media_type text NOT NULL,
    issued_on text NOT NULL,
    expires_on text NOT NULL,
    scan text NOT NULL CHECK (scan IN ('clean','pending','infected')),
    digest text NOT NULL,
    sealed_content bytea,
    pack_version text NOT NULL,
    PRIMARY KEY (application, revision, reference),
    FOREIGN KEY (application, revision) REFERENCES party_application_version(application, revision),
    CHECK (CASE WHEN scan = 'clean'
        THEN sealed_content IS NOT NULL AND digest ~ '^[0-9a-f]{64}$'
        ELSE sealed_content IS NULL AND digest = '' END)
);

-- +goose Down
DROP TABLE application_evidence;

-- +goose Up
-- A counter document records whether its mandatory attachment checklist is
-- complete. When the pack records incomplete returns, the missing checklist
-- codes stay on the document and are repeated on its receipt.
ALTER TABLE filing.paper_document
    ADD COLUMN incomplete          boolean NOT NULL DEFAULT false,
    ADD COLUMN missing_attachments text[]  NOT NULL DEFAULT '{}';

-- One recorded counter attachment: the checklist slot it satisfies, its
-- evidence reference and SHA-256 digest. The return and version columns stay
-- null until capture turns the document into a return version.
CREATE TABLE filing.return_attachment (
    paper_document     text        NOT NULL REFERENCES filing.paper_document(reference),
    "return"           text,
    version_no         integer,
    checklist_code     text        NOT NULL CHECK (length(checklist_code) > 0),
    evidence_reference text        NOT NULL CHECK (length(evidence_reference) > 0),
    digest             text        NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    recorded_by        text        NOT NULL CHECK (length(recorded_by) > 0),
    recorded_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (paper_document, checklist_code),
    CONSTRAINT return_attachment_return_version_check CHECK (
        ("return" IS NULL) = (version_no IS NULL)
    ),
    CONSTRAINT return_attachment_return_version_fkey
        FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no)
);
ALTER TABLE filing.return_attachment OWNER TO civiclevy_owner;

CREATE UNIQUE INDEX return_attachment_version_checklist_key
    ON filing.return_attachment ("return", version_no, checklist_code)
    WHERE "return" IS NOT NULL;

REVOKE ALL ON filing.return_attachment FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.return_attachment TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.return_attachment_version_checklist_key;
DROP TABLE filing.return_attachment;
ALTER TABLE filing.paper_document
    DROP COLUMN missing_attachments,
    DROP COLUMN incomplete;

-- +goose Up
CREATE TABLE identity_record (
    reference     text        PRIMARY KEY,
    kind          text        NOT NULL CHECK (kind IN ('individual', 'organisation')),
    issuer        text        NOT NULL CHECK (length(issuer) > 0),
    document_kind text        NOT NULL CHECK (length(document_kind) > 0),
    number        text        NOT NULL CHECK (length(number) > 0),
    official_name text        NOT NULL DEFAULT '',
    alias         text        NOT NULL DEFAULT '',
    birth_date    text        NOT NULL DEFAULT '',
    locality      text        NOT NULL DEFAULT '',
    application   text        NOT NULL CHECK (length(application) > 0),
    revision      integer     NOT NULL CHECK (revision >= 1),
    lineage       text        NOT NULL CHECK (length(lineage) > 0),
    party         text        NOT NULL DEFAULT '',
    office        text        NOT NULL CHECK (length(office) > 0),
    state         text        NOT NULL CHECK (state IN ('pending', 'active', 'archived', 'rejected', 'released')),
    pack_version  text        NOT NULL CHECK (length(pack_version) > 0),
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    CHECK (state NOT IN ('active', 'archived') OR length(party) > 0)
);

CREATE UNIQUE INDEX identity_record_blocking_key
    ON identity_record (kind, issuer, document_kind, number)
    WHERE state IN ('pending', 'active', 'archived');

CREATE UNIQUE INDEX identity_record_one_pending_application
    ON identity_record (application)
    WHERE state = 'pending';

CREATE TABLE review_candidate (
    application        text        NOT NULL CHECK (length(application) > 0),
    revision           integer     NOT NULL CHECK (revision >= 1),
    candidate_reference text       NOT NULL REFERENCES identity_record(reference),
    candidate_kind     text        NOT NULL CHECK (candidate_kind IN ('pending', 'active', 'archived', 'rejected')),
    candidate_application text    NOT NULL CHECK (length(candidate_application) > 0),
    criterion          text        NOT NULL CHECK (length(criterion) > 0),
    reason             text        NOT NULL CHECK (length(reason) > 0),
    corroboration      text[]      NOT NULL DEFAULT '{}',
    office             text        NOT NULL CHECK (length(office) > 0),
    resolution         text        NOT NULL DEFAULT 'open' CHECK (resolution IN ('open', 'distinct', 'confirmed')),
    reviewer           text        NOT NULL DEFAULT '',
    resolution_reason  text        NOT NULL DEFAULT '',
    resolved_at        timestamptz,
    pack_version       text        NOT NULL CHECK (length(pack_version) > 0),
    created_at         timestamptz NOT NULL,
    PRIMARY KEY (application, revision, candidate_reference),
    CHECK (
        (resolution = 'open' AND resolved_at IS NULL AND reviewer = '' AND resolution_reason = '')
        OR
        (resolution IN ('distinct', 'confirmed') AND resolved_at IS NOT NULL AND length(reviewer) > 0 AND length(resolution_reason) > 0)
    )
);

-- +goose Down
DROP TABLE review_candidate;
DROP TABLE identity_record;

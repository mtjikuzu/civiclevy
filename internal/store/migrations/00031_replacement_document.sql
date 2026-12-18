-- +goose Up
CREATE TABLE statutory_event (
    reference           text        PRIMARY KEY CHECK (length(reference) > 0),
    party               text        NOT NULL REFERENCES party(reference),
    taxpayer            text        NOT NULL DEFAULT '',
    event_type          text        NOT NULL CHECK (length(event_type) > 0),
    reason              text        NOT NULL DEFAULT '',
    event_date          date,
    evidence_references text[]      NOT NULL CHECK (cardinality(evidence_references) > 0),
    authenticated_by    text        NOT NULL CHECK (length(authenticated_by) > 0),
    office              text        NOT NULL CHECK (length(office) > 0),
    pack_version        text        NOT NULL CHECK (length(pack_version) > 0),
    recorded_at         timestamptz NOT NULL
);

CREATE INDEX statutory_event_party_idx
    ON statutory_event (party, recorded_at, reference);

CREATE TABLE document_replacement_request (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    party                  text        NOT NULL REFERENCES party(reference),
    taxpayer               text        NOT NULL REFERENCES taxpayer(reference),
    statutory_event        text        NOT NULL REFERENCES statutory_event(reference),
    previous_identity      text        NOT NULL REFERENCES identity_record(reference),
    previous_kind          text        NOT NULL CHECK (length(previous_kind) > 0),
    previous_issuer        text        NOT NULL CHECK (length(previous_issuer) > 0),
    previous_document_kind text        NOT NULL CHECK (length(previous_document_kind) > 0),
    previous_number        text        NOT NULL CHECK (length(previous_number) > 0),
    candidate_kind         text        NOT NULL CHECK (length(candidate_kind) > 0),
    candidate_issuer       text        NOT NULL CHECK (length(candidate_issuer) > 0),
    candidate_document_kind text       NOT NULL CHECK (length(candidate_document_kind) > 0),
    candidate_number       text        NOT NULL CHECK (length(candidate_number) > 0),
    candidate_expiry       text        NOT NULL DEFAULT '',
    official_name          text        NOT NULL DEFAULT '',
    birth_date             text        NOT NULL DEFAULT '',
    locality               text        NOT NULL DEFAULT '',
    revision               integer     NOT NULL CHECK (revision >= 1),
    target_party_revision  integer     NOT NULL CHECK (target_party_revision >= 1),
    reason                 text        NOT NULL DEFAULT '',
    requester              text        NOT NULL CHECK (length(requester) > 0),
    office                 text        NOT NULL CHECK (length(office) > 0),
    decision_state         text        NOT NULL CHECK (decision_state ~ '^(pending|approved|rejected)$'),
    decided_by             text        NOT NULL DEFAULT '',
    decided_at             timestamptz,
    decision_reason        text        NOT NULL DEFAULT '',
    screening_outcome      text        NOT NULL DEFAULT '' CHECK (screening_outcome IN ('', 'clear', 'blocked', 'error')),
    screening_candidates   integer     NOT NULL DEFAULT 0 CHECK (screening_candidates >= 0),
    identity_outcome       text        NOT NULL DEFAULT '' CHECK (identity_outcome IN (
                               '', 'pending', 'passed', 'failed', 'inapplicable',
                               'missing_evidence', 'blocked', 'unavailable',
                               'timeout', 'malformed'
                           )),
    identity_reason        text        NOT NULL DEFAULT '',
    identity_basis         text        NOT NULL DEFAULT '',
    swapped_identity       text        NOT NULL DEFAULT '',
    archived_identity      text        NOT NULL DEFAULT '',
    created_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    CONSTRAINT document_replacement_decision_check CHECK (
        (decision_state ~ '^pending$' AND length(decided_by) = 0
            AND decided_at IS NULL AND length(decision_reason) = 0)
        OR
        (decision_state ~ '^(approved|rejected)$' AND length(decided_by) > 0
            AND decided_at IS NOT NULL AND length(decision_reason) > 0)
    )
);

CREATE UNIQUE INDEX document_replacement_request_one_pending
    ON document_replacement_request (party)
    WHERE decision_state = 'pending';

CREATE INDEX document_replacement_request_party_idx
    ON document_replacement_request (party, created_at, reference);

-- +goose Down
DROP INDEX document_replacement_request_party_idx;
DROP INDEX document_replacement_request_one_pending;
DROP TABLE document_replacement_request;
DROP INDEX statutory_event_party_idx;
DROP TABLE statutory_event;

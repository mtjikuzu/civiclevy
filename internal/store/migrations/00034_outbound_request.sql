-- +goose Up
CREATE TABLE outbound_request (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request_key       text        NOT NULL UNIQUE CHECK (length(request_key) > 0),
    amendment         text        NOT NULL REFERENCES party_application(reference),
    party             text        NOT NULL REFERENCES party(reference),
    taxpayer          text        NOT NULL DEFAULT '',
    kind              text        NOT NULL CHECK (kind IN (
                          'year_end_change', 'sector_transfer', 'certificate_replacement'
                      )),
    destination       text        NOT NULL CHECK (length(destination) > 0),
    action            text        NOT NULL CHECK (length(action) > 0),
    previous_year_end text        NOT NULL DEFAULT '',
    new_year_end      text        NOT NULL DEFAULT '',
    previous_sector   text        NOT NULL DEFAULT '',
    new_sector        text        NOT NULL DEFAULT '',
    changed_fields    text[]      NOT NULL DEFAULT '{}',
    payload           jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at        timestamptz NOT NULL,
    CONSTRAINT outbound_request_amendment_kind_key UNIQUE (amendment, kind),
    CONSTRAINT outbound_request_year_end_check CHECK (
        kind <> 'year_end_change' OR length(new_year_end) > 0
    )
);

CREATE INDEX outbound_request_amendment_idx ON outbound_request (amendment, id);
CREATE INDEX outbound_request_kind_idx ON outbound_request (kind, id);

-- +goose Down
DROP INDEX outbound_request_kind_idx;
DROP INDEX outbound_request_amendment_idx;
DROP TABLE outbound_request;

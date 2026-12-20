-- +goose Up
-- Verified transfer cases and the exclusive taxpayer reservation held while a
-- case is pending. The home office stays unchanged until a later acceptance.
CREATE TABLE transfer_case (
    reference           text        PRIMARY KEY CHECK (length(reference) > 0),
    taxpayer            text        NOT NULL REFERENCES taxpayer(reference),
    party               text        NOT NULL REFERENCES party(reference),
    from_office         text        NOT NULL CHECK (length(from_office) > 0),
    to_office           text        NOT NULL CHECK (length(to_office) > 0),
    from_segment        text        NOT NULL DEFAULT '',
    to_segment          text        NOT NULL DEFAULT '',
    trigger_source      text        NOT NULL CHECK (trigger_source IN (
                            'relocation', 'officer_segment_change', 'strategic_sector_promotion'
                        )),
    state               text        NOT NULL CHECK (state IN ('pending')),
    district_verified   boolean     NOT NULL DEFAULT false,
    company_verified    boolean     NOT NULL DEFAULT false,
    source_key          text        NOT NULL DEFAULT '',
    destination_country text        NOT NULL DEFAULT '',
    destination_region  text        NOT NULL DEFAULT '',
    reason              text        NOT NULL DEFAULT '',
    revision            integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL
);

CREATE UNIQUE INDEX transfer_case_source_key
    ON transfer_case (source_key) WHERE source_key <> '';
CREATE INDEX transfer_case_taxpayer_idx
    ON transfer_case (taxpayer, created_at, reference);
CREATE INDEX transfer_case_from_office_idx
    ON transfer_case (from_office, created_at, reference);

CREATE TABLE taxpayer_reservation (
    taxpayer    text        PRIMARY KEY REFERENCES taxpayer(reference),
    holder      text        NOT NULL CHECK (length(holder) > 0),
    kind        text        NOT NULL CHECK (kind IN ('transfer')),
    created_at  timestamptz NOT NULL
);

-- +goose Down
DROP TABLE taxpayer_reservation;
DROP INDEX IF EXISTS transfer_case_from_office_idx;
DROP INDEX IF EXISTS transfer_case_taxpayer_idx;
DROP INDEX IF EXISTS transfer_case_source_key;
DROP TABLE transfer_case;
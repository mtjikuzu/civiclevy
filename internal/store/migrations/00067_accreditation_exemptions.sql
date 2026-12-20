-- +goose Up
-- Dated accreditation and exemption records for diplomats, missions, public
-- international organisations and exempt bodies. One active row per party
-- drives the filing signal; expiry suspends it and raises one officer review.
CREATE TABLE accreditation_exemption (
    reference         text        PRIMARY KEY CHECK (length(reference) > 0),
    party             text        NOT NULL REFERENCES party(reference),
    taxpayer          text        NOT NULL CHECK (length(taxpayer) > 0),
    subtype           text        NOT NULL CHECK (length(subtype) > 0),
    accreditation_no  text        NOT NULL CHECK (length(accreditation_no) > 0),
    exemption_scope   text        NOT NULL CHECK (length(exemption_scope) > 0),
    valid_start       date        NOT NULL,
    valid_end         date        NOT NULL,
    state             text        NOT NULL CHECK (state IN ('active', 'suspended')),
    suspended_at      timestamptz,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    CONSTRAINT accreditation_exemption_window CHECK (valid_end > valid_start),
    CONSTRAINT accreditation_exemption_suspension_check CHECK (
        (state = 'active' AND suspended_at IS NULL)
        OR (state = 'suspended' AND suspended_at IS NOT NULL)
    )
);

CREATE INDEX accreditation_exemption_party_idx
    ON accreditation_exemption (party, state, valid_end);

-- Filing signal per party and tax type. A valid pack exemption sets the
-- ordinary income signal to suppressed until the exemption is suspended.
CREATE TABLE filing_signal (
    party       text        NOT NULL REFERENCES party(reference),
    tax_type    text        NOT NULL CHECK (length(tax_type) > 0),
    state       text        NOT NULL CHECK (state IN ('active', 'suppressed')),
    exemption   text        NOT NULL DEFAULT '',
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (party, tax_type)
);

-- +goose Down
DROP TABLE IF EXISTS filing_signal;
DROP INDEX IF EXISTS accreditation_exemption_party_idx;
DROP TABLE IF EXISTS accreditation_exemption;

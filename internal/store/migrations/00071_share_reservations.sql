-- +goose Up
-- Shared reservations for competing registration workflows. Whole-taxpayer
-- locks have a NULL registration; account locks name the specific registration.
CREATE TABLE registration_reservation (
    taxpayer     text        NOT NULL REFERENCES taxpayer(reference),
    registration text,
    holder_kind  text        NOT NULL CHECK (holder_kind IN (
                     'maintenance', 'document_change', 'type_edit',
                     'suspension', 'closure', 'transfer'
                 )),
    holder_id    text        NOT NULL CHECK (length(holder_id) > 0),
    created_at   timestamptz NOT NULL,
    CHECK (registration IS NULL OR length(registration) > 0)
);

CREATE UNIQUE INDEX registration_reservation_taxpayer_idx
    ON registration_reservation (taxpayer) WHERE registration IS NULL;
CREATE UNIQUE INDEX registration_reservation_account_idx
    ON registration_reservation (taxpayer, registration) WHERE registration IS NOT NULL;

-- +goose Down
DROP TABLE registration_reservation;

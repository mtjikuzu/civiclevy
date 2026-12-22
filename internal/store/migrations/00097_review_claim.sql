-- +goose Up
ALTER TABLE party_application
    ADD COLUMN claimant text NOT NULL DEFAULT '',
    ADD CONSTRAINT review_claim_in_queue CHECK (
        claimant = '' OR (state IN ('submitted', 'held') AND claimant <> maker AND claimant <> owner)
    );

-- +goose Down
ALTER TABLE party_application DROP COLUMN claimant;

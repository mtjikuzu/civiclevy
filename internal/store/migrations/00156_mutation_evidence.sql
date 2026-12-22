-- +goose Up
ALTER TABLE mutation_audit
    ADD COLUMN previous_version_reference text NOT NULL DEFAULT '',
    ADD COLUMN previous_state text NOT NULL DEFAULT '',
    ADD COLUMN next_state text NOT NULL DEFAULT '',
    ADD COLUMN origin text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE mutation_audit
    DROP COLUMN origin,
    DROP COLUMN next_state,
    DROP COLUMN previous_state,
    DROP COLUMN previous_version_reference;

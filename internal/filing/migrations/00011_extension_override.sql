-- +goose Up
-- Extension overrides share the obligation_extension fact. The override flag
-- marks a senior override row and the reason category is the taxpayer-facing
-- label; the request keeps the internal note.
ALTER TABLE filing.obligation_extension
    ADD COLUMN override        boolean NOT NULL DEFAULT false,
    ADD COLUMN reason_category text    NOT NULL DEFAULT 'extension'
        CHECK (reason_category IN ('extension', 'statutory_override'));

-- +goose Down
ALTER TABLE filing.obligation_extension
    DROP COLUMN reason_category,
    DROP COLUMN override;

-- +goose Up
ALTER TABLE audit_record
    ADD COLUMN purpose text NOT NULL DEFAULT '',
    ADD COLUMN channel text NOT NULL DEFAULT '',
    ADD COLUMN target_kind text NOT NULL DEFAULT '';

ALTER TABLE history_record
    ADD COLUMN target_kind text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE history_record DROP COLUMN target_kind;
ALTER TABLE audit_record
    DROP COLUMN target_kind,
    DROP COLUMN channel,
    DROP COLUMN purpose;

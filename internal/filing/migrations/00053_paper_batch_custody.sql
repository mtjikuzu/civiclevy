-- +goose Up
-- A dispatched paper batch records the physical count and the officer who
-- counted it, and a received batch records the same on arrival. Receipt by
-- the dispatching officer is refused by the service.
ALTER TABLE filing.paper_batch
    ADD COLUMN sent_by text NOT NULL DEFAULT '',
    ADD COLUMN received_by text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE filing.paper_batch
    DROP COLUMN received_by,
    DROP COLUMN sent_by;

-- +goose Up
-- The Payments reference identifies the root even after cancellation.
-- A single refund can reserve several credits on the same account.
CREATE UNIQUE INDEX refund_request_reference
    ON accounting.request ((payload->>'refund_reference'))
    WHERE kind='refund' AND parent_request_id IS NULL;

-- +goose Down
DROP INDEX accounting.refund_request_reference;

-- +goose Up
-- A recorded payment moves from received to cancelled; a cleared payment is
-- never cancelled.
ALTER TABLE payments.payment DROP CONSTRAINT payment_state_check;
ALTER TABLE payments.payment ADD CONSTRAINT payment_state_check
    CHECK (state IN ('received', 'cleared', 'cancelled'));

-- +goose Down
ALTER TABLE payments.payment DROP CONSTRAINT payment_state_check;
ALTER TABLE payments.payment ADD CONSTRAINT payment_state_check
    CHECK (state IN ('received', 'cleared'));

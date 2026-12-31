-- +goose Up
-- A cheque returned unpaid by the bank moves to dishonoured and carries the
-- pack dishonour reason code that recorded the return.
ALTER TABLE payments.cheque DROP CONSTRAINT cheque_state_check;
ALTER TABLE payments.cheque ADD CONSTRAINT cheque_state_check
    CHECK (state IN ('received', 'deposited', 'cleared', 'dishonoured'));
ALTER TABLE payments.cheque ADD COLUMN dishonour_reason text;
ALTER TABLE payments.cheque ADD CONSTRAINT cheque_dishonour_reason_check
    CHECK ((state = 'dishonoured') = (dishonour_reason IS NOT NULL)
        AND (dishonour_reason IS NULL OR length(btrim(dishonour_reason)) > 0));

-- +goose Down
ALTER TABLE payments.cheque DROP CONSTRAINT cheque_dishonour_reason_check;
ALTER TABLE payments.cheque DROP COLUMN dishonour_reason;
ALTER TABLE payments.cheque DROP CONSTRAINT cheque_state_check;
ALTER TABLE payments.cheque ADD CONSTRAINT cheque_state_check
    CHECK (state IN ('received', 'deposited', 'cleared'));

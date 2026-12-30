-- +goose Up
-- Earlier matching runs read only final statements.
ALTER TABLE payments.bank_line
    ADD COLUMN report_kind text NOT NULL DEFAULT 'statement'
        CHECK (report_kind IN ('statement', 'intraday', 'notification'));

-- +goose Down
ALTER TABLE payments.bank_line DROP COLUMN report_kind;

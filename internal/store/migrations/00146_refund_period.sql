-- +goose Up
ALTER TABLE refund_certificate_request
    ADD COLUMN ceiling_period text NOT NULL DEFAULT 'quarterly'
    CHECK (ceiling_period IN ('quarterly', 'annual'));

-- +goose Down
ALTER TABLE refund_certificate_request DROP COLUMN ceiling_period;

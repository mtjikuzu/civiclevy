-- +goose Up
ALTER TABLE deregistration_refund_request
    ADD COLUMN registration text REFERENCES type_registration(reference);

-- Only bind legacy requests where the reserved registration already existed
-- when the refund was requested. Never infer a replacement from tax type alone.
UPDATE deregistration_refund_request AS refund
SET registration = (
    SELECT min(reg.reference)
    FROM type_registration AS reg
    WHERE reg.taxpayer = refund.taxpayer AND reg.type = refund.tax_type
      AND reg.state IN ('active', 'suspended') AND reg.created_at <= refund.created_at
    HAVING count(*) = 1
);

-- Historical requests without a known registration remain readable.
ALTER TABLE deregistration_refund_request
    ADD CONSTRAINT refund_registration_required CHECK (registration IS NOT NULL) NOT VALID;

-- +goose Down
ALTER TABLE deregistration_refund_request DROP COLUMN registration;

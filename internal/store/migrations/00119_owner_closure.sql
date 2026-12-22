-- +goose Up
ALTER TABLE taxpayer_status_request
    ADD COLUMN channel text NOT NULL DEFAULT 'staff',
    ADD COLUMN confirming_officers text[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT owner_closure_channel CHECK (
        (channel = 'staff' AND cardinality(confirming_officers) = 0)
        OR (channel = 'owner' AND proposed_state = 'deregistered'
            AND NOT maker = ANY(confirming_officers)
            AND (decision_state NOT IN ('approved', 'rejected')
                 OR (cardinality(confirming_officers) > 0 AND decided_by <> maker
                     AND NOT decided_by = ANY(confirming_officers))))
    );

-- +goose Down
ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT owner_closure_channel,
    DROP COLUMN confirming_officers,
    DROP COLUMN channel;

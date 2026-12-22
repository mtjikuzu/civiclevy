-- +goose Up
ALTER TABLE accreditation_status_request
    ADD COLUMN validity_action text NOT NULL DEFAULT '',
    ADD COLUMN old_end_date date,
    ADD COLUMN new_end_date date,
    ADD CONSTRAINT accreditation_validity_request CHECK (
        (validity_action = '' AND old_end_date IS NULL AND new_end_date IS NULL)
        OR (validity_action IN ('renewal', 'extension') AND proposed_state = 'active'
            AND old_end_date IS NOT NULL AND new_end_date IS NOT NULL
            AND new_end_date > effective_date
            AND (validity_action <> 'extension' OR new_end_date > old_end_date))
    );

-- +goose Down
ALTER TABLE accreditation_status_request
    DROP CONSTRAINT accreditation_validity_request,
    DROP COLUMN validity_action,
    DROP COLUMN old_end_date,
    DROP COLUMN new_end_date;

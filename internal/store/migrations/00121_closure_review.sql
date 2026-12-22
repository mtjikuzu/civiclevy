-- +goose Up
-- Both parent and scoped cases have a taxpayer_status_request backing row.
-- Keep the decision pending so existing reservations and uniqueness still apply.
ALTER TABLE taxpayer_status_request
    ADD COLUMN review_state text NOT NULL DEFAULT 'pending'
        CHECK (review_state IN ('pending', 'returned', 'held')),
    ADD COLUMN review_revision integer NOT NULL DEFAULT 1 CHECK (review_revision > 0),
    ADD COLUMN review_reason text NOT NULL DEFAULT '',
    ADD COLUMN reviewed_by text NOT NULL DEFAULT '',
    ADD CONSTRAINT closure_review_check CHECK (
        review_state = 'pending' OR
        (btrim(review_reason) <> '' AND reviewed_by <> '' AND
         ((review_state = 'returned' AND reviewed_by <> maker
           AND NOT reviewed_by = ANY(confirming_officers)) OR
          (review_state = 'held' AND
           ((channel = 'staff' AND reviewed_by = maker) OR
            (channel = 'owner' AND reviewed_by = ANY(confirming_officers))))))
    );

ALTER DOMAIN terminal_ground_code DROP CONSTRAINT terminal_ground_code_check;
ALTER DOMAIN terminal_ground_code ADD CONSTRAINT terminal_ground_code_check
    CHECK (VALUE IN ('', 'death', 'liquidation', 'closure', 'dissolution',
        'permanent_emigration', 'liquidated', 'duplicate_record', 'administrative_closure'));

ALTER TABLE deregistration_ground_verification
    DROP CONSTRAINT deregistration_ground_verification_ground_check,
    ADD COLUMN surviving_tin text REFERENCES taxpayer(tin),
    ADD COLUMN decision_reference text NOT NULL DEFAULT '',
    ADD CONSTRAINT deregistration_ground_verification_ground_check CHECK (
        ground IN ('death', 'liquidation', 'closure', 'dissolution', 'permanent_emigration',
                   'duplicate_record', 'administrative_closure') AND
        (ground = 'duplicate_record') = (surviving_tin IS NOT NULL) AND
        surviving_tin IS DISTINCT FROM tin AND
        (ground = 'administrative_closure') = (btrim(decision_reference) <> '')
    );

-- +goose Down
ALTER TABLE deregistration_ground_verification
    DROP CONSTRAINT deregistration_ground_verification_ground_check,
    DROP COLUMN surviving_tin,
    DROP COLUMN decision_reference,
    ADD CONSTRAINT deregistration_ground_verification_ground_check
        CHECK (ground IN ('death', 'liquidation', 'closure', 'dissolution', 'permanent_emigration'));
ALTER DOMAIN terminal_ground_code DROP CONSTRAINT terminal_ground_code_check;
ALTER DOMAIN terminal_ground_code ADD CONSTRAINT terminal_ground_code_check
    CHECK (VALUE IN ('', 'death', 'liquidation', 'closure', 'dissolution',
        'permanent_emigration', 'liquidated'));
ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT closure_review_check,
    DROP COLUMN reviewed_by,
    DROP COLUMN review_reason,
    DROP COLUMN review_revision,
    DROP COLUMN review_state;

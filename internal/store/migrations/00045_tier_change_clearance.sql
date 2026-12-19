-- +goose Up
-- One immutable clearance decision for a routed profile amendment: either a
-- definitive automated match or an independent reviewer approval backed by
-- documentary evidence. The route row records the clearing source and the
-- evidence reference used to apply the effective profile change.
ALTER TABLE amendment_tier_route
    ADD COLUMN clearance_source text NOT NULL DEFAULT '',
    ADD COLUMN cleared_at timestamptz,
    ADD COLUMN cleared_by text NOT NULL DEFAULT '',
    ADD COLUMN reviewer text NOT NULL DEFAULT '',
    ADD COLUMN review_evidence_references text[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT amendment_tier_route_clearance_source_check
        CHECK (clearance_source IN ('', 'automated_match', 'independent_review')),
    ADD CONSTRAINT amendment_tier_route_clearance_shape_check
        CHECK (
            (
                clearance_source = ''
                AND cleared_at IS NULL
                AND cleared_by = ''
                AND reviewer = ''
                AND cardinality(review_evidence_references) = 0
            )
            OR (
                clearance_source = 'automated_match'
                AND cleared_at IS NOT NULL
                AND length(cleared_by) > 0
                AND reviewer = ''
                AND cardinality(review_evidence_references) = 0
            )
            OR (
                clearance_source = 'independent_review'
                AND cleared_at IS NOT NULL
                AND length(cleared_by) > 0
                AND length(reviewer) > 0
                AND cardinality(review_evidence_references) > 0
            )
        );

-- +goose Down
ALTER TABLE amendment_tier_route DROP CONSTRAINT IF EXISTS amendment_tier_route_clearance_shape_check;
ALTER TABLE amendment_tier_route DROP CONSTRAINT IF EXISTS amendment_tier_route_clearance_source_check;
ALTER TABLE amendment_tier_route
    DROP COLUMN review_evidence_references,
    DROP COLUMN reviewer,
    DROP COLUMN cleared_by,
    DROP COLUMN cleared_at,
    DROP COLUMN clearance_source;

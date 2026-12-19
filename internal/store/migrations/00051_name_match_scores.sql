-- +goose Up
ALTER TABLE review_candidate
    ADD COLUMN score integer NOT NULL DEFAULT 0
        CHECK (score >= 0 AND score <= 100),
    ADD COLUMN match_band text NOT NULL DEFAULT ''
        CHECK (match_band IN ('', 'below_advisory', 'advisory', 'blocking')),
    ADD COLUMN field_scores jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(field_scores) = 'array');

-- +goose Down
ALTER TABLE review_candidate
    DROP COLUMN field_scores,
    DROP COLUMN match_band,
    DROP COLUMN score;

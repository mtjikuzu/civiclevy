-- +goose Up
CREATE TABLE annual_segmentation (
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    review_year integer NOT NULL CHECK (review_year > 0),
    party text NOT NULL,
    profile_revision integer NOT NULL,
    boundary text NOT NULL,
    decision jsonb NOT NULL CHECK (jsonb_typeof(decision) = 'object'),
    years_below integer NOT NULL CHECK (years_below >= 0),
    hysteresis_years integer NOT NULL CHECK (hysteresis_years > 0),
    recommend_demotion boolean NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (taxpayer, review_year),
    FOREIGN KEY (party, profile_revision) REFERENCES party_profile_version(party, revision),
    CHECK (NOT recommend_demotion OR years_below >= hysteresis_years)
);

CREATE TRIGGER annual_segmentation_no_mutation
    BEFORE UPDATE OR DELETE ON annual_segmentation
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE annual_segmentation;

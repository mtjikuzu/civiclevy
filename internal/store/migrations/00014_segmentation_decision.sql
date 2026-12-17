-- +goose Up
CREATE TABLE segmentation_decision (
    id                     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    party                  text        NOT NULL REFERENCES party(reference),
    profile_revision       integer     NOT NULL CHECK (profile_revision >= 1),
    application            text        NOT NULL DEFAULT '',
    pack_version           text        NOT NULL CHECK (length(pack_version) > 0),
    outcome                text        NOT NULL CHECK (outcome IN ('classified', 'refused')),
    size                   text        NOT NULL DEFAULT '',
    service_group          text        NOT NULL DEFAULT '',
    rule_id                text        NOT NULL CHECK (length(rule_id) > 0),
    reasons                text[]      NOT NULL DEFAULT '{}',
    size_rule_id           text        NOT NULL DEFAULT '',
    size_threshold         text        NOT NULL DEFAULT '',
    size_reasons           text[]      NOT NULL DEFAULT '{}',
    service_group_rule_id  text        NOT NULL DEFAULT '',
    service_group_threshold text       NOT NULL DEFAULT '',
    service_group_reasons  text[]      NOT NULL DEFAULT '{}',
    recorded_at            timestamptz NOT NULL,
    CONSTRAINT segmentation_decision_one_per_revision
        UNIQUE (party, profile_revision)
);

CREATE INDEX segmentation_decision_party_idx
    ON segmentation_decision (party, profile_revision DESC, id DESC);

-- +goose StatementBegin
CREATE FUNCTION reject_segmentation_decision_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'segmentation_decision is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER segmentation_decision_no_mutation
    BEFORE UPDATE OR DELETE ON segmentation_decision
    FOR EACH ROW
    EXECUTE FUNCTION reject_segmentation_decision_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS segmentation_decision_no_mutation ON segmentation_decision;
DROP FUNCTION IF EXISTS reject_segmentation_decision_mutation();
DROP INDEX segmentation_decision_party_idx;
DROP TABLE segmentation_decision;

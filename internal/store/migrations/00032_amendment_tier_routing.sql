-- +goose Up
-- Deterministic routing record for each submitted profile-amendment
-- revision. It preserves the applied tier, the fields that drove it and the
-- verification references that gate the committed profile change.
CREATE TABLE amendment_tier_route (
    reference            text        PRIMARY KEY CHECK (length(reference) > 0),
    application          text        NOT NULL REFERENCES party_application(reference),
    application_revision integer     NOT NULL CHECK (application_revision >= 1),
    party                text        NOT NULL REFERENCES party(reference),
    tier                 integer     NOT NULL CHECK (tier BETWEEN 0 AND 3),
    rule                 text        NOT NULL CHECK (length(rule) > 0),
    driver_fields        text[]      NOT NULL DEFAULT '{}',
    field_tiers          jsonb       NOT NULL DEFAULT '{}'::jsonb,
    pack_version         text        NOT NULL CHECK (length(pack_version) > 0),
    one_time_verified    boolean     NOT NULL DEFAULT false,
    registry_check_outcome text     NOT NULL DEFAULT '',
    step_up_reference    text        NOT NULL DEFAULT '',
    evidence_references  text[]      NOT NULL DEFAULT '{}',
    bank_details_changed boolean     NOT NULL DEFAULT false,
    refunds_held         integer     NOT NULL DEFAULT 0 CHECK (refunds_held >= 0),
    routed_at            timestamptz NOT NULL,
    CONSTRAINT amendment_tier_route_revision_key UNIQUE (application, application_revision)
);

CREATE INDEX amendment_tier_route_party_idx
    ON amendment_tier_route (party, application_revision DESC);

-- One out-of-band alert sent to a changed contact channel value. Tier 1
-- contact changes notify both the old and the new recipient.
CREATE TABLE contact_alert (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reference            text        NOT NULL UNIQUE CHECK (length(reference) > 0),
    application          text        NOT NULL REFERENCES party_application(reference),
    application_revision integer     NOT NULL CHECK (application_revision >= 1),
    party                text        NOT NULL REFERENCES party(reference),
    field_path           text        NOT NULL CHECK (length(field_path) > 0),
    channel              text        NOT NULL CHECK (channel IN ('phone', 'email')),
    recipient            text        NOT NULL CHECK (length(recipient) > 0),
    side                 text        NOT NULL CHECK (side IN ('old', 'new')),
    state                text        NOT NULL CHECK (state IN ('dispatched', 'failed')),
    dispatched_at        timestamptz NOT NULL,
    CONSTRAINT contact_alert_event_key
        UNIQUE (application, application_revision, field_path, side, recipient)
);

CREATE INDEX contact_alert_application_idx
    ON contact_alert (application, id);

-- Pending refund payouts can be flagged for hold while a Tier 3 bank change
-- is verified and approved. Only the hold flag is managed here.
CREATE TABLE refund_payout (
    reference  text        PRIMARY KEY CHECK (length(reference) > 0),
    taxpayer   text        NOT NULL REFERENCES taxpayer(reference),
    amount     text        NOT NULL CHECK (length(amount) > 0),
    state      text        NOT NULL CHECK (state IN ('pending', 'held', 'paid', 'cancelled')),
    hold_reason text       NOT NULL DEFAULT '',
    held_at    timestamptz,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT refund_payout_hold_check CHECK (
        (state = 'held' AND held_at IS NOT NULL AND length(hold_reason) > 0)
        OR (state <> 'held' AND held_at IS NULL AND length(hold_reason) = 0)
    )
);

CREATE INDEX refund_payout_pending_idx
    ON refund_payout (taxpayer)
    WHERE state = 'pending';

-- +goose Down
DROP INDEX IF EXISTS refund_payout_pending_idx;
DROP TABLE refund_payout;
DROP INDEX IF EXISTS contact_alert_application_idx;
DROP TABLE contact_alert;
DROP INDEX IF EXISTS amendment_tier_route_party_idx;
DROP TABLE amendment_tier_route;

-- +goose Up
ALTER TABLE owner_notice DROP CONSTRAINT owner_notice_check,
    ADD COLUMN office text,
    ADD COLUMN attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    ADD COLUMN revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    ADD COLUMN expires_at timestamptz,
    ADD COLUMN next_attempt_at timestamptz,
    ADD CONSTRAINT notice_payload CHECK (
        (state IN ('pending','sent','delivered','failed') AND channel IS NOT NULL
         AND recipient IS NOT NULL AND template_version IS NOT NULL AND body IS NOT NULL AND reason IS NULL)
        OR (state='unsendable' AND channel IS NULL AND recipient IS NULL
         AND template_version IS NULL AND body IS NULL AND reason IS NOT NULL)
    ),
    ADD CONSTRAINT notice_attempt CHECK (
        (attempts=0 AND expires_at IS NULL AND (state IN ('pending','unsendable') OR (channel='portal' AND state='delivered')))
        OR (attempts>0 AND expires_at IS NOT NULL AND channel IN ('email','sms') AND state IN ('sent','failed','delivered'))
    ),
    ADD CONSTRAINT notice_retry CHECK (next_attempt_at IS NULL OR (state='failed' AND next_attempt_at < expires_at));

UPDATE owner_notice n SET office=COALESCE(a.office,p.office),
    state=CASE WHEN n.channel='portal' THEN 'delivered' ELSE n.state END
FROM domain_events_outbox e
LEFT JOIN party_application a ON a.reference=e.data->>'target'
LEFT JOIN type_registration r ON r.reference=e.data->>'registration_reference'
LEFT JOIN taxpayer_status_request s ON s.reference=e.data->>'target'
LEFT JOIN taxpayer t ON t.reference=COALESCE(r.taxpayer,s.taxpayer)
LEFT JOIN party p ON p.reference=t.party
WHERE e.event_id=n.event_id;

CREATE INDEX notice_due ON owner_notice (next_attempt_at, id)
    WHERE channel IN ('email','sms') AND (state='pending' OR next_attempt_at IS NOT NULL);

CREATE TABLE owner_notice_history (
    notice_id bigint NOT NULL REFERENCES owner_notice(id),
    revision integer NOT NULL,
    attempt integer NOT NULL,
    state text NOT NULL CHECK (state IN ('sent','failed','delivered')),
    actor text NOT NULL,
    source text NOT NULL CHECK (source IN ('dispatch','retry','callback')),
    pack_version text NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (notice_id, revision)
);
CREATE UNIQUE INDEX notice_callback ON owner_notice_history (notice_id,attempt) WHERE source='callback';
CREATE TRIGGER notice_history_immutable BEFORE UPDATE OR DELETE ON owner_notice_history
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE owner_notice_history;
DROP INDEX notice_due;
ALTER TABLE owner_notice DROP CONSTRAINT notice_attempt, DROP CONSTRAINT notice_retry,
    DROP CONSTRAINT notice_payload, DROP COLUMN office, DROP COLUMN attempts,
    DROP COLUMN revision, DROP COLUMN expires_at, DROP COLUMN next_attempt_at;
UPDATE owner_notice SET state='pending' WHERE state<>'unsendable';
ALTER TABLE owner_notice ADD CONSTRAINT owner_notice_check CHECK (
    (state='pending' AND channel IS NOT NULL AND recipient IS NOT NULL
     AND template_version IS NOT NULL AND body IS NOT NULL AND reason IS NULL)
    OR (state='unsendable' AND channel IS NULL AND recipient IS NULL
     AND template_version IS NULL AND body IS NULL AND reason IS NOT NULL)
);

-- +goose Up
-- Several state transitions can share one registration revision.
CREATE INDEX type_history_as_of_idx ON history_record
    (target, recorded_at DESC, id DESC) WHERE purpose = 'tax_type_registration';

CREATE INDEX ownership_as_of_idx ON ownership_version
    (taxpayer, approved_at DESC, version DESC);

-- Application approvals publish the same sealed declaration as the immutable
-- profile in one transaction. Match both so an unrelated approval at the same
-- instant cannot supply an effective date. Independent declarations take
-- effect on approval, with individual stakes further limited by their dates.
CREATE VIEW ownership_effective_interval AS
SELECT o.taxpayer, o.version, o.approved_at AS recorded_at, o.payload_ciphertext,
       COALESCE(p.effective_date, (o.approved_at AT TIME ZONE 'UTC')::date) AS effective_date
FROM ownership_version o
LEFT JOIN LATERAL (
    SELECT i.effective_date
    FROM profile_effective_interval i
    JOIN party_profile_version v USING (party, revision)
    WHERE i.party = o.party AND i.recorded_at = o.approved_at
      AND decode(v.profile->>'ownership', 'base64') = o.payload_ciphertext
    ORDER BY i.revision
    LIMIT 1
) p ON true;

-- +goose Down
DROP VIEW ownership_effective_interval;
DROP INDEX ownership_as_of_idx;
DROP INDEX type_history_as_of_idx;

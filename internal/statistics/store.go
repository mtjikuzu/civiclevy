package statistics

// One statement gives every aggregate the same snapshot. Expand tax types
// separately so multiple registrations cannot multiply the other counts.
// Only catalogue codes and fixed categories may leave the database.
const aggregateSQL = `
WITH verified AS (
 SELECT t.reference, t.status,
        CASE WHEN s.size = ANY($1) THEN s.size END AS segment,
        CASE WHEN v.profile->>'primary_sector' = ANY($2) THEN v.profile->>'primary_sector' END AS activity,
        CASE WHEN v.profile->>'residence_status' IN ('resident','non_resident')
             THEN v.profile->>'residence_status' END AS residence,
        CASE WHEN p.kind = 'individual' AND v.profile->>'gender' = ANY($4)
             THEN v.profile->>'gender' END AS gender,
        CASE WHEN p.kind = 'individual'
                  AND v.profile->>'birth_date' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
                  AND v.profile->>'birth_date' <= $5::text
                  AND pg_input_is_valid(v.profile->>'birth_date', 'date')
             THEN extract(year FROM age($5::text::date::timestamp, (v.profile->>'birth_date')::date::timestamp))::int
        END AS years
 FROM taxpayer t
 LEFT JOIN party p ON p.reference = t.party
 LEFT JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
 LEFT JOIN LATERAL (
    SELECT size FROM segmentation_decision WHERE party = t.party
    ORDER BY profile_revision DESC LIMIT 1
 ) s ON true
), memberships AS (
 SELECT DISTINCT taxpayer, CASE WHEN type = ANY($3) THEN type END AS code
 FROM type_registration WHERE state IN ('active','suspended','closed')
)
SELECT dimension, coalesce(label,'unknown'), status, count(*)
FROM verified CROSS JOIN LATERAL (VALUES
 ('status',NULL), ('segment',segment), ('activity',activity), ('residence',residence),
 ('gender',gender), ('age_band',CASE WHEN years BETWEEN 0 AND $6
     THEN ($8::text[])[width_bucket(years, $7::int[])] END)
) AS bands(dimension,label)
GROUP BY dimension,label,status
UNION ALL
SELECT 'tax_type',coalesce(m.code,'unknown'),v.status,count(*)
FROM verified v LEFT JOIN memberships m ON m.taxpayer = v.reference
GROUP BY m.code,v.status
UNION ALL
SELECT 'quarantine','','',count(*) FROM quarantine_record WHERE state='quarantined'
UNION ALL
SELECT 'duplicate','',resolution,count(*) FROM review_candidate GROUP BY resolution
UNION ALL
SELECT 'check','',outcome,count(*) FROM verification_check
WHERE outcome IN ('passed','failed') GROUP BY outcome`

const snapshotSQL = `SELECT cutoff, totals FROM register_statistics WHERE singleton`

// A slower, earlier window must never overwrite a newer report.
const publishSQL = `
 INSERT INTO register_statistics (cutoff, totals) VALUES ($1, $2)
 ON CONFLICT (singleton) DO UPDATE SET cutoff = excluded.cutoff, totals = excluded.totals
 WHERE register_statistics.cutoff < excluded.cutoff`

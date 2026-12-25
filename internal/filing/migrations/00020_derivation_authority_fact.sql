-- +goose Up
-- Every instruction kind's shadow comparisons agree with Filing's own
-- derivation, so Filing now treats the fact as authoritative for all of them.
UPDATE filing.derivation_authority
SET authority = 'fact', revision = revision + 1, updated_at = now()
WHERE authority <> 'fact';

ALTER TABLE filing.derivation_authority ALTER COLUMN authority SET DEFAULT 'fact';

-- +goose Down
ALTER TABLE filing.derivation_authority ALTER COLUMN authority SET DEFAULT 'instruction';

UPDATE filing.derivation_authority
SET authority = 'instruction', revision = revision + 1, updated_at = now()
WHERE authority <> 'instruction';

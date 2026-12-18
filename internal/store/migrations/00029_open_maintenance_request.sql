-- +goose Up
-- A party/taxpayer may hold at most one open profile-amendment maintenance
-- request (submitted or held awaiting a decision). Drafts and closed requests
-- remain unrestricted.
CREATE UNIQUE INDEX party_application_one_open_amendment
    ON party_application (party_ref)
    WHERE purpose = 'profile_amendment' AND state IN ('submitted', 'held');

-- +goose Down
DROP INDEX IF EXISTS party_application_one_open_amendment;

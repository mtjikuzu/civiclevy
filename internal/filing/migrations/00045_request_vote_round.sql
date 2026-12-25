-- +goose Up
-- A send back followed by a resend starts a fresh vote round. Earlier votes
-- stay append-only for audit but no longer count, and the same voter may
-- decide again in the new round.
ALTER TABLE filing.request
    ADD COLUMN vote_round integer NOT NULL DEFAULT 1 CHECK (vote_round >= 1);
ALTER TABLE filing.request_vote
    ADD COLUMN vote_round integer NOT NULL DEFAULT 1 CHECK (vote_round >= 1);
ALTER TABLE filing.request_vote
    DROP CONSTRAINT request_vote_request_voter_key;
ALTER TABLE filing.request_vote
    ADD CONSTRAINT request_vote_request_voter_round_key
    UNIQUE (request, voter, vote_round);

-- +goose Down
ALTER TABLE filing.request_vote
    DROP CONSTRAINT request_vote_request_voter_round_key;
ALTER TABLE filing.request_vote
    ADD CONSTRAINT request_vote_request_voter_key UNIQUE (request, voter);
ALTER TABLE filing.request_vote DROP COLUMN vote_round;
ALTER TABLE filing.request DROP COLUMN vote_round;

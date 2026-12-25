-- +goose Up
-- A group extension moves several obligations under one request, so the
-- extension fact is unique per request and obligation rather than per request.
ALTER TABLE filing.obligation_extension
    DROP CONSTRAINT obligation_extension_pkey;
ALTER TABLE filing.obligation_extension
    ADD PRIMARY KEY (request, obligation);

-- +goose Down
-- Restoring the per-request key requires at most one extension row per
-- request; append-only group extension facts are not discarded on rollback.
ALTER TABLE filing.obligation_extension
    DROP CONSTRAINT obligation_extension_pkey;
ALTER TABLE filing.obligation_extension
    ADD PRIMARY KEY (request);

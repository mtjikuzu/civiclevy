-- +goose Up
-- One original version per return. Later kinds replace or amend it but a
-- second original for the same return is refused by the database.
CREATE UNIQUE INDEX return_version_one_original_key
    ON filing.return_version ("return")
    WHERE kind = 'original';

-- +goose Down
DROP INDEX filing.return_version_one_original_key;

-- +goose Up
-- Local simulation only. A missing source row also means unavailable.
CREATE TABLE synthetic_customs_source (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    available boolean NOT NULL
);
INSERT INTO synthetic_customs_source (available) VALUES (true);

CREATE TABLE synthetic_customs_declaration (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    declared_on date NOT NULL,
    direction text NOT NULL CHECK (direction IN ('import', 'export')),
    status text NOT NULL CHECK (status IN ('accepted', 'rejected', 'cancelled'))
);
CREATE INDEX synthetic_customs_recent ON synthetic_customs_declaration (taxpayer, declared_on)
    WHERE status = 'accepted';

-- +goose Down
DROP TABLE synthetic_customs_declaration;
DROP TABLE synthetic_customs_source;

-- +goose Up
ALTER TABLE accounting.charge
    ADD COLUMN relieved boolean NOT NULL DEFAULT false;
ALTER TABLE accounting.charge
    DROP CONSTRAINT charge_pkey,
    DROP CONSTRAINT charge_check1;
ALTER TABLE accounting.charge
    ALTER COLUMN entry_id DROP NOT NULL;
ALTER TABLE accounting.charge
    ADD COLUMN id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY;
ALTER TABLE accounting.charge
    ADD CONSTRAINT charge_entry_unique UNIQUE (entry_id),
    ADD CONSTRAINT charge_relief_requires_entry CHECK (entry_id IS NOT NULL OR relieved),
    ADD CONSTRAINT charge_relief_shape CHECK (NOT relieved OR (entry_id IS NULL AND posted_minor = 0 AND due_minor = 0)),
    ADD CONSTRAINT charge_posted_minor_check CHECK (relieved OR (posted_minor <> 0 AND posted_minor <= due_minor));
CREATE UNIQUE INDEX charge_relief_once ON accounting.charge (liability_id, component) WHERE relieved;

-- +goose Down
DROP INDEX accounting.charge_relief_once;
ALTER TABLE accounting.charge
    DROP CONSTRAINT charge_relief_shape,
    DROP CONSTRAINT charge_relief_requires_entry,
    DROP CONSTRAINT charge_posted_minor_check,
    DROP CONSTRAINT charge_entry_unique;
ALTER TABLE accounting.charge
    DROP COLUMN id,
    DROP COLUMN relieved;
ALTER TABLE accounting.charge
    ALTER COLUMN entry_id SET NOT NULL;
ALTER TABLE accounting.charge
    ADD CONSTRAINT charge_pkey PRIMARY KEY (entry_id),
    ADD CONSTRAINT charge_check1 CHECK (posted_minor <> 0 AND posted_minor <= due_minor);

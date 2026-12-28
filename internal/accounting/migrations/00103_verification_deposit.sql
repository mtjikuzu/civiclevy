-- +goose Up
-- Read model of paid verification deposits. Each deposit is one general
-- ledger entry: its debit names the pack expense account and its credit names
-- the paying bank account. The ledger remains the sole evidence.
CREATE VIEW accounting.verification_deposit AS
SELECT e.business_reference AS deposit_reference,
       j.journal_reference,
       e.effective_on AS paid_on,
       e.currency,
       debit.ledger_account AS expense_account,
       credit.ledger_account AS bank_chart_account,
       credit.bank_account,
       credit.amount_minor
  FROM accounting.ledger_entry e
  JOIN accounting.ledger_journal j ON j.id = e.journal_id
  JOIN accounting.ledger_line debit ON debit.entry_id = e.id AND debit.line_no = 1 AND debit.side = 'debit'
  JOIN accounting.ledger_line credit ON credit.entry_id = e.id AND credit.line_no = 2 AND credit.side = 'credit'
 WHERE e.kind = 'verification_deposit';

ALTER VIEW accounting.verification_deposit OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.verification_deposit FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT ON accounting.verification_deposit TO civiclevy_accounting_runtime;

-- +goose Down
DROP VIEW accounting.verification_deposit;

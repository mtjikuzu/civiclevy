-- +goose Up
-- Read model of non-tax receipts. Each receipt is one general ledger entry:
-- its debit names the paying bank account and its credit names the pack
-- revenue account selected by the evidence's revenue code.
CREATE VIEW accounting.non_tax_receipt AS
SELECT e.business_reference AS payment_reference,
       j.journal_reference,
       e.effective_on AS value_on,
       e.currency,
       debit.ledger_account AS bank_chart_account,
       debit.bank_account,
       credit.ledger_account AS revenue_account,
       debit.amount_minor
  FROM accounting.ledger_entry e
  JOIN accounting.ledger_journal j ON j.id = e.journal_id
  JOIN accounting.ledger_line debit ON debit.entry_id = e.id AND debit.line_no = 1 AND debit.side = 'debit'
  JOIN accounting.ledger_line credit ON credit.entry_id = e.id AND credit.line_no = 2 AND credit.side = 'credit'
 WHERE e.kind = 'non_tax_receipt';

ALTER VIEW accounting.non_tax_receipt OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.non_tax_receipt FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT ON accounting.non_tax_receipt TO civiclevy_accounting_runtime;

-- +goose Down
DROP VIEW accounting.non_tax_receipt;

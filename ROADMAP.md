# Roadmap

This is the public, high-level roadmap for CivicLevy. It says what exists, what is planned next and what is aspirational. Future work has no committed order or dates.
CivicLevy is in early development and is not ready for live data. The only country pack shipped is the fictional Republic of Example.

For what each release contains, see the [changelog](CHANGELOG.md). To take part, see [CONTRIBUTING.md](CONTRIBUTING.md) and [GOVERNANCE.md](GOVERNANCE.md).

## Done

Four modules work today in one service, each with a documented API, event catalogue and journey tests.

- **Registry.** Registration and the permanent TIN, tax-type registration, maintenance, office transfers, structures and ownership, suspension and closure, migration screening, and an append-only history.
- **Filing and Returns.** Obligations, return drafts, validation, submission and signed receipts, assessments, amendments, extensions, paper and bulk intake, and the handoff of liabilities to Accounting.
- **Accounting ledger.** A double-entry ledger shared by the taxpayer and revenue views, allocation of payments, interest and penalty charges, bank reconciliation, suspense, adjustment journals, periods and financial statements, and the balance answers the registry's closure gates read.
- **Payments.** Payment orders and signed receipts, bank and mobile payments, cash desks, cheques, problem payments, instalment plans, refund claims and verification, payout accounts and batches, and tourist VAT refunds. See the [API guide](api/guide.md#payment-orders) and [event catalogue](api/asyncapi-payments.yaml).

The local demo still uses simulated payment evidence. [Sender takeover](api/guide.md#payment-sender-families) moves clearing, refunds, plans and tourist refunds to Payments independently. Accounting remains the only writer of ledger postings.

## Later

These are directions, not commitments, and none has a place in the order.

- Notices and objections.
- Debt management and enforcement, replacing the simulated Enforcement module.
- Real country packs through the country pack seam, each with independent tax expert review.
- Certification and compliance mappings. These are aspirational. CivicLevy does not claim any certification, regulatory compliance or endorsement today.

## How to influence it

Open an issue to propose or discuss a capability. If you run a revenue authority, work on public-sector systems or do research and want to pilot CivicLevy, see [Support and funding](README.md#support-and-funding).

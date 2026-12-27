# Roadmap

This is the public, high-level roadmap for CivicLevy. It says what exists, what is planned next and what is aspirational. It has no dates and no committed order beyond "next", and it will change as the project learns.
CivicLevy is in early development and is not ready for live data. The only country pack shipped is the fictional Republic of Example.

For what each release contains, see the [changelog](CHANGELOG.md). To take part, see [CONTRIBUTING.md](CONTRIBUTING.md) and [GOVERNANCE.md](GOVERNANCE.md).

## Done

Three modules work today in one service, each with a documented API, event catalogue and journey tests.

- **Registry.** Registration and the permanent TIN, tax-type registration, maintenance, office transfers, structures and ownership, suspension and closure, migration screening, and an append-only history.
- **Filing and Returns.** Obligations, return drafts, validation, submission and signed receipts, assessments, amendments, extensions, paper and bulk intake, and the handoff of liabilities to Accounting.
- **Accounting ledger.** A double-entry ledger shared by the taxpayer and revenue views, allocation of payments, interest and penalty charges, bank reconciliation, suspense, adjustment journals, periods and financial statements, and the balance answers the registry's closure gates read.

The detailed backlogs behind these are [`specs/roadmap-v1.2.md`](specs/roadmap-v1.2.md) for the registry, [`specs/roadmap-filing-v1.md`](specs/roadmap-filing-v1.md) for Filing and [`specs/roadmap-ledger-v1.md`](specs/roadmap-ledger-v1.md) for Accounting.

## Next: Release 4, Payments

Today a simulated Payments sender stands in for a payment system: the ledger consumes cleared-payment, refund and plan evidence but nothing in CivicLevy captures a payment. The next release replaces that sender with a real Payments module that owns money coming in and going out. It is planned to cover:

- payment orders and receipts
- bank statement reconciliation extensions
- problem payments
- refund claims, with verification and payout
- payout accounts and batches
- instalment plans
- tourist VAT refunds
- cash-desk sessions and cheques

## Later

These are directions, not commitments, and none has a place in the order.

- Notices and objections.
- Debt management and enforcement, replacing the simulated Enforcement module.
- Real country packs through the country pack seam, each with independent tax expert review.
- Certification and compliance mappings. These are aspirational. CivicLevy does not claim any certification, regulatory compliance or endorsement today.

## How to influence it

Open an issue to propose or discuss a capability. If you run a revenue authority, work on public-sector systems or do research and want to pilot CivicLevy, see [Support and funding](README.md#support-and-funding).

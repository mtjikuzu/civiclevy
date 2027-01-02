# Changelog

All notable changes to CivicLevy are recorded here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project aims to follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html). While the major version is 0, the HTTP API and the database schema can still change between releases.

CivicLevy is in early development and is not ready for live data. The only country pack shipped is the fictional Republic of Example.

## [Unreleased]

### Added

- A treasury officer can close an operator reimbursement whose payout the bank rejected or returned with `POST /api/v1/operator-reimbursements/{reimbursement}/closure`. The reimbursement is cancelled with a recorded reason, its claims are released so the operator can request them again, and the bank outcome and any reversed credit stay unchanged.
- A hosting kit for a public demo under `demo/hosting`: a rate-limiting reverse proxy with a short landing page, memory and CPU caps and restart policies for every container, a nightly reset of the demo to fresh fictional data, and a check that runs in CI.
- `civiclevy upgrade-preflight` lists card payouts that share one receipt digest before an upgrade. An existing database holding such payouts cannot take migration `00211`, which makes a card receipt unique. Payments now refuses to upgrade before applying any migration, names the receipts and claims in the start-up error, and changes nothing. [`docs/payments.md`](docs/payments.md#upgrading-a-database-with-a-duplicate-card-receipt) describes how to reconcile them.

### Fixed

- An operator reimbursement that lists a claim already queued for an individual payout is still refused with 409, and now answers `invalid_state` at that claim instead of `exit_not_validated`.

## [0.3.0] - 2026-12-28

The first tagged release. It covers three working modules in one service: the Registry, Filing and Returns, and the Accounting ledger. Everything before this release was developed on `main` without tags.

### Registry

- Registration of individuals and organisations, with an identity check that does not reserve the identity, duplicate screening at submission, reviewer resolution of matches, escalation for senior approval, and one permanent TIN on approval.
- Browser, mobile, USSD and offline assisted-capture channels that share the same country pack checks, with signed queue synchronisation and an offline registration QR verifier.
- A public lookup for TIN and VAT numbers, and a limited customs pass for non-resident and occasional traders that can be used, revoked or converted into a full registration.
- Tax-type registration, profile amendment, document replacement, segmentation and effective permissions, each with revision checks and history.
- Office transfers with handover and acceptance, structures and ownership (parent and branch structures, memberships, mandates, representative agents, beneficial ownership with an export), and the daily run for promotion transfers, dormancy and deregistration.
- Suspension, closure, succession and reactivation gated on clearance, including balance clearance read from the Accounting ledger.
- Legacy-batch screening, quarantine and release, and ranked leads for unregistered operators.
- Maker-checker separation of duties, office scoping, idempotent writes, RFC 9457 problem responses and an append-only history.
- A country pack mechanism with startup validation and checksums, and a dedicated database schema with least-privilege roles.

### Filing and Returns

- Obligations derived from registration events and the country pack's statutory calendar, with dated extensions, extension overrides and pack-driven return definitions.
- Return drafts with validation and computed values, submission with idempotency and signed receipts, versioned assessments, nil filing, bulk submission by agents, and pre-populated and paper returns with counter receipts, barcode decoding, batches and double-pass capture.
- Amendments, cancellations, rejections and deemed returns, with officer work lists and review clearances.
- A liability handoff to Accounting with acknowledgement, refusal visibility, backoff retries and a supervisor retry.
- A filing performance report and an event catalogue for Filing.

### Accounting ledger

- A double-entry journal in integer minor units where every line names a chart account, so the taxpayer ledger and the revenue ledger are two views of the same rows. It posts Filing's liability handoffs by default.
- Taxpayer accounts, statements and consolidated balances, ledger chart and inquiry, cash journals, bank statements with matching and approved reconciliation, and a suspense queue with clearance.
- Payment allocation, credit sweeps, credit reallocation, nightly interest and late-payment penalty charges, payment due-date extensions and problem payments.
- Penalty, waiver, write-off, reinstatement, adjustment and reversal journals through maker-checker requests, general ledger vouchers, and revenue budgets with budget execution.
- Accounting periods with a trial balance, month close, fiscal year close, and the statements of financial performance and financial position and a direct-method cash flow statement.
- Checked import of historical handoffs, chain verification, reconciliation runs, job progress and report snapshots, with a cutover runbook in [`docs/accounting.md`](docs/accounting.md).
- Balance answers for the registry's closure gates: debit, credit, reserved and available credit, collectable arrears and tax posted but not yet due.
- Payments, Audit and Enforcement are still simulated senders and receivers behind the real contracts. Accounting consumes cleared-payment, refund and plan evidence from them but does not capture payments.

### Hardening

Cross-module fixes merged on 27 and 28 December 2026:

- A payment, allocation or refund now counts with the tax or credit it settles, so a taxpayer who pays early no longer reads as holding a false credit (#595).
- Tax that is posted but not yet due is shown to the registry's closure gates. Deregistration waits until it is paid, and suspension and office transfer show the amount without blocking (#596).
- The Accounting ledger is the registry's only balance source. The pushed balance snapshot route, the balance source comparison route, the `CIVICLEVY_BALANCE_SOURCE` setting and the `registry.registration_balance_snapshot` table are removed, which would otherwise have left every registry balance gate failing as unavailable (#597).
- A cancellation that restores a refund return now carries the refund verification hold onto its handoff (#593).
- A supervisor retry of a refused two-entry replacement handoff no longer fails with HTTP 500 (#594).
- Recording the suspension balances gate a second time no longer leaves routed tasks that disagree with the stored check (#599).
- Money-path journey tests run registration, Filing, simulated payment, the real ledger and registry closure end to end on the production wiring (#598).

[Unreleased]: https://github.com/mtjikuzu/civiclevy/compare/v0.3.0...HEAD
[0.3.0]: https://github.com/mtjikuzu/civiclevy/releases/tag/v0.3.0

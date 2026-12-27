# Roadmap: Taxpayer and Revenue Accounting PRD v1.2 onto the build (reconciled)

The product reference is the Taxpayer & Revenue Accounting (TAC + RAC) PRD v1.2 (ACC-001 to ACC-058), adopted by A0a. Version 1.0 of that PRD is context only. **Version 1.2 renumbered the whole catalogue, so every ACC number here is a version 1.2 number.** A requirement that only version 1.0 states is written "v1.0 ACC-nnn".

The build contract is [ARCHITECTURE.md](../ARCHITECTURE.md), [ADR 0001 to 0006](../docs/adr/README.md) and the Accounting model recorded by A0a as [ADR 0007](../docs/adr/0007-accounting-model.md).

This is the single reconciled plan that implementation is dispatched from, item by item. Two planning passes each wrote a ledger plan from the same inputs, and two testing plans numbered the journeys. Where the plans agreed, one item is kept. Where they differed, the choice was made on the PRD, the ADRs and the code as built, and the reason is recorded in the ledger plan reconciliation report. The captain's Release 3 schema and API contract are reconciled in sections 2.3 and 5.4. Code was read at commit `b0a25aa8`.

This file sits beside [the registry roadmap](roadmap-v1.2.md) and [the filing roadmap](roadmap-filing-v1.md) and uses the same item shape.

Release 3 items are A0a to A8s: 139 items in nine epics, so they never clash with the registry's R and E items or Filing's F items. Section 10 is **Release 4 (provisional, incomplete)**: refunds, instalment plans, tourist refunds and an optional thin payment capture, 30 items whose ids start with R4-. They are not Release 3 work and are not to be dispatched as such.

Each item's Proves line names the journeys it helps prove, by id (JL1 to JL61). Section 11 lists them. [The ledger journey list](journeys-ledger-v1.md) gives each journey's purpose and the requirement traceability.

## Precedence

1. ARCHITECTURE.md, the ADRs and the registry's API conventions win on how things are built. The PRD wins on what Accounting must do.
2. Each item names the ACC ids it implements, and any REG or FIL id it serves. Every Given, When, Then case under an item becomes at least one automated test.
3. Where the PRD names a mechanism the build does not use (two-decimal money columns, rounding of intermediate steps, UUID idempotency keys, two ledgers kept equal, CEL sorts and formulas, YAML packs, `/v1/tac` and `/v1/rac` paths, action verbs in paths, a generic posting route, two-column maker and approver checks, row-level security, editing a posted row), implement the behaviour on the design below and record the difference in the item's pull request. The captain's schema and API contract for Release 3 are reconciled the same way, table by table and operation by operation, in sections 2.3 and 5.4.
4. The transition tables in section 3 are the only moves that exist. A state or move that an item needs and section 3 lacks is added to section 3 in the same pull request.
5. The register in section 4.3 is the only way money moves. A movement kind an item needs and the register lacks is added to the register in the same pull request, with its one source and its reversal pair.

## Decisions

### Settled by the captain

| # | Question | Decision |
| --- | --- | --- |
| S1 | How against what | The registry's ADRs, conventions and API style win on how. The PRD wins on what. |
| S2 | Deployment | One service. Accounting has its own schema and role from its first migration. |
| S3 | Pack rules | Typed pack tables plus a small set of formula kinds written in Go. CEL for guards only. No WASM. |
| S4 | Interfaces | Backend APIs first, to the standard a later frontend will be modelled on: field-named validation errors, structured refusal reasons, every journey provable end to end through the API. |
| S5 | Assurance and CI | About 90% or better assurance that features behave in production as in tests. CI stays one job inside 10 minutes, with no sharding and no skipped checks. Coverage 85% per package. Sonar zero issues. |
| S6 | Names | Republic of Example only. The PRD's country cohort and institution names stay illustrative. |
| S7 | Which PRD | Version 1.2 is authoritative. Version 1.0 is context. |
| S8 | Refunds and instalment plans | They belong to Release 4 (Payments & Refunds) and are planned in section 10 as provisional and incomplete. Release 3 keeps the ledger side: postings, set-off before a refund, balances, and plan visibility for the registry. |
| S9 | Late-filing penalties (Filing Q7) | Filing supplies lateness facts only. One penalty owner calculates amounts. |
| S10 | Performance figures (Filing Q10) | Rehearsal targets proved in a separate scale exercise, not CI gates. |
| S11 | Who captures payments before Release 4 | Nobody new. The ledger only consumes cleared-payment evidence, and a simulated sender supplies it until Release 4. This is the captain's answer of 26 December ("yes A"). A thin Payments intake is kept in section 10.4 as an optional early slice, not scheduled. |
| S12 | The captain's Release 3 schema and API contract | Inputs to this plan. Reconciled against the PRD, the ADRs and the existing API conventions under S1. Sections 2.3 and 5.4 record what is adopted and what changes. |

### Taken in this roadmap

- **D1. One module.** `internal/accounting`, schema `accounting`, role `civiclevy_accounting_runtime`, source `urn:civiclevy:accounting`. The simulation already uses all four names. The real module takes them over instead of choosing new ones, so Filing's contract does not change.
- **D2. One journal, two views.** Every line names a chart account. A line about a taxpayer also names the taxpayer account. The taxpayer ledger is the lines with an account. The revenue ledger is every line by chart account. The PRD's rule that the two ledgers always agree holds by construction, because they are the same rows.
- **D3. Accounting never captures a payment.** ADR 0004 gives payment evidence to the settlement owner. Accounting posts what it is given. Until Payments exists, a simulated Payments sender stands in, as the simulated Accounting receiver stood in for Filing. The captain confirmed this (S11).
- **D4. Money is integer minor units** in the pack currency, signed in `domain.Money`, positive on a line. On the wire it is a decimal string at the pack scale. No table has a numeric or floating point money column.
- **D5. Exact intermediates, one rounding.** Every formula works in exact fractions and rounds once at its output by pack policy. The PRD's banker's rounding becomes a second pack mode, `half_even`, added by A0j. The reference pack stays `half_up`.
- **D6. Effective days.** Assessed tax is effective on the liability's due date, whatever day the return was filed or amended. A payment is effective on its bank value date. A charge is effective on the last day it covers. The recording instant is never chosen by a caller. Assessed tax that is posted but not yet effective and not yet settled stays out of the debit, the net amount and the kind until its due date. The balance answer reports it as `not_yet_due`. Deregistration treats it as unpaid and waits until it is paid (`posted_not_yet_due`). Suspension and office transfer do not block on it and show the amount to the officer.
- **D7. Closed-period policy.** An entry belongs to the accounting period of its recording day in the pack zone. A caller cannot choose the period. A period can be closed only after it has ended, so no entry can land in a closed period, and a database guard refuses it if one tries. There is no reopen. A correction is a new entry in the open period that carries the original effective day. The one exception to the recording-day rule is the year end: while a fiscal year close is in progress, its adjusting and closing entries are recorded in the year's last period, which stays open until the year closes.
- **D8. A liability's status is derived.** `open`, `part_settled`, `settled` and `void` follow from the lines. Disputes, relief, extensions and plans are holds laid over a liability, so one liability can be part settled and disputed at once.
- **D9. Accounts open twice over.** On the registry's `type_registration_activated`, and at first posting if that event has not arrived. Events from two sources carry no order between them.
- **D10. Registry status never blocks a posting.** A suspended or deregistering registration still receives assessments, payments, charges and corrections. Refusing a payment would lose a money fact. This settles the point ADR 0004 left open.
- **D11. One lock per account.** A posting locks each taxpayer account it touches, in reference order, and bumps its `revision`. That revision is the source revision the registry sees. The hash chain is per account and uses the same lock. Journals that touch no taxpayer use one named chain.
- **D12. API style.** `/api/v1`, nouns, integer `revision`, RFC 9457. There is no route that posts arbitrary lines. Reasons are published names, not error URNs.
- **D13. Pack.** One JSON section, `accounting`, of typed tables. Sort tiers, formula kinds and day counts are names the Go code understands. Nothing in the pack is a program.
- **D14. One request shape for every officer journal.** Draft, submit, decide, send back, complete. Decisions go through the shared approval evaluator with a schedule pinned from the pack. The PRD's two-column check is replaced by vote rows and a trigger.
- **D15. A zero amount is recorded with no lines.** The entry exists, so a later reversal has something to point at and a retry finds the original. It moves no balance.
- **D16. All money is credit first.** A payment, a refundable assessment and a reallocation each create a credit. Allocation spends credit against liabilities. There is one allocation path, whatever the money's origin.
- **D17. Accounting computes the late-filing penalty** from Filing's lateness facts (S9). The PRD's `penalty.assessed` event is not consumed.
- **D18. Charges are remainders.** Interest and time-based penalties are a pure function of a liability's principal over time. Each run posts the function's value less what is already posted. A backdated payment or an amendment therefore restates charges in one net entry with no special case, which keeps v1.0 ACC-020 though version 1.2 dropped it.
- **D19. Refusals have names and a kind.** Filing's handoff is answered with the built acknowledgement or refusal. Any other source's instruction that cannot be applied is answered with `instruction_refused`. Each reason is marked retryable or not in section 4.5.
- **D20. The refund verification flag is a hold.** It comes from Filing's handoff. Release 4 owns verifying and lifting it.
- **D21. Projections, snapshots and the registry.** Running totals are written in the posting transaction and checked against a rebuild. Snapshots are built off the request path for statements and reports. The registry's balance gate is answered from the journal and never from a snapshot or a report.
- **D22. The bank.** Payments turns bank lines into payment evidence. Accounting reconciles its own cash lines to the bank statement and raises differences. It never creates a receipt from a statement line.
- **D23. A plan re-books debt, and the ledger does the booking.** Release 4 decides a plan. Accounting posts it: the covered amounts are credited and instalment liabilities are debited. Scheduled plan interest is held as deferred until an instalment is paid, so revenue is not recognised early. One plan covers one taxpayer account.
- **D24. Performance figures** in the PRD (500 postings a second, balance p95 under 200 ms, a sweep of 1,000,000 accounts in 25 minutes) are rehearsal targets under ADR 0005 (S10).
- **D25. Two penalties start as officer journals.** No registry event carries late-registration facts and Audit is not built. Late-registration and underpayment penalties are imposed by a penalty journal until those facts exist.
- **D26. Two kinds of number.** An officer journal gets a gapless voucher number from a locked counter. Every posting, officer or automatic, gets a journal reference that continues the simulation's `JRN-` sequence.
- **D27. The one-open-journal lock** covers officer journals and Release 4's refund and plan instructions. It does not cover automatic postings: handoffs, payments and charges are never blocked by an open journal.
- **D28. A write-off does not extinguish** unless its tier says so. Written-off debt leaves collectable arrears, stays on the statement and can be reinstated.
- **D29. A payment extension is not a filing extension.** Filing moves when a return is due and tells Accounting. A payment extension moves only when an assessed amount must be paid. The later date governs the late-payment penalty.
- **D30. Simulated senders.** Payments and Audit get a simulated sender each, with a service-role intake route, refused unless that sender's mode is `simulated`. Enforcement's existing simulation is reused as it is.
- **D31. No officer terminal interface and no row-level security.** APIs first (S4). Office scope is checked in the service, as the registry does.
- **D32. Release numbers.** The registry PRD's numbering stands: 4 Payments & Refunds, 5 Audit & Risk, 6 Enforcement & Relief. The ledger PRD's handoff table uses other numbers and is treated as an erratum.
- **D33. One ledger currency.** The journal is in the pack currency. A foreign-currency receipt is translated by a dated pack rate and the difference is posted. Foreign-currency accounts are not built.
- **D34. No clearance certificate and no composed verdict.** Version 1.2 dropped both. Accounting supplies balance facts to the registry and to whoever issues certificates.
- **D35. Withholding credits** are in version 1.0 only and are parked. Advance payments stay.
- **D36. The chart is pack content. Budgets are data.** The chart and posting rules ship in the pack. Budgets are captured, versioned and approved through requests.
- **D37. Cutover in two separate switches.** The handoff receiver switches after an import that keeps every journal reference. The registry's balance source was to switch later, per deployment, once payments reach the ledger there and a comparison agreed. Neither is a flag day. **The second switch is made:** the registry reads the ledger in every deployment and `CIVICLEVY_BALANCE_SOURCE`, the pushed snapshot route and table and the comparison are retired. The comparison listed only registrations with a pushed snapshot and nothing in the service pushed one, so it could never be clean or dirty, and the default left every registry balance gate failing `balance_unavailable`.
- **D38. The month seal stays.** Version 1.2 chains entries and locks the year. Version 1.0's monthly seal costs one item and gives a monthly proof, so it is kept.
- **D39. Sequence.** Seven increments (section 12.1). The ledger side of refunds and plans comes last, because nothing else in Release 3 waits on it and its contract leans on a Release 4 plan that is not written yet (D50).

### Added by the reconciliation

- **D40. The simulation's records stay.** `accounting.journal` and `accounting.handoff_acknowledgement` are kept as read-only evidence after the cutover, and the simulated receiver stays as a test double that production wiring refuses. Nothing the simulation acknowledged is deleted (ADR 0004).
- **D41. A registration view.** Accounting keeps its own small projection of the registry's registrations, built from events and filled once from the registry's snapshot (ADR 0001). It gives officer reads their office scope. It never blocks a posting (D10).
- **D42. One job run model.** Every background job records its run in `job_run` and is read through one route. A job item adds a kind, not a table.
- **D43. CI time first.** Three groundwork items recover and measure CI time before the ledger's tests arrive (A0b to A0d). Every later item records its cost against the written budget. CI stays one job of 10 minutes with every check (S5).
- **D44. One fact for a payment order.** `liability_settlement_changed` is published from a liability's first posting and on every change of its open amount. Payments builds the payment order from it and from nothing else.
- **D45. The automatic sweep waits for the journal lock.** A sweep moves credit the way a reallocation journal does, so it skips a taxpayer who has an open journal and picks the taxpayer up on its next run. Handoffs, payments and charges are still never blocked (D27).
- **D46. Proof before intake.** The invariants ADR 0004 lists are proved on synthetic journals by A1w, and the switch to the real receiver depends on that item.
- **D47. `active_plan` is a reference.** The registry's balance answer carries the plan's reference as text, not a flag.
- **D48. The captain's schema is adopted in content and changed in mechanism.** Every table's content has a home. Keys, types, money columns, the two table families, flags on immutable rows and row policies follow the ADRs and the repository's conventions (section 2.3).
- **D49. The captain's API contract is adopted in behaviour and changed in shape.** Every operation's behaviour is kept or placed in Release 4. Paths, errors, identifiers and idempotency follow `api/openapi.yaml` (section 5.4).
- **D50. The ledger side of refunds and plans is one separable epic.** Epic A6 is the only Release 3 work that leans on Release 4's shape. Nothing else in Release 3 depends on it, so it can be built last or held until the Release 4 plan is written.

## 1. Module shape

### 1.1 Boundary test

A CI test fails the build if `internal/accounting` or any package under it imports `internal/registration`, `internal/filing`, `internal/simulated` or `internal/wiring`, or if any of those except `internal/wiring` imports `internal/accounting`. Pure packages under `internal/accounting` (`calc`, `allocation`, `charge`, `bankfile`) import only `internal/domain` and the standard library. The runtime role can reach schema `accounting` and the narrow parts of `core` that Filing's role reaches, and nothing else.

### 1.2 What exists and has to move

| Exists today | Where | What happens |
| --- | --- | --- |
| Schema, role, version table and three migrations | `internal/simulated/accounting/migrations` | Move unchanged to `internal/accounting/migrations`. Goose versions 1 to 3 keep their numbers. New migrations continue from 4 (A0e) |
| `accounting.journal`, `accounting.handoff_acknowledgement` | Migration 2 | Read by the import (A2c). Kept afterwards as read-only evidence: A2g revokes insert (D40). The real tables use other names, so both sets live side by side |
| `accounting.journal_reference_seq` | Migration 2 | Kept. The real journal draws from it (A1d) |
| `accounting.outbox` and delivery tables | Migration 3 | Kept as they are (A0f) |
| The handoff parser and validation | `internal/simulated/accounting/contract.go` | Rewritten in `internal/accounting` against the same catalogue, with a drift test on shared fixtures (A0f, A1f) |
| The acknowledgement and refusal builders | `internal/filing/handoff_contract.go:271-299` | Accounting gets its own builders. Filing keeps its parsers. Shared fixtures prove they agree (A0f) |
| The simulated receiver | `internal/simulated/accounting/receiver.go` | Stays the default until A2g. Kept afterwards as a test double that production wiring refuses (D40) |
| `OpenAccountingStore` and the outbox source | `internal/wiring/accounting.go` | Point at the real module's migrations (A0e) |
| The registry's local balance adapter and pushed snapshots | `internal/registration/balance.go`, `balance_snapshot.go` | A wiring adapter was added beside them (A1r). Both were later retired, and the adapter is the registry's only balance source (D37) |
| The registry's refund task for destination `accounting` | `internal/wiring/delivery.go:153-158` | Unchanged in Release 3. It stays on the local task router until Release 4 takes it (R4-1h) |

### 1.3 Ports

Accounting declares each interface it needs. `internal/wiring` implements it over the other module's published query.

| Port | Declared by | Implemented over | Used for | Item |
| --- | --- | --- | --- | --- |
| `BalancePort` | Registry (exists) | Accounting's balance snapshot query | Suspension, deregistration, transfer and succession gates | A1r |
| `HandoffHistory` | Accounting | Filing's liability handoff query | Importing what the simulation acknowledged | A2c |
| `SnapshotArchive` | Accounting | The registry's pushed balance snapshots | Comparing the two balance sources | A2f (retired with the pushed snapshots, D37) |
| `LedgerFacts` | Release 4 (provisional) | Accounting's refundable balance and plan facts queries | Refund and plan eligibility | A6a, A6o |
| `RegistrationSnapshot` | Accounting | The registry's registration snapshot query | Filling the registration view | A0l |

## 2. Data model

All tables are in schema `accounting`. A reference to something another module owns is a text reference, never a foreign key. Every table that has states carries an integer `revision`.

### 2.1 Tables

| Cluster | Table | Key columns and constraints | Item |
| --- | --- | --- | --- |
| Chart and accounts | `ledger_account` | `code` primary key, `parent`, `level` 1 to 9, `class` (asset, liability, net_assets, revenue, expense), `normal_side`, `leaf`, `taxpayer_level`, `component`, `manual_allowed`, `gfs_code`, `active`. Loaded from the pack. A trigger refuses a change of class, side or level | A1a |
| | `taxpayer_account` | `account_reference` unique, `registration_reference`, `taxpayer_reference`, `tax_type`, `currency`, `revision`. Unique `(registration_reference, tax_type, currency)` | A1a |
| | `account_chain` | `(account_id, revision)` primary key, `journal_id`, `previous_sha256`, `sha256`. Append-only | A1c |
| Journal | `ledger_journal` | `journal_reference` unique, `recorded_at`, `posting_period`, `actor`, `voucher_number` unique when present, `pack_version` | A1b |
| | `ledger_entry` | `journal_id`, `source`, `kind`, `business_reference`, unique `(source, kind, business_reference)`, `content_sha256`, `effective_on`, `currency`, `nil`, `reverses_entry_id` with a partial unique index, `reason` | A1b |
| | `ledger_line` | `entry_id`, `line_no`, `ledger_account`, `side` (debit, credit), `amount_minor` greater than zero, `account_id`, `liability_id`, `credit_id`, `component`, `bank_account`. Debit lines come before credit lines | A1b |
| | `instruction` | Unique `(source, message, reference)`, `content_sha256`, `journal_id`, `applied_at` | A1f |
| | `instruction_refusal` | `source`, `message`, `reference`, `reason`, `refused_at`. Append-only log. A refusal does not block a retry | A1f |
| Liabilities | `liability` | `liability_reference` unique, `account_id`, `origin` (return, deemed, plan, plan_acceleration, penalty, fee), `origin_reference`, `period_start`, `period_end`, unique `(account_id, origin, origin_reference, period_start, period_end)`, `settlement`, `notified_on`, `revision` | A1g, A6n |
| | `liability_due_date` | `liability_id`, `due_on`, `statutory_due_on`, `cause`, `recorded_at`. Append-only | A1g, A1k |
| | `liability_balance` | `(liability_id, component)` primary key, `debit_minor`, `credit_minor`. A trigger refuses a decrease. A projection | A1g |
| | `assessment` | `liability_id`, `return_reference`, `version_no`, `entry_id`, `amount_minor` signed, `filed_on`, `first_filed_on`, lateness facts, `cause`. Append-only | A1g |
| Money in | `credit` | `credit_reference` unique, `account_id`, `origin` (payment, assessment, advance, reallocation, set_off, suspense_clearance, refund_interest), `origin_reference`, `effective_on`, `period_start`, `period_end`, `earmark`, `swept` | A1h |
| | `credit_balance` | `credit_id` primary key, `granted_minor`, `spent_minor`. A projection | A1h |
| | `receipt` | Unique `(source, payment_reference)`, `amount_minor`, `value_on`, `channel`, `bank_account`, `purpose`, target fields, `payer_text`, `state`, `original_currency`, `original_amount` | A3b |
| | `allocation` | `entry_id`, `credit_id`, `liability_id`, `component`, `amount_minor` greater than zero, `policy`, `reverses_allocation_id` with a partial unique index. Append-only | A3e |
| | `suspense_item` | `suspense_reference` unique, `receipt_id`, `amount_minor`, `value_on`, `payer_text`, `state`, `revision` | A3i |
| | `job_run` | `kind`, `as_of`, `cutoff`, `pack_version`, `state`, counts, `checkpoint`. One table for every job's runs (D42). A sweep and a charges run are rows of their kind | A0m |
| Charges and holds | `charge` | `liability_id`, `component`, `covers_from`, `covers_to`, `basis_minor`, `due_minor` (the function's value), `posted_minor` signed (the remainder), `capped`, `entry_id`, `run_id`. Append-only | A4a |
| | `recalculation` | `liability_id`, `from_day`, `cause`, `queued_at`, `done_at` | A4j |
| | `hold` | Unique `(source, hold_reference)`, `kind` (dispute, relief, extension, plan, refund_verify), `account_id`, `liability_id`, `amount_minor`, `stops_interest`, `stops_penalty`, `stops_collection`, `effective_from`, `effective_to`, `state`, `revision` | A4k |
| Officer journals | `request` | `request_reference` unique, `kind`, `state`, `taxpayer_reference`, `payload` (typed per kind), `amount_minor`, pinned schedule, `maker`, `parent_request_id`, `revision`. Partial unique index on `taxpayer_reference` over open root requests | A5a, A5d |
| | `request_vote` | `request_id`, `level`, `actor`, `decision`, `reason`. Unique `(request_id, actor)`. A trigger refuses the maker. Append-only | A5c |
| | `voucher_counter` | `(fiscal_year, type)` primary key, `last_number` | A5b |
| | `write_off` | `liability_id`, `tier` (W1 to W4), `extinguishes`, `amount_minor`, `entry_id`, `reinstated_by_entry_id` | A5k |
| | `payment_extension` | `liability_id`, `sequence` 1 or 2, `due_on`, `request_id`. Unique `(liability_id, sequence)` | A5m |
| | `problem_payment` | `receipt_id` or `refund_reference`, `class` (dishonoured, unclaimed, written_back, fraudulent), `source_party` (authority, taxpayer), `state`, `revision` | A5o |
| Refund and plan ledger side | `credit_reservation` | `credit_id`, `purpose`, `reference`, `amount_minor`, `state` (active, consumed, released), `revision`. Unique `(purpose, reference, credit_id)` | A1v |
| | `refund_payable` | `refund_reference` unique, `account_id`, `amount_minor`, `state` (raised, settled, returned), `revision` | A6g |
| | `plan_marker` | `plan_reference` unique, `account_id`, `state` (active, settled, unwound), `activated_on`, `revision` | A6l |
| Treasury | `cash_reference` | `line_id` unique, `bank_reference`, `added_by`. Append-only, one per cash line | A7f |
| | `bank_statement` | `statement_reference` unique, `bank_account`, `sequence_no`, `statement_on`, `file_sha256`, opening and closing balance, `state`. Unique `(bank_account, sequence_no)` | A7g |
| | `bank_statement_line` | `statement_id`, `entry_reference`, `value_on`, `amount_minor` signed, `reference_text`, `state`. Unique `(bank_account, sequence_no, entry_reference)` | A7g |
| | `bank_match` | `statement_line_id`, `ledger_line_id`, `method` (automatic, manual), `actor`. Append-only. One live match per side | A7j |
| | `bank_reconciliation` | `bank_account`, `from_on`, `to_on`, book and bank balances, `unexplained_minor`, `state`, `request_id` | A7l |
| Close and reporting | `accounting_period` | `period` primary key (year and month), `fiscal_year`, `state`, `revision` | A8a |
| | `period_total` | `(period, ledger_account, tax_type)`, `debit_minor`, `credit_minor`, `built_through_journal_id` | A7c |
| | `period_seal` | `period` primary key, first and last journal id, `entry_count`, `content_sha256`, `previous_sha256` | A8e |
| | `reconciliation_difference` | `run_id`, `stream`, `subject`, `expected_minor`, `found_minor`, `state` (open, explained) | A7m, A8c |
| | `account_snapshot` | `(account_id, cutoff)`, balances by component, collectable, credit. Built by a job | A8d |
| | `fiscal_year_close` | `fiscal_year` primary key, `stage`, `request_id`, `closing_journal_id` | A8g |
| | `revenue_budget`, `revenue_budget_line` | `fiscal_year`, `version`, `state`. Lines by month, tax type, chart account and office | A8m |
| | `statement_issue` | `issue_reference` unique, subject, range, cutoff, `document_sha256`, `channel` | A8p |
| | `report_snapshot` | `kind`, `cutoff`, `state`, rows | A8r |
| Delivery and cutover | `outbox`, `event_delivery`, `event_delivery_attempt`, `event_dead_letter` | Exist | A0f |
| | `import_progress` | `handoff_reference` watermark, counts, `state` | A2c |
| | `journal`, `handoff_acknowledgement` | The simulation's tables. Kept, read-only after A2g (D40) | A2g |
| | `registration_view`, `inbox_event` | One row per registration and tax type: taxpayer reference, office, statuses, registry revision. Built from registry events and one snapshot fill (D41) | A0k, A0l |

The PRD lists 24 tables. Five of them move to Release 4 (section 10). Section 2.3 maps all 24, table by table, against the captain's schema. The extra tables hold what the PRD requires and does not give a table: holds, charges, suspense, credits, the instruction log, the chain.

### 2.2 Invariants

The database enforces 1 to 11. Tests enforce the rest.

1. In every entry, debits equal credits. A deferred constraint trigger checks it at commit. An entry marked `nil` has no lines. Any other entry has at least two.
2. A line amount is a positive integer. A line has exactly one side.
3. `ledger_journal`, `ledger_entry`, `ledger_line`, `allocation`, `charge`, `assessment`, `account_chain`, `request_vote`, `cash_reference`, `bank_match`, `liability_due_date` and `period_seal` are append-only. A trigger rejects update and delete, and the runtime role holds only insert and select on them.
4. `(source, kind, business_reference)` is unique across all entries.
5. An entry is reversed at most once. An allocation is reversed at most once.
6. A line on a chart account marked `taxpayer_level` names a taxpayer account. A line on any other account does not. Only leaf accounts take lines.
7. A projected total never decreases. `liability_balance` and `credit_balance` only grow on each side.
8. A vote is never cast by the request's maker, and one actor votes once per request.
9. A taxpayer has at most one open root request of a locking kind.
10. An entry's posting period is open. The trigger refuses an entry for a closed period.
11. A liability has at most two payment extensions. A bank statement line is unique by bank account, sequence and entry reference.
12. Money is integer minor units in the pack currency. No table has a numeric or floating point money column.
13. Every journal that touches a taxpayer account advances that account's `revision` by one and adds one link to its chain, in the same transaction.
14. A journal, its lines, projections, history, audit record and outbox rows commit together or not at all.
15. For every liability and component, the projection equals the sum of its lines. For every credit, the projection equals the sum of its lines. A job proves it (A8c).
16. For every taxpayer-level chart account, the sum over taxpayer accounts equals the account's total. This is the control check, and it holds by construction (D2). A job proves it (A8b).
17. Spent plus reserved never exceeds granted on any credit.
18. A sweep that runs straight after a sweep posts nothing.
19. Posting the same instruction twice gives the first result. Posting the same reference with different content is refused and posts nothing.
20. The balance gate is answered from the journal. No code path reads `account_snapshot` or `report_snapshot` to answer the registry.

### 2.3 The captain's schema: what is adopted and what changes

The captain supplied a PostgreSQL 18 schema for Release 3 (`Civiclevy R3 Accounting Pg18 Ddl.sql`, 24 tables in six clusters, 12 enumerated types, four triggers, three row policies). It is the PRD's table list (ACC data model) made concrete. S1 applies to it: the content of every table is kept, and the mechanism follows the ADRs and what the repository already does. The checks behind each change were run against the repository at `b0a25aa8`.

**Adopted as written**

| From the schema | Where it lands |
| --- | --- |
| Append-only ledger rows, refused by trigger on update and delete | Invariant 3. The simulation's journal already does this (`internal/simulated/accounting/migrations/00002_accounting_journal.sql:52-58`) |
| Debits equal credits, checked by a deferred constraint trigger at commit | Invariant 1, on every journal and not only on officer vouchers |
| Posting to active leaf accounts only | Invariant 6 and the pack loader (A0g, A1a) |
| A locked fiscal year refuses a voucher | Invariant 10, on every entry and by period (A8a, A8h) |
| One open journal per taxpayer as a partial unique index, with a system-spawned child exempt | Invariant 9, `request` (A5d). Widened to cover Release 4's refund and plan instructions (D27) |
| A reversal names the entry it reverses, at most once | Invariant 5 (`reverses_entry_id` with a partial unique index) |
| Voucher number `^[0-9]{2}[A-Z0-9]{2}[0-9]{6}$`, by fiscal year and type | `voucher_counter` (A5b) |
| The eleven journal categories CJ, AD, P1, P2, RJ, RP, NP, W1 to W4 | The two-letter voucher type of each request kind (pack `accounting.vouchers`) |
| The eleven liability types and the twelve transaction code pairs | The PRD's codes, shown beside each movement kind in section 4.3 and carried as `component` and kind. `DUTIES` waits for Filing's ad hoc return (section 14) |
| Posting day and effective day kept apart | `recorded_at` and `effective_on` (D6, ADR 0002) |
| A previous hash and an entry hash on ledger rows | `account_chain`, one chain per account (D11) |
| At most two extensions per period, the second after the first, the new date later than the old | `payment_extension` (A5m) |
| Problem cheque classes, the mandatory source party, and the states reported, verified, reversed and penalised, closed | `problem_payment` (A5o to A5q) |
| Six payment channels and the receipt states | `receipt` (A3b) |
| Write-off tiers, the non-extinction default, the legal authority reference, reinstatement | `write_off` (A5k, A5l) |
| Nine chart levels, class, normal side, statistics code, leaf and active flags | Pack `accounting.chart` and `ledger_account` (A0g, A1a) |
| A posting rule per transaction code and tax type with a debit and a credit leaf and dated validity | Pack `accounting.postingRules` (A0g) |
| Voucher types transfer, receipt and payment, drafts private to their maker, debits above credits | `request` of kind `ledger_voucher` (A7b) |
| Bank accounts with a role and a linked chart account | Pack `accounting.bankAccounts` (A0g, A7e) |
| A bank entry unique by bank account, sequence number and entry reference | `bank_statement_line` (A7g) |
| Reconciliation states open, reconciling, pending approval, approved and locked | Section 3.8 |
| Year close stages with a hash of each trial balance and one closing voucher | `fiscal_year_close` (A8g, A8h) |
| Budgets by year, month, version, chart account, tax type and office | `revenue_budget`, `revenue_budget_line` (A8m) |
| Statement type, range, opening and closing balance, delivery channel, SHA-256 and credential id | `statement_issue` (A8p, A8q) |

**Changed, and why**

| In the schema | In this plan | Why |
| --- | --- | --- |
| Schema `civiclevy_acc` | Schema `accounting`, role `civiclevy_accounting_runtime` | Both exist and Filing's contract names the source (D1). A second schema would split the journal reference sequence the cutover must keep |
| UUID keys from `uuidv7()` | Identity keys, text references on the wire | No migration in the repository uses a UUID. Filing and the registry use identity columns and text references, and the handoff already carries text business references (`internal/filing/handoff_contract.go:52-60`) |
| Twelve enumerated types in upper case | `text` with a check constraint, lower case | The repository has no `CREATE TYPE`. States are lower-case text with a check (`internal/filing/migrations/00014_return_version.sql:13`). The PRD's upper-case codes stay as reference labels in section 4.3 |
| `NUMERIC(18,2)` money, debit and credit columns side by side | Integer minor units, one positive amount and a side | ADR 0003 point 1 and Filing's handoff table (`internal/filing/migrations/00030_liability_handoff.sql:35`). Two decimals is the reference pack's scale, not a rule (`republic-of-example.json:198`) |
| Two table families: `ledger_entries` for the taxpayer ledger, `rac_journal_vouchers` and `rac_journal_lines` for the revenue ledger, kept equal by the application | One journal: `ledger_journal`, `ledger_entry`, `ledger_line`. The taxpayer ledger and the revenue ledger are two views of the same lines (D2) | ADR 0004 derives balances from the journal and asks for balanced lines (`docs/adr/0004-ledger.md:22`, `:24`). Rows that are the same cannot disagree, so the PRD's rule that both ledgers commit together holds by construction. Every figure the two families would hold can be read from the views. This is the largest change to the schema and is listed first under Decisions taken in the report |
| `idempotency_key UUID UNIQUE` on each entry | Unique `(source, kind, business_reference)` with a content digest | ADR 0004 point 3 (`:23`): the identity must not depend on the delivery, and changed content under the same key is a conflict |
| `is_disputed`, `is_suspended`, `is_written_off` on `ledger_entries` | `hold` rows and `write_off` rows that point at a liability | The same schema makes `ledger_entries` immutable, so a flag on it could never change. A dispute begins and ends |
| `reversed_at` and `reversal_reason` on `ledger_allocations` | An allocation is reversed by a new allocation row that names it | Append-only (ADR 0004 `:24`). The original stays as written |
| `ON DELETE CASCADE` on journal lines, voucher lines and instalments | No cascade on anything that has been submitted. A draft is replaced by a new revision | A submitted journal is evidence |
| `approved_by` beside `created_by` with a check that they differ | Vote rows through the shared approval evaluator, with a trigger that refuses the maker | ADR 0003 point 3: amount bands and ordered levels need more than one approver column. The schema's check is the two-person special case |
| Journal lines typed in by the officer (`tac_journal_lines`) | A typed payload per request kind, turned into lines by that kind's one handler | ADR 0004 `:21`: one posting handler per movement kind. Only the adjustment journal and the ledger voucher take drafted lines, and only on accounts the chart opens to manual posting |
| Row policies by `app.office_code` and `app.role` | Office scope checked in the service, protected reads audited | The repository has no row policy. The registry and Filing check scope in the service (D31). The private draft rule of ACC-050 is kept as a service check with a test (A7b) |
| `taxpayer_accounts` unique on `(tin_id, tax_type_code)` with `office_code` and `account_status` columns | Unique `(registration_reference, tax_type, currency)` with the taxpayer reference stored. Office and status are read from `registration_view` | Filing's handoff and the registry's balance question both name the registration (`internal/filing/handoff_contract.go:72-92`, `internal/registration/balance.go:17-21`). An office or status copied onto the account would go stale after a transfer. Status never blocks a posting (D10) |
| `fx_rate`, `original_currency` and `original_amount` on every entry | On `receipt` only, with the pack rate pinned | One ledger currency (D33). Only a foreign receipt is translated (A7n) |
| One `bank_reconciliations` row holds a statement entry, its match and the approval | `bank_statement`, `bank_statement_line`, `bank_match`, `bank_reconciliation` | A line is loaded once, matched perhaps more than once over time, and approved as part of a period |
| `account_snapshots` with collectable arrears and refundable credit | `account_snapshot`, built by a job | Kept for statements and reports. Never read to answer the registry (invariant 20, ADR 0005) |
| `refund_claims`, `tourist_vat_claims`, `payment_plans`, `payment_plan_instalments`, `plan_terminations` | Release 4, schema `payments` (section 10.2). Release 3 holds `credit_reservation`, `refund_payable` and `plan_marker` | S8. Each column of the five tables has a home in section 10 |
| `payment_receipts` written by Accounting | `receipt`, written only from cleared-payment evidence | S11 and ADR 0004 `:21`: the settlement owner supplies payment evidence |

**Table by table**

| # | Schema table | Final table or home | Release |
| --- | --- | --- | --- |
| 1 | `taxpayer_accounts` | `taxpayer_account` | 3 |
| 2 | `ledger_entries` | `ledger_journal`, `ledger_entry`, `ledger_line` (lines that name a taxpayer account) | 3 |
| 3 | `ledger_allocations` | `allocation` | 3 |
| 4 | `account_snapshots` | `account_snapshot` | 3 |
| 5 | `tac_journals` | `request`, `request_vote`, `voucher_counter` | 3 |
| 6 | `tac_journal_lines` | `request.payload` before posting, `ledger_line` after | 3 |
| 7 | `refund_claims` | `payments.refund_claim`. Ledger side: `credit_reservation`, `refund_payable` | 4, ledger side 3 |
| 8 | `tourist_vat_claims` | `payments.tourist_claim`. Ledger side: the `tourist_refund` kind | 4, ledger side 3 |
| 9 | `payment_plans` | `payments.plan`. Ledger side: `plan_marker` | 4, ledger side 3 |
| 10 | `payment_plan_instalments` | `payments.plan_instalment`. Ledger side: one `liability` of origin `plan` per instalment | 4, ledger side 3 |
| 11 | `plan_terminations` | `payments.plan_termination`. Ledger side: the reversal and the accelerated liability | 4, ledger side 3 |
| 12 | `due_date_extensions` | `payment_extension` with its `request` | 3 |
| 13 | `payment_receipts` | `receipt` | 3 |
| 14 | `problem_cheques` | `problem_payment` | 3 |
| 15 | `taxpayer_statements` | `statement_issue` | 3 |
| 16 | `writeoff_decisions` | `write_off` with its `request` | 3 |
| 17 | `chart_of_accounts` | Pack `accounting.chart`, loaded into `ledger_account` | 3 |
| 18 | `rac_accounting_rules` | Pack `accounting.postingRules` | 3 |
| 19 | `rac_journal_vouchers` | `request` of kind `ledger_voucher` before posting, `ledger_journal` after | 3 |
| 20 | `rac_journal_lines` | `ledger_line`, with `cash_reference` for a bank reference added later | 3 |
| 21 | `bank_accounts` | Pack `accounting.bankAccounts` | 3 |
| 22 | `bank_reconciliations` | `bank_statement`, `bank_statement_line`, `bank_match`, `bank_reconciliation` | 3 |
| 23 | `fiscal_year_closures` | `fiscal_year_close`, `accounting_period`, `period_seal` | 3 |
| 24 | `revenue_budgets` | `revenue_budget`, `revenue_budget_line` | 3 |

An implementer who needs a column that the schema has and section 2.1 lacks adds it in the item that owns the table and says so in the pull request (Precedence 3).

## 3. State machines

Any move not listed is refused with `409 invalid_state`. Every move writes history and increments `revision`.

### 3.1 Liability settlement (derived)

The service sets this from the lines in the posting transaction. No caller sets it.

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `open` | First assessment or charge | Assessed amount above zero |
| (none) | `void` | A zero assessment | Assessed amount is zero |
| `open` | `part_settled` | Allocation, waiver, write-off or plan activation | Open amount above zero and below assessed |
| `open`, `part_settled` | `settled` | The same | Open amount is zero and assessed above zero |
| `part_settled`, `settled` | `open`, `part_settled` | Allocation reversal, dishonour, reinstatement, an amendment upward | Open amount above zero |
| any | `void` | A reversal with no replacement | Assessed amount is zero |
| `void` | `open` | A restored or later version | Assessed amount above zero |

### 3.2 Receipt

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `applied` | `payment_cleared` names a known account | A credit is created |
| (none) | `suspense` | `payment_cleared` names no known account | A suspense item is created |
| `suspense` | `applied` | Suspense clearance completes | The request is approved |
| `applied` | `reversed` | A problem payment is verified as dishonoured or fraudulent | Allocations released first |

### 3.3 Request (every officer journal)

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `draft` | The maker creates it | The maker holds the role for the kind. A draft is visible only to its maker |
| `draft` | `pending_approval` | Submission | Kind-specific validation passes. No other open root request for the taxpayer (9). A voucher number is minted |
| `pending_approval` | `sent_back` | A checker sends it back | A reason is given |
| `sent_back` | `pending_approval` | The maker resubmits | Validation passes again. The voucher number is kept |
| `pending_approval` | `approved` | The last required vote | The pinned schedule is satisfied by distinct signers, none the maker |
| `approved` | `completed` | The journal posts, in the same transaction as the last vote | The kind's posting guards pass. If they fail, the vote is refused and the request stays `pending_approval` |
| `pending_approval` | `rejected` | A checker rejects | A reason is given |
| `draft`, `sent_back` | `cancelled` | The maker cancels | None |

A child request (a set-off spawned by a refund instruction) is created `approved` by the system, inherits its parent's standing and does not count against the lock.

### 3.4 Suspense item

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `unallocated` | A receipt goes to suspense | None |
| `unallocated` | `clearance_pending` | A clearance request is submitted | The target account exists |
| `clearance_pending` | `cleared` | The request completes | The credit is created with the bank value date |
| `clearance_pending` | `unallocated` | The request is rejected or cancelled | None |

### 3.5 Hold

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `active` | A placed event, an approved extension, a plan activation, a flagged handoff | The source is the one allowed for the kind |
| `active` | `lifted` | A lifted event, plan end, the extension date passing, a release | `effective_to` is not before `effective_from` |

### 3.6 Problem payment

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `reported` | An officer or a Payments event reports it | Class and source party are given |
| `reported` | `verified` | A second officer verifies | Not the reporter |
| `verified` | `reversed` | The reversal and any penalty post | Class is dishonoured or fraudulent and the source party is the taxpayer |
| `reported`, `verified` | `closed` | Found not to be a problem, or the class needs no ledger entry | A reason is given |

### 3.7 Refund payable and plan marker (ledger side of Release 4)

| Thing | From | To | Cause | Guard |
| --- | --- | --- | --- | --- |
| Credit reservation | (none) | `active` | Credit is reserved for a purpose and reference | The account is locked and the unspent, unreserved amount covers the request |
| | `active` | `consumed` | The reserved credit is spent | The matching debit posts in the same transaction |
| | `active` | `released` | The reservation is lifted | The credit is available again |
| Refund payable | (none) | `raised` | `refund_approved` applied | Set-off posted first. Residual above zero |
| | `raised` | `settled` | `refund_disbursed` | Amount equals the payable |
| | `raised` | `returned` | `refund_failed` or `refund_cancelled` | The credit is restored |
| | `settled` | `returned` | A refund recall (unclaimed, written back) | The reversal pair exists |
| Plan marker | (none) | `active` | `plan_activated` applied | The covered amounts are still open |
| | `active` | `settled` | The last instalment settles | All instalment liabilities are `settled` |
| | `active` | `unwound` | `plan_terminated` applied | Unpaid instalments reversed and one accelerated liability raised |

### 3.8 Bank reconciliation

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `open` | An officer starts one for a bank account and range | Statements cover the range with no gap in sequence |
| `open` | `reconciling` | Matching begins | None |
| `reconciling` | `pending_approval` | The maker submits | Unexplained difference is within the pack tolerance |
| `pending_approval` | `approved_locked` | A checker approves | Not the maker. Matches in the range can no longer change |
| `pending_approval` | `reconciling` | A checker sends it back | A reason is given |

### 3.9 Accounting period and fiscal year

| Thing | From | To | Cause | Guard |
| --- | --- | --- | --- | --- |
| Period | (none) | `open` | The first posting of the month, or the job at month start | None |
| | `open` | `closing` | A close request is submitted | The period has ended |
| | `closing` | `closed` | The close request completes | Trial balance balanced, no open difference, bank reconciliations for the period approved, the seal written |
| | `closing` | `open` | The request is rejected, or a guard fails | None |
| Fiscal year | (none) | `pre_close` | A year close request is submitted | Every period of the year is `closed` except the last, which has ended |
| | `pre_close` | `adjusting` | The pre-close trial balance is accepted | It balances |
| | `adjusting` | `adjusted` | Adjusting journals are done | The adjusted trial balance balances |
| | `adjusted` | `closed_locked` | The request completes | Closing entries posted. Every revenue and expense account is zero. The last period is `closed` |

### 3.10 Job run

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `claimed` | A schedule or an officer starts a run | No other run of that kind is `claimed` or `running` |
| `claimed` | `running` | A worker takes the lease | The cutoff is frozen |
| `running` | `finished` | The last item commits | None |
| `running` | `stopped` | An officer stops it, or the lease expires | The checkpoint is saved |
| `stopped` | `running` | A worker resumes it | Same cutoff, from the checkpoint |

## 4. Event contract

Accounting's catalogue is `api/asyncapi-accounting.yaml` (A0f). It lists what Accounting publishes and, as consumed messages, the shape it expects from each sender, the way Filing's catalogue lists Accounting's two replies today.

### 4.1 Consumed

| Source | Message, version | What Accounting does | Sender today | Item |
| --- | --- | --- | --- | --- |
| `urn:civiclevy:filing` | `liability_handoff_requested` v1 | Posts each entry, then acknowledges or refuses | Built | A1f to A1j |
| | `obligation_due_date_changed` v1 | Records the liability's new due date | Built | A1k |
| Registry | `type_registration_activated` | Opens the taxpayer account | Built | A1u |
| | Registration, tax type and transfer events | Keeps `registration_view` current | Built | A0k |
| `urn:civiclevy:payments` | `payment_cleared` v1 | Creates a credit or a suspense item, then allocates | Simulated (A3a) | A3b |
| | `payment_problem_reported` v1 | Opens a problem payment | Simulated | A5o |
| | `refund_reservation_requested` v1, `refund_cancelled` v1 | Reserves or releases credit, or returns a raised payable | Simulated, Release 4 | A6d, A6i |
| | `refund_approved` v1 | Posts the set-off, raises the refund payable | Simulated, Release 4 | A6f, A6g |
| | `refund_disbursed` v1, `refund_failed` v1, `refund_recalled` v1 | Settles or returns the payable | Simulated, Release 4 | A6h, A6i |
| | `refund_hold_released` v1 | Lifts the refund verification hold | Simulated, Release 4 | A6b |
| | `refund_interest_due` v1 | Credits refund delay interest | Simulated, Release 4 | A6j |
| | `tourist_refund_paid` v1 | Posts the tourist refund | Simulated, Release 4 | A6k |
| | `plan_activated` v1, `plan_terminated` v1 | Books and unwinds a plan | Simulated, Release 4 | A6l, A6n |
| `urn:civiclevy:enforcement` | `relief_hold_placed` v1, `relief_hold_lifted` v1 | Places and lifts a relief hold | Built as a simulation | A4l |
| `urn:civiclevy:audit` | `dispute_hold_placed` v1, `dispute_hold_lifted` v1 | Places and lifts a dispute hold on a stated amount | Simulated (A4m) | A4m |

Not consumed: Filing's `refund_claim_flagged` (the handoff's own flag is enough), the registry's refund clearance instruction (Release 4, R4-1h), and the PRD's `assessment.finalized` and `penalty.assessed`, which nothing publishes.

### 4.2 Published

Source `urn:civiclevy:accounting`, type prefix `io.civiclevy.accounting.`. All are version 1.

| Action | Published when | Main fields | Known consumers | Item |
| --- | --- | --- | --- | --- |
| `liability_handoff_acknowledged` | A handoff is applied | `handoff_reference`, `business_references`, `journal_reference`, `acknowledged_at` | Filing | A1i |
| `liability_handoff_refused` | A handoff cannot be applied | `handoff_reference`, `reason` | Filing | A1i |
| `account_balance_changed` | A journal touches a taxpayer account | `account_reference`, `registration_reference`, `taxpayer_reference`, `tax_type`, `currency`, `revision`, `debit`, `credit`, `available_credit`, `journal_reference`, `cause` | Enforcement, reporting, Payments | A1n |
| `liability_settlement_changed` | A liability is created, or the open amount of any of its components changes | `liability_reference`, `account_reference`, `registration_reference`, `tax_type`, `origin`, period, due date, `settlement`, open amount by component, account `revision` | Payments (the payment order and plans, D44), Filing (payment status), Enforcement | A1o, A3l |
| `payment_allocated` | A receipt is applied | `payment_reference`, `account_reference`, allocations, unspent credit, `journal_reference` | Payments | A3l |
| `payment_held_in_suspense` | A receipt goes to suspense | `payment_reference`, `suspense_reference` | Payments | A3i |
| `suspense_cleared` | A suspense item is cleared | `suspense_reference`, `account_reference`, `journal_reference` | Payments | A5e |
| `payment_reversed` | A problem payment is reversed | `payment_reference`, `class`, penalty amount, `journal_reference` | Payments, Enforcement | A5p, A5q |
| `charge_posted` | A charge entry posts | `liability_reference`, `component`, signed amount, days covered, `capped` | Notices, reporting | A4a |
| `instruction_refused` | An instruction from any source but Filing cannot be applied | `source`, `message`, `reference`, `reason` | The sender | A3a |
| `refund_reserved` | Credit is reserved for a refund | `refund_reference`, `account_reference`, amount | Payments | A6d |
| `refund_ready` | Set-off is posted and the payable raised | `refund_reference`, set-offs applied, `net_residual`, `voucher_number` | Payments | A6g |
| `refund_settled`, `refund_returned` | The payable settles or returns to credit | `refund_reference`, `journal_reference` | Payments, the registry through Release 4 | A6h, A6i |
| `plan_booked` | A plan is activated in the ledger | `plan_reference`, instalment liability references | Payments | A6l |
| `plan_settled`, `plan_unwound` | The last instalment settles, or a termination posts | `plan_reference`, `journal_reference`, accelerated amount | Payments, Enforcement | A6n, A6o |
| `arrears_escalated` | Collectable debt on an account passes a pack age | `account_reference`, amount, oldest due date, payment notice date | Enforcement | A8s |
| `period_closed`, `fiscal_year_closed` | A period or year closes | period or year, seal hash, totals by treasury code | Reporting, treasury export | A8e, A8h |

### 4.3 The movement kind register

One authorised source and one handler per kind (ADR 0004). An unknown kind, a kind from the wrong source, or a second handler for a kind is refused at startup or at intake. The PRD's upper-case codes are shown for reference.

| Kind | Reversed by | One source | PRD code | Debit | Credit | Item |
| --- | --- | --- | --- | --- | --- | --- |
| `assessment` | `assessment_reversal` | Filing | `ASSMT_DR` | Receivable, tax | Tax revenue. A negative amount swaps to revenue against taxpayer credit | A1g, A1h, A1j |
| `payment` | `payment_reversal` | Payments | `PAYMT_CR` | Cash at bank | Taxpayer credit, or suspense | A3b, A5p |
| `allocation` | `allocation_reversal` | Accounting | (clearing) | Taxpayer credit | Receivable by component | A3e, A3g |
| `reallocation` | `reallocation_reversal` | Accounting, by a credit reallocation journal or the sweep | `REALLOC_TR` | Taxpayer credit on the giving side | Taxpayer credit on the receiving side | A3h, A5f |
| `interest` | `interest_reversal` | Accounting | `INTR_DR` | Receivable, interest | Interest revenue | A4a, A4i |
| `late_payment_penalty` | `late_payment_penalty_reversal` | Accounting | `PEN_LP_DR` | Receivable, penalty | Penalty revenue | A4e |
| `late_filing_penalty` | `late_filing_penalty_reversal` | Accounting | `PEN_LF_DR` | Receivable, penalty | Penalty revenue | A4d |
| `penalty` | `penalty_reversal` | Accounting, by a penalty journal or a plan termination | `PEN_LR_DR` and others | Receivable, penalty | Penalty revenue | A5i |
| `waiver` | `waiver_reversal` | Accounting, by a waiver journal | `INTR_REV` as waiver | Remission expense | Receivable, penalty or interest | A5j |
| `adjustment` | `adjustment_reversal` | Accounting, by an adjustment journal | (AD) | As drafted, on accounts open to manual posting | As drafted | A5g |
| `write_off` | `write_off_reinstatement` | Accounting, by a write-off journal | `WRTOFF_CR` | Write-off expense or impairment allowance | Receivable | A5k, A5l |
| `suspense_clearance` | `suspense_clearance_reversal` | Accounting | (none) | Suspense | Taxpayer credit | A5e |
| `dishonour_penalty` | `dishonour_penalty_reversal` | Accounting | (none) | Receivable, fee | Fee revenue | A5q |
| `set_off` | `set_off_reversal` | Accounting, on a Payments refund instruction | `SETOFF_CR` | Taxpayer credit on the refunding account | Receivable on the indebted account, through a clearing account | A6f |
| `refund` | `refund_reversal` | Payments | `REFUND_DR` | Taxpayer credit, then refund payable | Refund payable, then cash at bank | A6g, A6h |
| `refund_interest` | `refund_interest_reversal` | Payments | (none) | Refund interest expense | Taxpayer credit | A6j |
| `tourist_refund` | `tourist_refund_reversal` | Payments | (rule in ACC-044) | Tourist refunds | Cash at bank, refund account | A6k |
| `plan_capital` | `plan_capital_reversal` | Payments | `RPP_ISTL_DR` | Receivable, plan capital | Receivable of the covered liabilities | A6l, A6n |
| `plan_interest` | `plan_interest_reversal` | Payments | `RPP_INT_DR` | Receivable, plan interest | Deferred plan interest | A6l, A6m, A6n |
| `plan_interest_recognition` | `plan_interest_recognition_reversal` | Accounting, inside the allocation that clears plan interest. No officer reverses it alone | (none) | Deferred plan interest | Interest revenue | A6m |
| `ledger_voucher` | `ledger_voucher_reversal` | Accounting, by a ledger voucher | (RAC voucher) | As drafted, never on a taxpayer-level account | As drafted | A7b |
| `fx_difference` | `fx_difference_reversal` | Accounting | (ACC-007) | Cash or exchange loss | Exchange gain or cash | A7n |
| `impairment` | `impairment_reversal` | Accounting | (ACC-056) | Impairment expense | Impairment allowance | A8i |
| `closing` | none | Accounting, by the year close | (ACC-055) | Revenue accounts | Accumulated surplus, and the reverse for expenses | A8h |

### 4.4 The Filing contract, unchanged

`liability_handoff_requested` version 1 stays exactly as built. Accounting's reading of it:

- Each entry is one movement. `post` is kind `assessment`. `reverse` is kind `assessment_reversal` and names the business reference it reverses. Entries apply in order, all or none.
- The liability is found by registration, tax type, return type and period. It is created by the first post.
- The effective day of every entry is the handoff's `due_date` (D6). `statutory_due_date` is kept beside it.
- A zero amount is recorded with no lines (D15). A negative amount creates a credit for the period.
- `refund_verify_hold` true on a handoff that creates a credit places a refund verification hold on that credit (D20).
- The lateness facts are stored with the assessment and drive the late-filing penalty (D17).
- One handoff gets one journal and one `journal_reference`, however many entries it has.

### 4.5 Refusal reasons

Filing's handoff. The first four are the simulation's and keep their names.

| Reason | Meaning | A retry can succeed |
| --- | --- | --- |
| `handoff_reference_conflict` | The handoff reference was applied with different content | No |
| `business_reference_conflict` | A business reference was applied with different content | No |
| `reversal_target_not_posted` | A reverse entry names a post that is not in the journal | Yes, once the target posts |
| `reversal_already_applied` | The named post was already reversed by another entry | No |
| `currency_not_ledger_currency` | An entry's currency is not the pack currency | No |
| `amount_scale_invalid` | An amount has more decimals than the pack scale | No |
| `tax_type_unknown` | The pack has no such tax type | No |
| `period_invalid` | The period ends before it starts | No |

The reasons marked No are what Filing's abandon path (FR D34) has to handle. Building that path is Filing work.

Instructions from any other source are answered with `instruction_refused` and one of: `instruction_reference_conflict`, `account_unknown`, `liability_unknown`, `credit_insufficient`, `refund_hold_active`, `journal_lock_active`, `reservation_unknown`, `refund_amount_mismatch`, `plan_unknown`, `plan_not_active`, `plan_cover_changed`, `plan_schedule_unbalanced`, `fx_rate_missing`, `kind_unknown`, `source_not_authorised`, `currency_not_ledger_currency`, `amount_scale_invalid`.

Four reasons are not answers to a message. `balance_incomplete` and `balance_unavailable` are the balance port's answers to the registry (A1q). `accounting_mode_regression` and `import_mismatch` stop the service from starting (A2b, A2d). `period_locked` is the database guard on a closed period (A8a).

A payment is never refused for an unknown account. It goes to suspense. A missing or ambiguous posting rule is a pack fault, not a refusal: the pack fails to load, or the delivery fails and is retried, and nothing posts.

### 4.6 Rules for every message

- CloudEvents 1.0 through the module outbox, in the posting transaction. At least once. Consumers deduplicate.
- The ordering key is the account reference, or the taxpayer reference for a message about several accounts.
- Every payload has `schema_id` and `schema_version`. A breaking change is a new version. A message with an unknown version or a malformed payload goes to the dead letters as `unknown-version` or `malformed-payload` (`docs/registry-identifiers.md`).
- Money is a decimal string at the pack scale. A day is a date in the pack zone. An instant is RFC 3339 in UTC.
- A catalogue drift test builds every published message from real code and parses every consumed message with the real parser, against shared fixtures.

## 5. HTTP surface

### 5.1 Conventions

The registry's and Filing's. Base path `/api/v1`. Paths are nouns. Writes carry the resource's `revision` and are idempotent on a client request reference, and accept the existing optional `Idempotency-Key` header (section 5.4). Errors are RFC 9457 problems. `422` carries one entry per bad field with `pointer`, `reason` and a safe `detail`. `409` carries one published reason. `403` carries a reason. A resource outside the caller's scope is `404`. Work that finishes later returns `202` with a status link. Money is a decimal string at the pack scale. Every read of a taxpayer's account by an officer is a protected read and is audited. Paths are added to `api/openapi.yaml` and checked by the drift test.

### 5.2 Paths

| Who | Method and path | Purpose | Item |
| --- | --- | --- | --- |
| Taxpayer, agent, officer | `GET /api/v1/registrations/{registration_reference}/taxpayer-accounts`, `GET /api/v1/taxpayer-accounts/{account}` | Accounts and their running balance | A1l |
| | `GET /api/v1/taxpayers/{taxpayer_reference}/account-balance` | Consolidated balance: by account, collectable arrears, refundable net credit | A1q, A6a |
| | `GET /api/v1/taxpayer-accounts/{account}/statement` | Interim statement for a range, at an effective day and a recording cutoff | A1m |
| | `GET /api/v1/taxpayers/{taxpayer_reference}/account-statement` | Consolidated statement | A8o |
| | `GET /api/v1/taxpayer-accounts/{account}/liabilities`, `GET /api/v1/liabilities/{liability}` | Liabilities, components, charges, holds | A4o |
| | `GET /api/v1/taxpayer-accounts/{account}/receipts`, `GET /api/v1/receipts/{receipt}` | Receipts and where the money went | A3k |
| | `GET /api/v1/taxpayer-accounts/{account}/credits` | Credits, spent and reserved | A3k, A1v |
| | `POST /api/v1/liabilities/{liability}/payment-extensions` | Ask for more time to pay | A5m |
| | `POST /api/v1/statement-issues`, `GET /api/v1/statement-issues/{issue}`, `GET /api/v1/statement-issues/{issue}/verification` | Issue, fetch and verify a statement | A8p, A8q |
| Officer | `GET /api/v1/journals/{journal_reference}` | One journal with its entries and lines | A1l |
| | `GET /api/v1/refundable-balances` | Search accounts by refundable balance | A6a |
| | `GET /api/v1/suspense-items`, `GET /api/v1/suspense-items/{item}`, `POST /api/v1/suspense-items/{item}/clearances` | Suspense queue and clearance | A3i, A5e |
| | `GET /api/v1/accounting-requests/{request}`, `POST /api/v1/accounting-requests/{request}/submission`, `POST /api/v1/accounting-requests/{request}/decision`, `POST /api/v1/accounting-requests/{request}/cancellation`, `GET /api/v1/accounting-work` | Every officer journal uses these | A5a, A5c |
| | `POST /api/v1/taxpayer-accounts/{account}/credit-reallocations` | Credit reallocation journal | A5f |
| | `POST /api/v1/taxpayer-accounts/{account}/adjustments` | Adjustment journal | A5g |
| | `POST /api/v1/journals/{journal_reference}/reversals` | Reversal journal | A5h |
| | `POST /api/v1/liabilities/{liability}/penalties`, `POST /api/v1/liabilities/{liability}/waivers` | Penalty and waiver journals | A5i, A5j |
| | `POST /api/v1/liabilities/{liability}/write-offs`, `POST /api/v1/write-offs/{write_off}/reinstatements` | Write-off and reinstatement | A5k, A5l |
| | `POST /api/v1/receipts/{receipt}/problem-reports`, `GET /api/v1/problem-payments/{problem}`, `POST /api/v1/problem-payments/{problem}/verification` | Problem payments | A5o, A5p |
| | `POST /api/v1/credit-sweeps`, `GET /api/v1/credit-sweeps/{run}` | Start and watch a sweep | A3h |
| | `GET /api/v1/charge-runs/{run}` | A charges run | A4i |
| | `GET /api/v1/accounting-jobs`, `GET /api/v1/accounting-jobs/{run}` | Every job run, by kind | A0m |
| | `GET /api/v1/ledger-accounts`, `GET /api/v1/ledger-accounts/{code}`, `GET /api/v1/ledger-accounts/{code}/ledger` | Chart search, tree and ledger inquiry | A7a, A7d |
| | `POST /api/v1/ledger-vouchers` | Transfer, receipt and payment vouchers | A7b |
| | `GET /api/v1/cash-journals/{bank_account}`, `POST /api/v1/cash-lines/{line}/bank-reference` | Cash journals and late bank references | A7e, A7f |
| | `POST /api/v1/bank-statements`, `GET /api/v1/bank-statements/{statement}`, `POST /api/v1/bank-statement-lines/{line}/match` | Bank statements and matching | A7g to A7k |
| | `POST /api/v1/bank-reconciliations`, `GET /api/v1/bank-reconciliations/{reconciliation}` | Reconciliation statements | A7l |
| | `GET /api/v1/reconciliation-runs/{run}` | Four-stream and projection reconciliation results | A7m, A8c |
| | `GET /api/v1/accounting-periods/{period}`, `GET /api/v1/accounting-periods/{period}/trial-balance`, `POST /api/v1/accounting-periods/{period}/closes` | Periods, trial balance, month close | A8a, A8b, A8e |
| | `GET /api/v1/fiscal-years/{year}`, `POST /api/v1/fiscal-years/{year}/closes`, `GET /api/v1/fiscal-years/{year}/financial-statements` | Year close and statements | A8g to A8l |
| | `POST /api/v1/revenue-budgets`, `GET /api/v1/revenue-budgets/{budget}`, `GET /api/v1/budget-execution` | Budgets and budget against actuals | A8m, A8n |
| | `GET /api/v1/accounting-reports/{kind}` | Arrears and refund age reports | A8r, A6p |
| | `GET /api/v1/accounting-import`, `GET /api/v1/balance-source-comparisons` | Cutover progress and balance comparison (the comparison is retired, D37) | A2c, A2f |
| | `GET /api/v1/account-chains/{account}/verification` | Verify an account's hash chain | A8f |
| Service | `POST /api/v1/simulated-payments/messages`, `POST /api/v1/simulated-audit/messages` | Intake for the simulated senders. Refused unless that sender's mode is `simulated` | A3a, A4m |

### 5.3 Reasons

Generated from the Reasons line of every item in sections 9 and 10, so the catalogue and the backlog cannot disagree. Reasons that already exist in `api/openapi.yaml` (`not_found`, `stale_revision`, `idempotency_key_conflict`, `idempotency_in_progress`) keep their meaning and are not repeated.

**Requests refused over HTTP.** The status is the RFC 9457 problem's status, the reason is its `reason`, and a 422 names the field by JSON pointer.

| Status | Reason | Field | Items |
| --- | --- | --- | --- |
| 403 | `approval_level_missing` |  | A5c |
| 403 | `maker_is_approver` |  | A5c, A7l, R4-1b, R4-1f, R4-2d, R4-2h |
| 403 | `mandate_action_missing` |  | A0h, A1l, R4-1i |
| 403 | `office_scope_unknown` |  | A0l |
| 403 | `reporter_is_verifier` |  | A5o |
| 403 | `role_missing` |  | A0h, A5a |
| 403 | `simulated_sender_disabled` |  | A3a, A4m |
| 409 | `already_voted` |  | A5c |
| 409 | `bank_reconciliation_missing` |  | A8e |
| 409 | `bank_reference_present` |  | A7f |
| 409 | `budget_not_approved` |  | A8n |
| 409 | `budget_version_stale` |  | A8m |
| 409 | `credential_not_issued` |  | A8q |
| 409 | `credit_reserved` |  | A1v, A5f |
| 409 | `difference_open` |  | A8e |
| 409 | `entry_already_reversed` |  | A5h |
| 409 | `extension_already_open` |  | A5m |
| 409 | `extension_limit_reached` |  | A5m |
| 409 | `invalid_state` |  | A5a, R4-1b, R4-2d |
| 409 | `job_running` |  | A0m, A3h |
| 409 | `journal_lock_active` |  | A5d, R4-1a |
| 409 | `liability_settled` |  | A5m |
| 409 | `liability_under_hold` |  | A5k |
| 409 | `line_already_matched` |  | A7k |
| 409 | `period_not_ended` |  | A8e |
| 409 | `periods_not_closed` |  | A8g |
| 409 | `previous_period_open` |  | A8e |
| 409 | `receipt_already_reversed` |  | A5o, A5p |
| 409 | `reconciliation_locked` |  | A7f, A7k |
| 409 | `report_not_ready` |  | A8r |
| 409 | `revision_conflict` |  | A5a |
| 409 | `statement_already_loaded` |  | A7g |
| 409 | `statement_sequence_incomplete` |  | A7l |
| 409 | `suspense_not_unallocated` |  | A5e |
| 409 | `suspense_unreviewed` |  | A8e |
| 409 | `totals_not_current` |  | A8b |
| 409 | `trial_balance_unbalanced` |  | A8h |
| 409 | `unexplained_difference` |  | A7l |
| 409 | `write_off_already_reinstated` |  | A5l |
| 409 | `write_off_extinguished` |  | A5l |
| 409 | `year_close_not_open` |  | A8g |
| 409 | `year_not_ended` |  | A8g |
| 422 | `account_is_taxpayer_level` | `/lines/0/ledger_account` | A7b |
| 422 | `account_not_leaf` | `/lines/0/ledger_account` | A7b |
| 422 | `account_not_manual` | `/lines/0/ledger_account` | A5g |
| 422 | `account_not_revenue` | `/lines/0/ledger_account` | A8m |
| 422 | `account_unknown` | `/account_reference` | A5e |
| 422 | `amount_above_cap` | `/amount` | A5i |
| 422 | `amount_scale_invalid` | `/amount` | A3a |
| 422 | `bank_account_unknown` | `/bank_account` | A7e |
| 422 | `channel_unknown` | `/channel` | A8p, R4-Cc |
| 422 | `class_unknown` | `/class` | A5o |
| 422 | `component_not_waivable` | `/component` | A5j |
| 422 | `credit_insufficient` | `/amount` | A5f |
| 422 | `cutoff_in_future` | `/recorded_before` | A1m |
| 422 | `duplicate_entry_reference` | `/lines` | A7g |
| 422 | `entry_unknown` | `/business_reference` | A5h |
| 422 | `evidence_required` | `/evidence` | A5q |
| 422 | `evidence_required` | `/evidence_sha256` | A5g, A5i, R4-1f |
| 422 | `file_format_unknown` | `/file` | A7h |
| 422 | `file_malformed` | `/file` | A7h, R4-3b |
| 422 | `journal_unbalanced` | `/lines` | A5g, A7b |
| 422 | `kind_not_reversible` | `/business_reference` | A5h |
| 422 | `match_amount_mismatch` | `/ledger_lines` | A7k |
| 422 | `message_unknown` | `/message` | A3a |
| 422 | `month_outside_year` | `/lines/0/month` | A8m |
| 422 | `nothing_to_write_off` | `/liability` | A5k |
| 422 | `opening_balance_mismatch` | `/opening_balance` | A7g |
| 422 | `penalty_kind_unknown` | `/penalty_kind` | A5i |
| 422 | `period_invalid` | `/period` | A7d |
| 422 | `query_too_short` | `/q` | A7a |
| 422 | `range_invalid` | `/from` | A1m, A8o |
| 422 | `range_invalid` | `/minimum` | A6a |
| 422 | `reason_code_unknown` | `/reason_code` | A5g |
| 422 | `reason_required` | `/reason` | A5c |
| 422 | `report_kind_unknown` | `/kind` | A8r |
| 422 | `sequence_gap` | `/sequence_no` | A7g |
| 422 | `source_party_required` | `/source_party` | A5o, R4-Ce |
| 422 | `statement_kind_unknown` | `/kind` | A8j |
| 422 | `statement_total_mismatch` | `/closing_balance` | A7g |
| 422 | `subject_required` | `/taxpayer_reference` | A8p |
| 422 | `target_other_taxpayer` | `/target_account` | A5f |
| 422 | `tier_unknown` | `/tier` | A5k |
| 422 | `voucher_type_mismatch` | `/type` | A7b |
| 422 | `waiver_above_open` | `/amount` | A5j |

**Messages refused.** Carried in a refused acknowledgement to Filing, in `instruction_refused` to any other source, in a port's answer, or as the reason the service will not start.

| Reason | Items |
| --- | --- |
| `account_unknown` | A6d, R4-1h |
| `accounting_mode_regression` | A2b |
| `amount_scale_invalid` | A1f |
| `balance_incomplete` | A1q |
| `balance_unavailable` | A1q |
| `business_reference_conflict` | A1e |
| `credit_insufficient` | A1v |
| `currency_not_ledger_currency` | A1f, A3b |
| `fx_rate_missing` | A7n |
| `handoff_reference_conflict` | A1f |
| `import_mismatch` | A2d |
| `instruction_reference_conflict` | A3b, A6k |
| `journal_lock_active` | A6d, A6l |
| `kind_unknown` | A0i |
| `liability_unknown` | A4m |
| `period_invalid` | A1f |
| `period_locked` | A8a |
| `plan_cover_changed` | A6l |
| `plan_not_active` | A6n |
| `plan_schedule_unbalanced` | A6l |
| `plan_unknown` | A6n |
| `refund_already_returned` | A6i |
| `refund_amount_mismatch` | A6g, A6h |
| `refund_hold_active` | A6b, A6g |
| `reservation_unknown` | A6d, A6g, A6h |
| `reversal_already_applied` | A1j |
| `reversal_target_not_posted` | A1j |
| `source_not_authorised` | A0i |
| `tax_type_unknown` | A1f |

**Used only by provisional Release 4 items.**

| Status | Reason | Field | Items |
| --- | --- | --- | --- |
| 403 | `agent_not_registered` |  | R4-3b |
| 404 | `not_found` |  | R4-Cb |
| 409 | `arrears_below_plan_floor` |  | R4-2c |
| 409 | `batch_already_loaded` |  | R4-3b |
| 409 | `claim_already_paid` |  | R4-3d |
| 409 | `departure_outside_window` |  | R4-3c |
| 409 | `down_payment_not_cleared` |  | R4-2e |
| 409 | `inspection_pending` |  | R4-3c, R4-3d |
| 409 | `local_payout_not_allowed` |  | R4-3c |
| 409 | `payment_not_cleared` |  | R4-Ce |
| 409 | `payment_reference_conflict` |  | R4-Cc |
| 409 | `payout_account_unverified` |  | R4-1a, R4-1d |
| 409 | `payout_already_settled` |  | R4-1e |
| 409 | `plan_already_active` |  | R4-2c, R4-2d |
| 409 | `plan_not_active` |  | R4-2h |
| 409 | `receipt_not_ready` |  | R4-Cd |
| 409 | `refund_hold_active` |  | R4-1b |
| 409 | `returns_outstanding` |  | R4-2c |
| 409 | `spend_below_minimum` |  | R4-3c |
| 422 | `amount_above_refundable` | `/amount` | R4-1a |
| 422 | `amount_invalid` | `/amount` | R4-Cc |
| 422 | `below_refund_floor` | `/amount` | R4-1a |
| 422 | `down_payment_too_small` | `/down_payment` | R4-2c |
| 422 | `method_not_allowed` | `/method` | R4-2c |
| 422 | `outcome_unknown` | `/outcome` | R4-1e |
| 422 | `passport_required` | `/passport_number` | R4-3a |
| 422 | `payment_reference_invalid` | `/payment_reference` | R4-Cb |
| 422 | `payout_mode_unknown` | `/payout_mode` | R4-3a |
| 422 | `seller_not_registered` | `/invoices/0/seller_registration` | R4-3a |
| 422 | `tax_type_not_refundable` | `/account` | R4-1a |
| 422 | `term_too_long` | `/instalments` | R4-2c |
| 422 | `value_day_in_future` | `/value_on` | R4-Cc |

### 5.4 The captain's API contract: what is adopted and what changes

The captain supplied an OpenAPI 3.1 contract for Release 3 (`civiclevy_r3_accounting_openapi_3_1.yaml`, 13 operations under `/v1/tac` and `/v1/rac`). S1 applies: what each operation does is kept, and its shape follows `api/openapi.yaml`, which is the one contract the service publishes and tests for drift.

**Conventions**

| In the contract | In this plan | Why |
| --- | --- | --- |
| A standalone document served under `/accounting`, paths `/v1/tac/...` and `/v1/rac/...` | Paths added to `api/openapi.yaml` under `/api/v1`, named by noun | One service, one contract, one drift test (ADR 0001). The existing 285 paths carry no module prefix |
| `Idempotency-Key` required on every write, a UUID | The existing optional `Idempotency-Key` header is accepted on every ledger write, with the existing reasons `idempotency_key_conflict` and `idempotency_in_progress` (`api/openapi.yaml:36-43`). Money is made safe by the business identity whether or not the header is sent | A retry that forgets the header must still not post twice (ADR 0004 `:23`) |
| Problem `type` as one of eight URNs, with `trace_id` | The existing problem: `type`, `title`, `status`, `detail`, `instance` as the request id, and `errors` with `pointer`, `reason` and `detail` (`api/openapi.yaml:54-62`, `:12165-12184`). The eight URNs become the reasons below | Clients already read reasons and JSON pointers. A field-named 422 needs the pointer (S4) |
| `DecimalAmount` with exactly two decimals | A decimal string at the pack scale | Adopted: money is never a float. Changed: the scale is the pack's (`republic-of-example.json:198`), as in the existing balance answer (`api/openapi.yaml:15278`) |
| UUID ids in paths and bodies | Text references: `account_reference`, `journal_reference`, `request_reference`, voucher number | The existing API and the handoff use references |
| Upper-case states and decisions (`APPROVE`, `SEND_BACK`, `REJECT`) | Lower case: `approve`, `send_back`, `reject`, and the state names of section 3 | Existing style (`api/openapi.yaml:13226`). The PRD's codes for categories and voucher numbers keep their spelling |
| Action verbs in paths (`/approve`, `/terminate`, `/close`, `/import`) | Noun sub-resources: `/decision`, `/submission`, `/closes`, and the posted resource itself | Filing's style (`/api/v1/filing-requests/{request}/decision`, `api/openapi.yaml:1561`) |
| OIDC bearer and officer SSH certificate schemes | The service's existing authentication middleware and `x-access-policy` on every operation | Identity providers are not this backlog's to change. Every operation states roles, ownership and office scope as the existing contract does |
| Writes answer 200 or 201 with the result | The same, plus the resource's integer `revision` on every stateful resource, sent back on the next write | Existing optimistic concurrency (`api/openapi.yaml:44-48`) |

**The eight problem types**

| Contract URN | Status and reason here | Item |
| --- | --- | --- |
| `journal-lock-active` | 409 `journal_lock_active` | A5d |
| `maker-checker-violation` | 403 `maker_is_approver` | A5c |
| `unbalanced-posting` | 422 `journal_unbalanced` at `/lines` | A5g, A7b |
| `extension-limit-exceeded` | 409 `extension_limit_reached` | A5m |
| `below-de-minimis-floor` | 422 `below_refund_floor` at `/amount`, 409 `arrears_below_plan_floor` | R4-1a, R4-2c |
| `fiscal-period-locked` | Refusal `period_locked` | A8a |
| `duplicate-idempotency-key` | 409 `idempotency_key_conflict`, and `business_reference_conflict` for a money instruction | A1e |
| `resource-not-found` | 404 `not_found` | Every read |

**Operation by operation**

| # | Contract operation | Here | Change | Item |
| --- | --- | --- | --- | --- |
| 1 | `POST /v1/tac/ledger/postings`, a batch of lines from any module | No route. Filing's handoff arrives as an event. Payments and Audit evidence arrives as events, and through `POST /api/v1/simulated-payments/messages` and `POST /api/v1/simulated-audit/messages` while those senders are simulated | ADR 0004 `:21` allows one source and one handler per movement kind. A route that accepts arbitrary lines would let any caller write any balance | A1f, A3a, A4m |
| 2 | `GET /v1/tac/accounts/{tin}/balance` | `GET /api/v1/taxpayers/{taxpayer_reference}/account-balance` and `GET /api/v1/taxpayer-accounts/{account}` | Kept: consolidated balance, collectable arrears, refundable net credit, the open journal lock and the as-of instant. Added: reserved credit, the account revision, and an explicit `incomplete` or `unavailable` instead of a zero | A1q, A5d, A6a |
| 3 | `POST /v1/tac/reconcile/auto` with `dry_run` | `POST /api/v1/credit-sweeps`, `GET /api/v1/credit-sweeps/{run}` | Kept: one taxpayer or all, a preview that posts nothing, the count of generated lines left out. It runs as a claimed job and answers with the run | A3h |
| 4 | `POST /v1/tac/journals` with a category and lines | One create route per journal kind (reallocation, adjustment, reversal, penalty, waiver, write-off), then `/submission` | A typed body per kind lets each field be validated by name. The voucher number is issued at submission, so a draft that is never submitted uses no number | A5a, A5b, A5f to A5l |
| 5 | `POST /v1/tac/journals/{journal_id}/approve` with a decision | `POST /api/v1/accounting-requests/{request}/decision` | Kept: approve, send back, reject and a reason. The set-off child of a refund is reported in `refund_ready`, because the refund decision itself is Release 4's | A5c, A6f, A6g |
| 6 | `POST /v1/tac/trs/claims/bulk` | Release 4 | Tourist claim capture is a Payments workflow (S8). The ledger posting it ends in is A6k | R4-3b |
| 7 | `POST /v1/tac/payment-plans` | Release 4 | Plan simulation and approval are Payments workflows (S8) | R4-2c, R4-2d |
| 8 | `POST /v1/tac/payment-plans/{plan_id}/terminate` | Release 4 decides. Release 3 posts the reversal and the one accelerated debit | S8 | R4-2h, A6n |
| 9 | `POST /v1/tac/extensions` | `POST /api/v1/liabilities/{liability}/payment-extensions` | Kept: at most two, the sequence, the reason. The liability in the path replaces the account and period in the body | A5m |
| 10 | `POST /v1/tac/problem-cheques` | `POST /api/v1/receipts/{receipt}/problem-reports`, then `/verification` | Kept: the four classes and the mandatory source party. The reversal posts only after a second officer verifies | A5o, A5p, A5q |
| 11 | `POST /v1/rac/vouchers` | `POST /api/v1/ledger-vouchers` | Kept: transfer, receipt and payment, debits above credits, private drafts. The fiscal year and month are set from the recording day and are not sent (D7) | A7b |
| 12 | `POST /v1/rac/bank-reconciliations/import` with entries as JSON | `POST /api/v1/bank-statements` with the file | The file is the evidence: its digest, sequence number and balances are what make a duplicate or a gap detectable (ACC-053) | A7g to A7i |
| 13 | `POST /v1/rac/fiscal-years/{fy}/close` with a stage | `POST /api/v1/fiscal-years/{year}/closes` | Kept: the four stages in order (pre-close trial balance, adjusted trial balance, closing entries, lock), one approval before the lock | A8g, A8h |

Operations the contract does not list and the PRD requires (statements, suspense, ledger inquiry, cash journals, budgets, reports, chain verification) are in section 5.2.

## 6. Pack additions

All JSON, in the reference pack `republic-of-example.json`, section `accounting` unless stated. Every value is illustrative. Formula kinds, sort tiers and day counts are names implemented in Go.

| Section | Content | Item |
| --- | --- | --- |
| `accounting.chart` | Accounts with `code`, `parent`, `level`, `class`, `gfsCode`, `taxpayerLevel`, `component`, `manualAllowed`. Up to nine levels. Posting to leaves only | A0g |
| `accounting.postingRules` | For each kind, and optionally tax type, component and bank account: the debit and credit account. Exactly one rule must match | A0g |
| `accounting.bankAccounts` | `code`, chart account, `purpose` (collection, refund, cash_on_hand), statement format | A0g, A7e |
| `roles`, `permissions`, `mandates.actions` | Roles `accounting_officer`, `accounting_supervisor`, `chief_accountant`, `treasury_officer`. Mandate action `read_account` | A0h |
| `rounding` | A second allowed value, `half_even` | A0j |
| `accounting.allocation` | `tiers` (an ordered list from `liability_type`, `tax_type`, `due_date`, `period`), `componentOrder`, `earmarking`, `sweep.crossTax`, `sweep.excludeGenerated` | A3d |
| `accounting.suspense` | `alertAfterDays` | A3i |
| `accounting.penalties` | Per penalty kind: formula kind (`fixed`, `percent_of_tax`, `percent_per_month_unpaid`, `per_day_late`), rates as a dated table, caps, first-time relief by lookback count | A4c |
| `accounting.interest` | `dayCount` (`act_365`, `act_360`, `thirty_360`), `compounding` (`simple`, `monthly`), `graceDays`, `graceRunsFrom`, `capRatio`, `rates` as a dated table, `cadence` | A4h |
| `accounting.holds` | Per hold kind: what it stops (interest, penalty, collection) | A4k |
| `accounting.approvals` | Per request kind: chain, bands by amount, levels | A5c |
| `accounting.vouchers` | Fiscal year start month, the two-letter type per request kind | A5b |
| `accounting.locks` | `oneOpenJournalPerTaxpayer`, the kinds it covers | A5d |
| `accounting.writeOffs` | Tiers W1 to W4: `extinguishes`, approval chain, statute bar years | A5k |
| `accounting.extensions` | `maxPerLiability` 2, the multiplier for each, whether interest keeps running | A5m, A5n |
| `accounting.problemPayments` | Dishonour penalty as a dated table of bands | A5q |
| `accounting.setOff` | `mandatoryBeforeRefund`, order of accounts, what a hold excludes | A6e |
| `accounting.fx` | Dated rates per foreign currency, tolerance | A7n |
| `accounting.bankReconciliation` | Date tolerance, amount tolerance, frequency | A7j, A7l |
| `accounting.impairment` | Allowance percentage by age band | A8i |
| `accounting.statements` | Delivery channels, statement credential type | A8p, A8q |
| `accounting.refunds` | Refund interest rate as a dated table, `ageLimitDays` | A6j |
| `accounting.arrears` | Escalation ages | A8s |
| `accounting.reports` | Age bands for the arrears and refund age reports | A8r, A6p |
| `payments.refunds`, `payments.plans`, `payments.touristRefunds` | Release 4, provisional | Section 10 |

## 7. Background jobs

Each claims its work through `internal/jobs`, freezes its cutoff, pages by a stable key, commits each item with its effects and progress, and can be stopped and resumed (ADR 0005). Each runs on the worker pool, never on a request, and each run is a `job_run` row (A0m).

| Job | Scope and window | Does | Item |
| --- | --- | --- | --- |
| Charges | Nightly. Every liability with open principal past its due date | Brings interest and time-based penalties up to date by the remainder rule | A4i |
| Recalculation | Continuous. The `recalculation` queue | Restates charges for a liability after a backdated change | A4j |
| Credit sweep | Nightly, and on request. Every account with unspent, unreserved credit and an open liability | Clears credit against debt in the pack order | A3h |
| Suspense ageing | Daily | Raises an alert for items older than the pack age | A3i |
| Hold expiry | Daily | Lifts holds whose end day has passed | A4k |
| Period totals | Continuous | Extends totals by chart account, period and tax type | A7c |
| Account snapshots | Daily and at month end | Builds a snapshot per account at a recording cutoff | A8d |
| Projection reconciliation | Daily | Rebuilds projections from lines and records differences | A8c |
| Four-stream reconciliation | Weekly | Compares assessments, receipts and refunds, cash lines and bank statements | A7m |
| Impairment | At month end | Posts the change in the allowance | A8i |
| Arrears escalation | Daily | Publishes `arrears_escalated` once per account and age band | A8s |
| Report snapshots | Daily | Builds arrears and refund age reports | A8r, A6p |
| Period opening | At the start of each month | Opens the new accounting period | A8a |
| Chain verification | Daily for changed accounts, monthly for all | Recomputes account chains and period seals and records a failure as a difference | A8f |
| Import | Once per deployment, resumable | Replays the simulation's acknowledged handoffs into the real journal | A2c |
| Registration view fill | Once per deployment, resumable | Pages the registry's snapshot into `registration_view` after subscribing to its events | A0l |

## 8. Cutover from the simulated Accounting receiver

Filing was built against a simulated Accounting receiver. This section says what exists, what the cutover must keep, and the order a deployment follows. The items are epic A2, with A1w and A1x as its gates.

### 8.1 What is there today

| Thing | Where | Fact the cutover depends on |
| --- | --- | --- |
| The simulated journal | `internal/simulated/accounting/migrations/00002_accounting_journal.sql:5-22` | One row per handoff entry, amount as text, kind `post` or `reverse`, unique `(source, kind, business_reference)` (`:17`), reversed at most once (`:25-27`), append-only by trigger and by privilege (`:52-58`, `:74`) |
| Acknowledgements | Same file, `:32-41` | One row per handoff with a unique `journal_reference` drawn from `journal_reference_seq` |
| The receiver | `internal/simulated/accounting/receiver.go`, wired at `internal/wiring/delivery.go:112`, `:201-219` | Subscribed to Filing's `liability_handoff_requested`. Refusals can be scripted from a fixture directory |
| The store | `internal/wiring/accounting.go:14-24`, opened at `cmd/civiclevy/main.go:251` | Runs the simulation's three migrations in schema `accounting` under role `civiclevy_accounting_runtime` |
| The registry's balance | `internal/registration/balance.go:61-72` | Answered from pushed snapshots by a local adapter. The simulation never answers it |
| The registry's refund task | `internal/wiring/delivery.go:153-158` | Routed to destination `accounting` on the local task router. Not part of this cutover (R4-1h) |

The simulation holds handoffs only. It holds no payment, no charge and no officer journal, so there is no money balance to migrate.

### 8.2 The fact the cutover turns on

Filing treats a repeated acknowledgement whose journal reference differs from the first as a conflict (`internal/filing/handoff_acknowledgement.go:178-180`). A handoff the simulation acknowledged must therefore keep its journal reference for ever. The import gives each replayed handoff the reference the simulation issued, and the real journal draws new references from the same sequence, past the highest one imported (A2c, A2d).

### 8.3 Two switches

| Switch | Values | Default | What it moves | Item |
| --- | --- | --- | --- | --- |
| `CIVICLEVY_ACCOUNTING_MODE` | `simulated`, `real` | `simulated` until A2g, then `real` | Who answers Filing's handoffs | A2b, A2g |
| `CIVICLEVY_BALANCE_SOURCE` | retired | The ledger answers, always | Who answers the registry's balance question. The switch is made and the setting is gone (D37) | A1r, A2f |

They are separate because the ledger knows what is assessed from the first increment, and knows what is paid only where payment evidence reaches it (S11). A deployment-level mode has a precedent in Filing (`internal/wiring/filing_ports.go:29`).

### 8.4 The order a deployment follows

No step is a flag day, and Filing's contract is the same at every step.

1. Deploy the first increment with the mode still `simulated`. The real tables exist and are empty. Nothing changes for Filing.
2. Run the import (A2c) while the simulation still answers. Run it again as often as needed to catch up. Read its report (A2d).
3. Restart with `CIVICLEVY_ACCOUNTING_MODE=real`. The receiver holds deliveries until a last import pass and its check finish (A2e), then answers. A handoff in flight is retried by the dispatcher and answered once. A handoff the simulation refused is answered when a supervisor retries it.
4. Going back to `simulated` is refused once the real journal holds a handoff the simulation never saw (A2b, rehearsed by A2h). Before that point it is safe.
5. Deploy A2g. It makes `real` the default, revokes insert on the simulation's two tables and fails cleanly if step 2 was skipped. The tables stay, read-only.
6. Made: the registry's gates read the journal in every deployment. The comparison of A2f that was to gate this step could not run, because nothing pushed a snapshot, and the switch, the pushed snapshot route and its table are retired (D37).

### 8.5 What is kept and what is refused

| Kept | Why |
| --- | --- |
| `accounting.journal` and `accounting.handoff_acknowledgement`, read-only | The only record of what the simulation acknowledged. ADR 0004 forbids deletes in storage (D40) |
| `accounting.journal_reference_seq` | The real journal continues it, so a reference is never issued twice |
| The outbox and delivery tables | Used as they are (A0f) |
| `internal/simulated/accounting` as a test double | Filing's tests script refusals through it. The real ledger cannot be told to refuse on demand |
| The twin test | It keeps the two receivers answering alike for as long as the double exists (A2a) |

| Refused | How |
| --- | --- |
| `simulated` in a production build | The service does not start (A2g) |
| A start in `simulated` after the real journal has moved on | `accounting_mode_regression` (A2b) |
| Answering a handoff before the import's check has passed | Delivery fails without a refusal and is retried (A2e) |
| An import whose two sides differ | `import_mismatch`, and the receiver stays closed (A2d) |
| Accepting any posting before the ADR 0004 proof passes | A2b depends on A1w |

### 8.6 Three things to reproduce first

One planning pass read these in the code and did not run them. A1x reproduces each through Filing's API before A2g makes the real receiver the default.

| Reading | Where | What to find out |
| --- | --- | --- |
| A refused replacement is retried with the same business references | `internal/filing/handoff_supersede.go:80-88` | That the retry is one instruction and posts once |
| A restored refund return may lose its verification flag | `internal/filing/handoff.go:259` | Whether the restored handoff carries `refund_verify_hold` |
| A second refusal for the same reason has the first one's identity | `internal/simulated/accounting/receiver.go:211-221` | Whether Filing sees the second refusal, and what the real receiver must do instead |

## 9. Backlog: Release 3

Each item is one pull request of 30 to 45 minutes. Coverage is at least 85% per package and 90% for a new package. Migrations are append-only. Examples use the Republic of Example pack. CI stays inside 10 minutes in one job, with no shard and no skipped check. An item that adds a path updates `api/openapi.yaml`, and an item that adds a message updates `api/asyncapi-accounting.yaml`, in the same pull request.

Reading an item: the heading gives its id, title, the requirement ids it implements and the items it depends on. **Builds on (merged)** names registry or Filing work that is already merged and that the item relies on. **Reasons** are the refusals a caller can receive, with the field for a validation error. Every line under **Done when** becomes at least one automated test. **Proves** names the journeys of section 11 the item helps prove. Each pull request states the seconds it adds to CI against the budget of A0b.

### Epic A0 · Groundwork

No accounting behaviour yet. The three CI items (A0b to A0d) come first, so the time is recovered and measured before the ledger adds its tests. A0j does not block the first increment.

### A0a · Adopt the PRD and record the Accounting model as ADR 0007 | ACC-001 to ACC-058 | Depends on nothing

Keep the private PRD outside this repository. Adopt it by title and version only in a cover note saying that version 1.0 is context, that the two versions number requirements differently, that the cohort matrix is illustrative and not legally verified, that the bibliography was not checked and that this roadmap's precedence rules apply. Commit this file as `specs/roadmap-ledger-v1.md`. Write `docs/adr/0007-accounting-model.md`: one journal with two views (D2), the movement kind register, credit first (D16), charges as remainders (D18), posting rights during suspension (D10), closed-period policy (D7), the per-account lock and chain (D11), the two-switch cutover (D37), and what was adopted and what was changed from the captain's schema and API contract (sections 2.3 and 5.4). Commit the journey list as `specs/journeys-ledger-v1.md`. Outside scope is any code.

- **Done when:**
  - Given ADR 0007, when read beside ADR 0001 to 0006, then no statement contradicts them and the two points ADR 0004 left to the Accounting specification each have a rule and a reason.
  - Given the cover note and this roadmap, when searched for a real country or institution name, then none is found outside the PRD's own labelled matrix.
  - Given section 3 of this roadmap, when compared with the ADR, then every state name matches.
- **Proves:** none. Documents only.

### A0b · CI time: record every step and write down the budget | Groundwork | Depends on nothing

CI is one job with a 10 minute limit (`.github/workflows/ci.yml:19`) and three of the last eleven runs on main were cancelled at that limit. Before the ledger adds tests, make the time visible. Add a last step that writes the wall seconds of each step (build, lint, tests, coverage, Sonar) and the ten slowest packages to the job summary and to an uploaded `ci-times.json`. Write `docs/ci-budget.md` with the measured baseline, the target for the test step before any ledger test (230 seconds), the ceiling Release 3 may add (45 seconds: 5 for pure and guard tests, 8 for handler and event tests, 15 for database and job tests, 17 for journeys) and the trip wires: a median of 480 seconds over the last ten successful runs on main, or any run of 540 seconds, starts recovery work before the next ledger item merges; 570 seconds or a timeout is investigated at once. Outside scope is making anything faster (A0c, A0d).

- **Builds on (merged):** the CI workflow (`.github/workflows/ci.yml:19`, `:94`, `:134-140`).
- **Done when:**
  - Given a CI run, when it ends, then the job summary lists each step's seconds and the ten slowest packages, and `ci-times.json` is uploaded.
  - Given the workflow file, when compared with the one before, then it is still one job with a 10 minute limit, with no shard and no check removed or skipped.
  - Given `docs/ci-budget.md`, when read, then it names the commit, the total, the test step and the Sonar step of the baseline run, and the trip wires above.
- **Proves:** none. Groundwork.

### A0c · CI time: one sealed test database template for every module | Groundwork | Depends on A0b

The test database template is named after the registry's migration digest only (`internal/store/storetest/storetest.go:369-376`). Filing's 50 migrations and Accounting's are applied again by each test that needs them. Name the template after the digests of every module's migration set, apply all of them once when the template is built, and seal it so a test can only clone it. Keep one test per module that migrates from an empty database, so a broken migration is still caught. Outside scope are the end to end harness (A0d) and any change to `-parallel`, sharding or skipping.

- **Builds on (merged):** `internal/store/storetest` (`storetest.go:254-259`, `:369-376`, `:404-430`).
- **Done when:**
  - Given two test packages starting together, when both need a database, then the template is built once and both clone it.
  - Given a new migration in any module, when tests run, then the template name changes and a new template is built.
  - Given a module's clean migration test, when a migration fails from empty, then that test fails and names the file.
  - Given a test that writes to the template itself, when it runs, then the database refuses.
- **Proves:** none. Groundwork.

### A0d · CI time: end to end tests clone the sealed template | Groundwork | Depends on A0c

Change the end to end harness (`test/e2e/harness_test.go`) and the Filing and simulated Accounting test helpers so each application under test clones the sealed template and applies no migration of its own. Record the test step's seconds before and after in `docs/ci-budget.md`, read from `ci-times.json` (A0b). The target is a test step at or under 230 seconds on the merge commit. If the target is missed, the document names the next largest cost and the item that will take it on. Outside scope is any test's content.

- **Builds on (merged):** the end to end harness and Filing's test helpers.
- **Done when:**
  - Given an end to end test, when it starts an application, then no goose migration runs and the schema versions equal the template's.
  - Given the CI run on the merge commit, when `ci-times.json` is read, then the test step's seconds are written in `docs/ci-budget.md` beside the baseline.
  - Given the full test suite, when its results are compared with the run before, then the same tests ran and passed.
- **Proves:** none. Groundwork.

### A0e · Module skeleton and schema takeover | Groundwork | Depends on A0a

Create `internal/accounting` with its store type and an empty service. Move the three simulated migrations unchanged to `internal/accounting/migrations` so goose versions 1 to 3 keep their numbers, and point `OpenAccountingStore` and the simulated receiver at that set. Give the runtime role the same narrow access to `core` that Filing's role has. Add the boundary test of section 1.1, and add `./internal/accounting/...` to the coverage gate's package list (`.github/workflows/ci.yml:103`). Outside scope is any new table.

- **Builds on (merged):** the simulation's schema, role and three migrations (`internal/simulated/accounting/migrations`), and the store wiring (`internal/wiring/accounting.go:14-24`).
- **Data:** schema `accounting` and its version table, unchanged.
- **Done when:**
  - Given a database migrated before this change, when the service starts, then no migration reruns and the version table still reads 3.
  - Given a file in `internal/accounting` that imports `internal/filing`, when CI runs, then the boundary test fails and names the import.
  - Given the runtime role, when it selects from a registry or Filing table, then the database refuses.
- **Proves:** none. Groundwork.

### A0f · Accounting event catalogue | ACC-005 | Depends on A0e

Create `api/asyncapi-accounting.yaml` with source `urn:civiclevy:accounting`, the two messages Accounting already publishes and the handoff as a consumed message. Add Accounting's own payload types and builders for the acknowledgement and refusal in `internal/accounting`. Add shared JSON fixtures and a drift test that builds each published message with the real builder and parses each consumed one with the real parser, on Filing's side and on Accounting's. Outside scope is any new message.

- **Builds on (merged):** the simulation's outbox and delivery tables (migration 3) and Filing's catalogue (`api/asyncapi-filing.yaml`).
- **Events:** `liability_handoff_acknowledged` v1 and `liability_handoff_refused` v1 documented as published. `liability_handoff_requested` v1 documented as consumed.
- **Done when:**
  - Given the fixtures, when Filing's parser reads an acknowledgement built by Accounting's builder, then every field matches.
  - Given a field removed from a builder, when CI runs, then the drift test fails.
  - Given the catalogue, when the sources test runs, then `urn:civiclevy:accounting` has exactly one owner file.
- **Proves:** none. Groundwork.

### A0g · Pack: chart of accounts and posting rules | ACC-006, ACC-048, ACC-049 | Depends on A0e

Add `accounting.chart`, `accounting.postingRules` and `accounting.bankAccounts` to the pack model with a loader and validation. The chart is a tree of up to nine levels with a class and an illustrative statistics code on each account. A rule maps a movement kind, and optionally a tax type, component and bank account, to a debit and a credit account. Validation fails the pack unless every account has a known parent, only leaves appear in rules, and for every kind in the register and every tax type exactly one rule is the most specific match. Outside scope is any table.

- **Builds on (merged):** the pack loader and validation (`internal/countrypack`).
- **Data:** pack sections only. The reference pack gets a small illustrative chart.
- **Done when:**
  - Given a rule that names a non-leaf account, when the pack loads, then it fails and names the rule and the account.
  - Given two rules equally specific for one kind and tax type, when the pack loads, then it fails as ambiguous.
  - Given the reference pack, when every kind in the register is resolved for every tax type, then each returns exactly one debit and one credit account.
- **Proves:** JL31.

### A0h · Pack: roles, permissions and the mandate action | ACC-024, ACC-047 | Depends on A0e

Add roles `accounting_officer`, `accounting_supervisor`, `chief_accountant` and `treasury_officer` and their permissions to the reference pack, and the mandate action `read_account` so an agent can read a client's account. Add the scope helpers Accounting's handlers will use: a taxpayer reads their own accounts, an agent reads a client's with the mandate, an officer reads within office scope and is audited. Outside scope is any handler.

- **Reasons:** 403 `mandate_action_missing`; 403 `role_missing`.
- **Done when:**
  - Given an agent whose mandate lacks `read_account`, when the scope helper is asked, then it refuses with `mandate_action_missing`.
  - Given a taxpayer and another taxpayer's account, when the scope helper is asked, then the answer is not found.
- **Proves:** none. Pack and helpers.

### A0i · Movement kind register with reversal pairs | ACC-005, ACC-025, ACC-049 | Depends on A0e

Add the register of section 4.3 as code: each kind names its one source, its handler and the kind that reverses it. Registering a second handler for a kind, or a kind with no posting rule in the pack, fails at startup. An instruction whose source is not the kind's source is refused before any handler runs. Outside scope is any handler.

- **Reasons:** refusal `kind_unknown`; refusal `source_not_authorised`.
- **Done when:**
  - Given two handlers registered for `assessment`, when the service starts, then it fails and names the kind.
  - Given an `assessment` instruction from source `urn:civiclevy:payments`, when it arrives, then it is refused with `source_not_authorised` and nothing posts.
  - Given the register, when each kind's reversal is looked up, then every reversible kind has exactly one and no reversal has a reversal.
- **Proves:** none. Groundwork.

### A0j · Half-even rounding in the money type | ACC-003, ACC-019 | Depends on nothing

Add `half_even` beside `half_up` in `domain.Money` and in the pack's allowed `rounding` values. The reference pack stays `half_up`. Outside scope is any change to how existing callers round.

- **Builds on (merged):** the money type (`internal/domain/money.go:11-12`, `:107-109`).
- **Done when:**
  - Given 2.5 minor units and `half_even`, when rounded, then the result is 2, and 3.5 gives 4.
  - Given every existing money test, when run, then none changes.
  - Given a pack with `rounding: "banker"`, when it loads, then it fails and names the allowed values.
- **Proves:** none. Shared core.

### A0k · Registration view from registry events | ACC-001, ACC-047 | Depends on A0e

Create `registration_view`: one row per registration and tax type with the taxpayer reference, the office, the registration's status, the tax type's status and the registry revision the row was built from. Consume the registry's registration, tax type and transfer events, the set Filing's own view consumes, deduplicated on event id. An event older than the row changes nothing. The view gives officer reads their office scope and gives an account its taxpayer reference. It never decides whether a posting is allowed (D10). Outside scope is the first fill (A0l).

- **Builds on (merged):** the registry's events (`internal/registration/model.go:57`) and Filing's view as the pattern (`internal/filing/view.go:77-78`).
- **Data:** `registration_view`, `inbox_event`.
- **Done when:**
  - Given a `type_registration_activated` event, when consumed twice, then one row exists.
  - Given an event that moves a registration to another office, when consumed, then the row shows the new office and the event's revision.
  - Given an event older than the row's revision, when consumed, then the row is unchanged.
- **Proves:** none. Groundwork.

### A0l · Fill the registration view from the registry snapshot | ACC-001 | Depends on A0k

Declare the `RegistrationSnapshot` port and implement it in wiring over the registry's snapshot query (`RegistrationSnapshotV1`). Add a resumable fill that subscribes first, then pages the snapshot, then applies the events it buffered (ADR 0002), so no change is lost between the two. An officer read on an account whose registration is not in the view yet is refused instead of guessing an office. The owner's own read is not affected.

- **Builds on (merged):** the registry's registration snapshot (`internal/registration/registration_snapshot.go:38`).
- **Reasons:** 403 `office_scope_unknown`.
- **Done when:**
  - Given 500 registrations in the registry and an empty view, when the fill runs, then 500 rows exist with the registry's revisions.
  - Given an event that arrives during the fill for a registration already paged, when the fill ends, then the row carries the event's change.
  - Given a fill stopped halfway, when restarted, then it continues and no row is duplicated.
  - Given an officer read on an account whose registration is missing from the view, when asked, then the answer is 403 with `office_scope_unknown`.
- **Proves:** none. Groundwork.

### A0m · Job runs: one table, one runner, one status read | ACC-008 | Depends on A0e

Create `job_run`: kind, as-of day, frozen cutoff, pack version, state, counts, checkpoint, start and finish instants. Wire the module's worker to `internal/jobs` for claims, leases and checkpoints. Add one read for a run and a list by kind. Every later job stores its run here. The run reads that job items name (`/credit-sweeps/{run}`, `/charge-runs/{run}`, `/reconciliation-runs/{run}`) are this read under the job's own noun. One run of a kind is active at a time. Outside scope is any job.

- **Builds on (merged):** `internal/jobs` (ADR 0003 point 4, ADR 0005).
- **Data:** `job_run`.
- **Moves:** job run, `claimed` to `running`, `running` to `finished` or `stopped`, `stopped` to `running`.
- **API:** `GET /api/v1/accounting-jobs/{run}`, `GET /api/v1/accounting-jobs`.
- **Reasons:** 409 `job_running`.
- **Done when:**
  - Given a test job of 10 items stopped after 4, when resumed, then items 5 to 10 run once each and the run ends `finished` with a count of 10.
  - Given a run of one kind in progress, when a second of that kind is started, then the answer is 409 with `job_running`.
  - Given a worker that dies holding a claim, when the lease expires, then another worker continues from the checkpoint.
  - Given a principal without an accounting role, when a run is read, then the answer is 403.
- **Proves:** JL30.

### A0n · Ledger test kit | Groundwork | Depends on A0d, A0e

Add `internal/accounting/acctest`: builders for a handoff, a cleared payment and an officer request against the Republic of Example pack, a fixed clock, and an independent fold. The fold takes a list of lines and recomputes every balance, the control totals and each account chain without calling the posting service or reading a projection. Journeys and database tests use it as their oracle. The loader that reads the journal tables into the fold is added with those tables (A1b). Database tests clone the sealed template. Outside scope is any behaviour.

- **Done when:**
  - Given a hand-written list of twelve lines, when the fold runs, then its balances equal the figures written beside the list.
  - Given the fold's source, when its imports are listed, then it imports nothing from the posting service.
  - Given a test that asks the kit for a database, when traced, then set-up is a clone and the kit applies no migration.
- **Proves:** none. Groundwork.

### Epic A1 · Walking skeleton: a filed return becomes a balance

The real journal behind Filing's handoff, readable by a taxpayer, an officer and the registry. It runs in tests and beside the simulation until epic A2 switches it on. A1w is the proof ADR 0004 asks for before any posting is accepted.

### A1a · Accounts and chart tables | ACC-001, ACC-048 | Depends on A0e, A0g

Create `ledger_account` and `taxpayer_account`. At startup, load the pack chart into `ledger_account`: insert new codes, and refuse to start if a code that has lines changes class, side or level. Add the function that finds or opens an account for a registration, tax type and currency. Outside scope is any posting.

- **Data:** `ledger_account`, `taxpayer_account` (migration 4).
- **Done when:**
  - Given the same registration and tax type opened twice at once, when both commit, then one account exists.
  - Given a pack that changes the class of an account, when the service starts, then it refuses and names the code.
  - Given a currency that is not the pack currency, when an account is opened, then it is refused.
- **Proves:** JL1.

### A1b · Journal tables and database guards | ACC-002, ACC-003, ACC-006 | Depends on A1a, A0n

Create `ledger_journal`, `ledger_entry` and `ledger_line` with invariants 1 to 6: the deferred balance trigger, positive amounts, one side, append-only triggers, the unique movement key, the reversed-once index, the taxpayer-level rule, and debits before credits. Grant the runtime role insert and select only. Add the loader that reads these tables into the test kit's fold (A0n). Outside scope is any service code.

- **Data:** `ledger_journal`, `ledger_entry`, `ledger_line`.
- **Done when:**
  - Given an entry whose debits and credits differ by one minor unit, when the transaction commits, then the database refuses it.
  - Given a posted line, when updated or deleted by any role, then the database refuses it.
  - Given a line on a taxpayer-level account with no taxpayer account, when inserted, then the database refuses it.
  - Given two entries with the same source, kind and business reference, when both commit, then one is refused.
- **Proves:** JL2, JL32.

### A1c · Account hash chain | ACC-002 | Depends on A1b

Create `account_chain`. Each journal that touches an account adds one link: the hash of the previous link and the canonical content of the journal's lines on that account. Journals that touch no taxpayer use one named chain. Add the canonical encoding as a pure function. Outside scope is verification (A8f).

- **Data:** `account_chain`.
- **Done when:**
  - Given three journals on one account, when their links are read, then each `previous_sha256` equals the link before it and the first is the fixed start value.
  - Given the same journal content encoded twice, when hashed, then the hashes are equal.
- **Proves:** JL30.

### A1d · Posting service: one balanced journal | ACC-003, ACC-004, ACC-049 | Depends on A1c, A0i

Add the one write path. It takes a set of entries from a registered handler, locks each taxpayer account in reference order, draws a journal reference from the existing sequence, sets the posting period from the injected clock in the pack zone, resolves chart accounts through the posting rules, writes entries, lines, chain links, history and audit, and bumps each account's revision, all in the caller's transaction. If any line has no rule, or a step fails, nothing is written: the taxpayer view and the chart view are the same rows, so there is never one without the other. Outside scope are handlers and the replay rule (A1e).

- **Data:** uses A1a to A1c.
- **Done when:**
  - Given two postings on one account at once, when both commit, then the account's revisions are consecutive and the chain has no fork.
  - Given a clock at 23:30 UTC on the last day of a month and a pack zone two hours ahead, when a journal posts, then its posting period is the next month.
  - Given a rule set injected in a test that lacks a rule for the entry's kind, when posted, then the call fails and no journal, line, chain link, history row or event exists.
  - Given a failure injected after the lines are written and before the chain link, when the transaction ends, then nothing of the journal remains and the next posting takes the next revision.
- **Proves:** JL32, JL31.

### A1e · Posting identity: replay and conflict | ACC-005 | Depends on A1d

Enforce ADR 0004's identity in the posting service. An entry is known by its source, kind and business reference, whatever delivery carried it. An identical entry already posted returns the original journal and writes nothing. The same key with different content is a conflict and nothing posts. The content digest covers every field that changes money, a date or the target. Two first postings of one key that race end as one journal. Outside scope is any handler.

- **Reasons:** refusal `business_reference_conflict`.
- **Done when:**
  - Given the same entries posted twice, when the second commits, then one journal exists and both calls return its reference and recording instant.
  - Given the same business reference with a different amount, when posted, then the call fails with `business_reference_conflict` and no row is written.
  - Given the same entry posted on two connections at once, when both finish, then one journal exists and both callers hold its reference.
  - Given the same content under a new delivery id, when posted, then it is a replay and not a new entry.
- **Proves:** JL3, JL27.

### A1f · Handoff intake and validation | ACC-005 | Depends on A0f, A1e

Create `instruction` and `instruction_refusal`. Parse `liability_handoff_requested` v1 with Accounting's own types and validate it: scale, currency, period, tax type, and every reverse naming a business reference. Record an applied instruction with a digest of its content. An identical retry is recognised from the digest. Outside scope is posting.

- **Builds on (merged):** Filing's `liability_handoff_requested` v1 (`internal/filing/handoff_contract.go:72-92`).
- **Data:** `instruction`, `instruction_refusal`.
- **Reasons:** refusal `handoff_reference_conflict`; refusal `currency_not_ledger_currency`; refusal `amount_scale_invalid`; refusal `tax_type_unknown`; refusal `period_invalid`.
- **Done when:**
  - Given a handoff with an amount of three decimals in a two-decimal pack, when validated, then the result is `amount_scale_invalid`.
  - Given a handoff reference already applied with other content, when validated, then the result is `handoff_reference_conflict`.
  - Given a payload with an unknown schema version, when received, then it goes to the dead letters as `unknown-version` and no refusal is published.
- **Proves:** JL3.

### A1g · Assessed liability posting | ACC-005, ACC-006, FIL-040 | Depends on A1f

Add the `assessment` handler for a positive or zero amount. Create `liability`, `liability_due_date`, `liability_balance` and `assessment`. Find or create the liability for the registration, tax type, return type and period. A positive amount debits the tax receivable and credits tax revenue, effective on the handoff's due date. A zero amount is recorded with no lines. Store the lateness facts with the assessment. Outside scope are negative amounts and reversals.

- **Data:** `liability`, `liability_due_date`, `liability_balance`, `assessment`.
- **Moves:** liability settlement, none to `open` or `void`.
- **Done when:**
  - Given a first handoff of 1,000.00 for a period due on the 25th, when applied, then the liability is `open`, its tax component shows 1,000.00 and the entry's effective day is the 25th.
  - Given a handoff of 0.00, when applied, then an entry exists with no lines, the liability is `void` and the account's net is unchanged.
  - Given the projection after any posting, when compared with the sum of lines, then they are equal.
- **Proves:** JL2.

### A1h · Credit assessment posting | ACC-005, ACC-020, FIL-040 | Depends on A1g

Handle a negative amount: debit tax revenue and credit the taxpayer credit account, and create a `credit` of origin `assessment` for the period. Create `credit` and `credit_balance`. Outside scope is spending the credit.

- **Data:** `credit`, `credit_balance`.
- **Done when:**
  - Given a handoff of -500.00, when applied, then a credit of 500.00 exists for that period, the account's credit side is 500.00 and no liability amount is open.
  - Given that credit, when its projection is compared with its lines, then they are equal.
- **Proves:** JL2, JL16.

### A1i · Acknowledge and refuse | ACC-005, FIL-040 | Depends on A1g, A0f

Add Accounting's receiver for the handoff. In one transaction it applies the instruction and writes `liability_handoff_acknowledged` to the outbox with the applied business references and the journal reference, or writes `liability_handoff_refused` with the reason and posts nothing. An identical retry republishes the original acknowledgement with the same journal reference. The receiver is registered only when the accounting mode is `real`, which tests set. Outside scope is the mode switch for deployments (A2b).

- **Builds on (merged):** Filing's acknowledgement and refusal parsers (`internal/filing/handoff_contract.go:99-115`, `handoff_acknowledgement.go:178-180`).
- **Events:** `liability_handoff_acknowledged` v1, `liability_handoff_refused` v1.
- **Done when:**
  - Given a valid handoff delivered twice, when both are handled, then one journal exists and both acknowledgements carry the same journal reference.
  - Given a refused handoff, when Filing retries it unchanged after the cause is fixed, then it is applied, because a refusal is not stored as an outcome.
  - Given a failure after the journal is written and before commit, when the transaction rolls back, then no journal and no acknowledgement exist.
- **Proves:** JL2, JL3.

### A1j · Reversal and replacement | ACC-025, FIL-041, FIL-042 | Depends on A1h, A1i

Handle `reverse` entries as kind `assessment_reversal`: lines opposite to the named post, linked to it, once. A handoff that reverses one version and posts another applies both in one journal, so the liability is never seen with neither or both. This covers Filing's causes `supersede`, `cancel`, `restore` and `deemed_replacement`. Outside scope is what happens to money already allocated (A3g).

- **Builds on (merged):** Filing's supersede, cancel and restore handoffs (FIL-041, FIL-042).
- **Moves:** liability settlement to `void`, and `void` to `open`.
- **Reasons:** refusal `reversal_target_not_posted`; refusal `reversal_already_applied`.
- **Done when:**
  - Given version 1 at 50,000.00, when a handoff reverses it and posts version 2 at 45,000.00, then one journal holds both, the open tax is 45,000.00 and version 1's entry is marked reversed once.
  - Given a cancelled return, when a restore handoff arrives, then the liability returns to `open` with the restored amount.
  - Given a deemed assessment of 8,000.00, when the filed return replaces it at 3,000.00, then the open tax is 3,000.00.
  - Given a reverse that names a post already reversed, when applied, then it is refused with `reversal_already_applied`.
- **Proves:** JL4, JL5.

### A1k · Due date changes from Filing | ACC-004, ACC-034, FIL-002 | Depends on A1g

Consume `obligation_due_date_changed` v1. Find the liability for the obligation and append a `liability_due_date` row. If no liability exists yet, keep nothing: the first handoff carries the current due date. Outside scope is restating charges (A4j).

- **Builds on (merged):** Filing's `obligation_due_date_changed` (`internal/filing/due_date_recalc.go:22`).
- **Data:** rows in `liability_due_date`.
- **Done when:**
  - Given a liability due on the 25th, when a change to the 10th of the next month arrives, then the liability's current due date is the new one and the old row remains.
  - Given the same change delivered twice, when handled, then one row is added.
- **Proves:** JL12.

### A1l · Account, journal and running balance reads | ACC-047 | Depends on A1g, A0h, A0k

Add reads for a registration's accounts, one account with its running balance by component, and one journal with its entries and lines. Taxpayers and agents see their own. Officer reads are protected reads. An officer's office scope comes from `registration_view` (A0k). Outside scope is the statement.

- **API:** `GET /api/v1/registrations/{registration_reference}/taxpayer-accounts`, `GET /api/v1/taxpayer-accounts/{account}`, `GET /api/v1/journals/{journal_reference}`.
- **Reasons:** 403 `mandate_action_missing`.
- **Done when:**
  - Given a posted return, when the taxpayer reads the account, then the balance shows the tax component and the account revision.
  - Given an officer reading an account, when the read completes, then a protected-read audit record exists.
  - Given another taxpayer's account reference, when read, then the answer is 404.
- **Proves:** JL2.

### A1m · Interim statement with as-of | ACC-045 | Depends on A1l

Add the interim statement for one account: opening balance, lines in effective order with debit and credit, closing balance, for a date range. `as_of` limits effective days. `recorded_before` discards anything recorded after that instant, so a statement can be read as it stood. Outside scope are the consolidated statement and delivery.

- **API:** `GET /api/v1/taxpayer-accounts/{account}/statement`.
- **Reasons:** 422 `range_invalid` at `/from`; 422 `cutoff_in_future` at `/recorded_before`.
- **Done when:**
  - Given a return posted on 15 June with an effective day of 25 January, when the statement is read with `recorded_before` 1 June, then the line is absent, and with 30 June it is present under 25 January.
  - Given a range, when read, then opening plus the lines equals closing.
  - Given `from` after `to`, when read, then the answer is 422 with `range_invalid`.
- **Proves:** JL23, JL44.

### A1n · Balance changed event | ACC-005 | Depends on A1d, A0f

Publish `account_balance_changed` v1 from the posting service for every taxpayer account a journal touches, in the same transaction, ordered by account. Outside scope is any consumer.

- **Events:** `account_balance_changed` v1.
- **Done when:**
  - Given a journal on two accounts, when it commits, then two events exist, each with its account's new revision.
  - Given a journal that rolls back, when the outbox is read, then no event exists.
- **Proves:** none. Contract only.

### A1o · Liability settlement event from the first posting | ACC-005, ACC-009, FIL-040 | Depends on A1g, A0f

Publish `liability_settlement_changed` v1 in the posting transaction whenever a liability is created or the open amount of any of its components changes. It carries the liability reference, account, registration, tax type, period, due date, settlement, open amount by component and the account revision. It is the one fact a payment order is built from (D44): a consumer keeps the latest event per liability by account revision. A nil liability publishes with an open amount of zero. Outside scope are consumers. Changes driven by payments reuse this publisher (A3l).

- **Events:** `liability_settlement_changed` v1.
- **Done when:**
  - Given a first return of 1,200.00, when the handoff commits, then one event exists with settlement `open`, open principal 1,200.00 and the handoff's due date.
  - Given an amendment to 900.00 applied in one journal, when it commits, then one event exists for the liability with open principal 900.00, and no event shows an amount in between.
  - Given a posting that rolls back, when the outbox is read, then no event exists.
  - Given a replayed handoff that returns the original journal, when the outbox is read, then no second event exists.
- **Proves:** JL32, JL6.

### A1p · Balance functions (CE-01 to CE-04) | ACC-019, ACC-047 | Depends on A1h

Add `internal/accounting/calc` with the first four calculation entities as pure functions over lines: period balance, tax type balance, consolidated balance and collectable arrears. Test them with property tests: the tax type balance equals the sum of period balances plus unassigned credit, and splitting or reordering lines never changes a result. Outside scope is reading from the database.

- **Done when:**
  - Given any generated set of lines, when the tax type balance is computed, then it equals the sum of the period balances plus the credit that names no period.
  - Given a period with 300.00 of credit and no debit, when collectable arrears are computed, then that period contributes zero.
- **Proves:** JL35.

### A1q · Balance snapshot query | ACC-047, REG-039, REG-044 | Depends on A1p

Add the published query that answers a balance for a registration, tax type and currency at a cutoff, from the journal: debit, credit, reserved and available credit, the active plan's reference, unpaid, the payment notice date and the account revision. It returns an explicit zero for an account with no lines, and says `incomplete` when the import is unfinished or a recalculation is queued for the account. The payment notice date is the recording day of the entry that first raised the oldest overdue open debit. Add the consolidated balance read. Outside scope is the registry adapter.

- **Builds on (merged):** the registry's balance question and its answer shape (`internal/registration/balance.go:17-53`).
- **API:** `GET /api/v1/taxpayers/{taxpayer_reference}/account-balance`.
- **Reasons:** refusal `balance_incomplete`; refusal `balance_unavailable`.
- **Done when:**
  - Given an account with no postings and a finished import, when asked, then the answer is zero with revision 0, not unavailable.
  - Given a cutoff before a posting was recorded, when asked, then that posting is not counted.
  - Given a debit due 40 days ago and first raised 45 days ago, when asked, then `unpaid` is true and the payment notice date is that recording day.
  - Given any code path of this query, when traced, then it reads no snapshot or report table.
- **Proves:** JL35, JL25.

### A1r · Registry balance adapter | REG-039, REG-044 | Depends on A1q

Add a wiring adapter that implements the registry's `BalancePort` over the balance snapshot query, selected by `CIVICLEVY_BALANCE_SOURCE=accounting`. (Superseded by D37: the adapter is now the registry's only source and the setting is retired.) The adapter never falls back to another source. Run the registry's own validation of a balance answer against it. Outside scope is switching any deployment (A2f).

- **Builds on (merged):** the registry's `BalancePort` (`internal/registration/balance.go:104-123`, `suspension_adapters.go:102-103`, `service.go:225`).
- **Done when:**
  - Given a registration with a posted return and the source set to `accounting`, when a suspension clearance evaluates the balance, then it sees a debit of the posted amount once the return is due, and before that it sees the posted amount as `not_yet_due` with no debit (D6).
  - Given the ledger answering `incomplete`, when the registry asks, then the gate reports `balance_incomplete` and does not pass.
  - Given the source set to `accounting` and the ledger unavailable, when asked, then the answer is `balance_unavailable` and the pushed snapshot is not read.
- **Proves:** JL25.

### A1s · Suspension and transfer read the ledger | REG-039, REG-044 | Depends on A1r

Run the registry's suspension clearance and its office transfer end to end with the balance source set to `accounting`, through the registry's own routes, and fix whatever the adapter gets wrong. Cover each answer the gate treats differently: a debit, an explicit zero, a credit with part of it reserved, `balance_incomplete` and `balance_unavailable`. Cover the day boundary: the registry counts a balance as fresh by UTC day (`internal/registration/balance.go:126-130`), so the journey asks at 23:59 and at 00:01 UTC and records what the gate does. A pack zone other than UTC is written down as a registry follow-up and not fixed here. Outside scope is switching any deployment (A2f).

- **Builds on (merged):** the registry's `BalancePort` and its callers (`internal/registration/balance.go:17-53`, `suspension_adapters.go:102-103`).
- **Done when:**
  - Given a registration with 1,200.00 posted and unpaid, when a suspension clearance is evaluated, then it reports the debit and does not pass.
  - Given that liability replaced by a nil return, when evaluated, then the answer is an explicit zero and the gate passes.
  - Given an office transfer for a registration with a debit, when the transfer reads the balance, then it sees the figures and the revision that the account read shows.
  - Given the ledger answering `incomplete`, when either gate asks, then it reports `balance_incomplete` and does not pass.
- **Proves:** JL25.

### A1t · Deregistration and succession read the ledger | REG-039, REG-044 | Depends on A1r

Run the registry's deregistration and succession the same way. A deregistration must see every tax type account of the registration and must not pass on an unknown. A succession reads the predecessor's balance at its own cutoff. A posting that arrives after deregistration is still recorded (D10) and the next answer shows it. Outside scope is the refund a deregistration may trigger, which is Release 4 (R4-1h).

- **Builds on (merged):** the registry's deregistration and succession gates over `BalancePort`.
- **Done when:**
  - Given a registration with a debit on one of two tax types, when deregistration evaluates, then it does not pass and names the tax type.
  - Given every account at zero, when deregistration evaluates, then it passes on explicit zeros and not on missing accounts.
  - Given a deregistered registration, when Filing posts a late assessment for it, then the journal holds it and the balance answer shows the debit.
  - Given a succession, when the predecessor's balance is read at the succession cutoff, then a posting recorded after the cutoff is not counted.
- **Proves:** JL26, JL25.

### A1u · Open accounts on tax type activation | ACC-001 | Depends on A1a

Subscribe Accounting to the registry's `type_registration_activated` and open the account for that registration and tax type. Opening is idempotent, so it does not matter whether this or the first posting arrives first. Outside scope is closing an account: accounts never close.

- **Builds on (merged):** the registry's `type_registration_activated` (`internal/registration/model.go:57`).
- **Done when:**
  - Given an activation event, when handled, then the account exists with revision 0.
  - Given a posting that arrived first, when the activation event follows, then no second account is created.
- **Proves:** JL1.

### A1v · Credit reservations | ACC-020, ACC-023 | Depends on A1h

Create `credit_reservation`. Reserving takes the account lock, checks that spent plus reserved plus the new amount does not exceed granted, and writes an active reservation for a purpose and reference. Allocation, the sweep and reallocation skip reserved credit. A reservation ends consumed or released. The balance answer reports reserved and available credit. Outside scope is who asks.

- **Data:** `credit_reservation`.
- **Reasons:** refusal `credit_insufficient`; 409 `credit_reserved`.
- **Done when:**
  - Given 100.00 of credit and two reservations of 70.00 arriving together, when both commit, then one succeeds and the other is refused with `credit_insufficient`.
  - Given 100.00 of credit with 30.00 reserved, when the registry asks, then reserved is 30.00 and available is 70.00.
  - Given reserved credit, when a sweep runs, then it does not spend it.
- **Proves:** JL41, JL16, JL27.

### A1w · Prove the ADR 0004 invariants on synthetic journals | ACC-002, ACC-003, ACC-005, ACC-025 | Depends on A1j, A1q, A1v

ADR 0004 asks for the journal's invariants to be proved on synthetic journals before any posting is accepted (`docs/adr/0004-ledger.md:19`, `:26`). Add a seeded generator to the test kit that produces sequences of posts, reversals, replacements, nil entries, replays, retries with changed content and credit reservations across several accounts, and runs them through the posting service on several connections. After each sequence the independent fold must agree with the service on every balance, every chain and the control totals. The proof covers the six cases the ADR names: direction, competing refunds, concurrent duplicate delivery, rollback, reversal replay and reconstruction of a past balance. The mode switch (A2b) depends on this item. Payments and charges extend the generator in their own epics.

- **Done when:**
  - Given 200 seeded sequences, when run, then debits equal credits in every journal, no entry is reversed twice, and the fold equals every projection and every balance answer.
  - Given two reservations that together exceed a credit, when they race in each interleaving the generator produces, then exactly one succeeds.
  - Given a balance answered at a cutoff, when later entries are posted and the same cutoff is asked again, then the answer is the same.
  - Given a failure injected at each write step in turn, when the sequence continues, then no partial journal exists and the next revision is consecutive.
  - Given the generator with its fixed seed, when timed on CI, then it runs in under 10 seconds.
- **Proves:** JL27, JL30.

### A1x · Three Filing edge cases through the real route | FIL-040, FIL-041, FIL-042 | Depends on A1j

One planning pass read three behaviours in the code and did not run them. Reproduce each through Filing's own API with the real receiver, and write down what happens.

1. A refused replacement is retried. The reverse and the post keep their business references (`internal/filing/handoff_supersede.go:80-88`), so the retry must be the same instruction and not a second one.
2. A cancelled refund return is restored. The restored handoff should still carry `refund_verify_hold` (`internal/filing/handoff.go:259`).
3. A handoff is refused twice for one reason. The simulation gives both refusals the same identity (`internal/simulated/accounting/receiver.go:211-221`), so Filing may never see the second.

Where the real receiver must differ from the simulation, fix it here and add the case to the twin test's stated exceptions. Where Filing is at fault, open a Filing item and name it in `docs/accounting.md`. Outside scope is changing Filing.

- **Builds on (merged):** Filing's handoff, supersede, cancel and restore (FIL-040 to FIL-042).
- **Done when:**
  - Given a replacement refused with `reversal_target_not_posted`, when the target posts and a supervisor retries, then one journal holds the reverse and the post and no business reference appears twice.
  - Given a refund return cancelled and then restored, when the restore's handoff reaches the receiver, then the test asserts the value of `refund_verify_hold` it found and the finding is written in `docs/accounting.md`.
  - Given a handoff refused twice for one reason, when Filing's handoff record is read, then it shows the second refusal's instant, or the gap is written down with the receiver's fix.
- **Proves:** JL3, JL4.

### Epic A2 · Cutover from the simulation

How Filing's handoffs and the registry's balance question move to the real module with no flag day. Filing's contract does not change at any step. Section 8 gives the facts and the order a deployment follows. The first usable increment ends here.

### A2a · Contract twin test | ACC-005, FIL-040 | Depends on A1j

Add one table of handoff sequences (first posting, retry, changed content, supersede, cancel, restore, deemed replacement, reverse before post, double reverse, zero, negative) and run it against the simulated receiver and the real receiver. For each step both must give the same verdict, the same refusal reason and the same applied business references. Outside scope are journal references, which differ by design until the import.

- **Builds on (merged):** the simulated receiver (`internal/simulated/accounting/receiver.go`).
- **Done when:**
  - Given every sequence in the table, when run against both receivers, then verdicts, reasons and business references are equal step by step.
  - Given a new refusal reason added to one receiver only, when CI runs, then the twin test fails.
- **Proves:** JL61.

### A2b · Accounting mode switch | Cutover | Depends on A1i, A1w

Add `CIVICLEVY_ACCOUNTING_MODE` with values `simulated` (the default for now) and `real`. In `real`, the dispatcher's accounting destination hands Filing's events to the real receiver. The registry's clearance tasks for that destination keep going to the local task router in both modes. Readiness reports the mode. Starting in `simulated` after the real journal holds a handoff the simulation never saw is refused. Outside scope is the import.

- **Builds on (merged):** the dispatcher wiring (`internal/wiring/delivery.go:112`, `:201-219`) and Filing's mode as the pattern (`internal/wiring/filing_ports.go:29`).
- **Reasons:** refusal `accounting_mode_regression`.
- **Done when:**
  - Given mode `real`, when a handoff is delivered, then the real journal holds it and the simulated table does not.
  - Given a real journal with a handoff unknown to the simulation, when the service starts in `simulated`, then it refuses to start with `accounting_mode_regression`.
  - Given an unknown mode value, when the service starts, then it refuses and names the allowed values.
- **Proves:** JL61.

### A2c · History port and import job | ACC-005, FIL-040 | Depends on A1j, A2b, A0m

Declare the `HandoffHistory` port and implement it in wiring over Filing's handoff query. Add a resumable job that pages the handoffs the simulation acknowledged, in acknowledgement order, and applies each through the real handlers with the journal reference the simulation issued, publishing nothing. It records progress in `import_progress`. It can be run again to catch up while the simulation still answers. Outside scope are the closing check (A2d) and switching the mode.

- **Builds on (merged):** Filing's handoff records and the simulation's tables (`internal/simulated/accounting/migrations/00002_accounting_journal.sql:5-41`).
- **Data:** `import_progress`.
- **API:** `GET /api/v1/accounting-import`.
- **Done when:**
  - Given 200 acknowledged handoffs in the simulation, when the import runs, then 200 real journals exist, each with the simulation's journal reference, and no acknowledgement is republished.
  - Given the import stopped halfway, when restarted, then it continues from its watermark and no entry is duplicated.
  - Given 10 more handoffs acknowledged by the simulation after a finished run, when the import runs again, then 10 journals are added.
  - Given an imported handoff, when Filing redelivers it, then the acknowledgement carries the original journal reference.
- **Proves:** JL61.

### A2d · Import check and report | ACC-005, FIL-040 | Depends on A2c

Add the check that closes an import. Every row of the simulated journal has a real entry with the same source, kind, business reference and amount. Every simulated acknowledgement has a real journal with the same journal reference. The journal reference sequence is past the highest imported reference. A mismatch ends the import in `import_mismatch`, names the business reference and keeps the receiver closed. The report gives the counts on both sides and is what the runbook asks an operator to read. Outside scope is repairing a mismatch.

- **Reasons:** refusal `import_mismatch`.
- **Done when:**
  - Given a simulated row with no matching real entry after the run, when the check runs, then the import ends in `import_mismatch` and names the business reference.
  - Given a simulated row whose amount differs from the real entry's, when checked, then the import ends the same way.
  - Given a clean import, when a new journal posts, then its reference is greater than every imported reference.
  - Given the report, when read, then it shows handoffs, entries and acknowledgements on both sides, and the state.
- **Proves:** JL61.

### A2e · Start gate and readiness | Cutover | Depends on A2d

In mode `real`, the receiver reports unavailable until the import has finished and its check has passed. A handoff delivered meanwhile fails delivery and is retried by the dispatcher, so it is answered once by the real module. Readiness shows the import's state and count. Outside scope is removing the simulation.

- **Done when:**
  - Given mode `real` and an unfinished import, when a handoff is delivered, then delivery fails without a refusal and the handoff stays `requested` in Filing.
  - Given the import then finishes, when the dispatcher retries, then the handoff is acknowledged once.
  - Given a handoff refused by the simulation before the switch, when a supervisor retries it after the switch, then the real receiver answers it.
- **Proves:** JL61.

### A2f · Balance source switch and comparison | REG-039, REG-044 | Depends on A1r

**Retired by D37:** the comparison, the `SnapshotArchive` port, the pushed snapshot route and its table were removed once the switch was made, because nothing in the service pushed a snapshot. What follows is the original item.

Declare the `SnapshotArchive` port over the registry's pushed snapshots. Add a comparison that, for each registration and tax type with a pushed snapshot, sets the ledger's answer at the same cutoff beside it and lists disagreements. The balance source is switched per deployment only when the comparison is clean and payments reach the ledger there. The pushed snapshot route stays in place. Outside scope is removing that route, which is registry work.

- **Builds on (merged):** the registry's pushed balance snapshots (`internal/registration/balance.go:61-72`).
- **API:** `GET /api/v1/balance-source-comparisons`.
- **Done when:**
  - Given a pushed snapshot of 1,200.00 debit and a ledger debit of 1,200.00 at the same cutoff, when compared, then the pair is listed as agreeing.
  - Given a pushed snapshot that reflects a payment the ledger never received, when compared, then the pair is listed with both amounts.
  - Given the source switched to `accounting`, when a snapshot is pushed, then it is stored and not used.
- **Proves:** JL25.

### A2g · Real by default, simulation kept as evidence and as a test double | Cutover | Depends on A2a, A2e, A1x

Make `real` the default mode and refuse `simulated` outside tests, as Filing's mode does. Keep `accounting.journal` and `accounting.handoff_acknowledgement` as they are: they are append-only by trigger, and they are the only record of what the simulation acknowledged (D40). Add a migration that revokes insert on both from the runtime role and that fails if any row there lacks a real entry. Keep `internal/simulated/accounting` as a test double, because Filing's tests script refusals through it, and add a build check that production wiring cannot select it. Keep the twin test. Outside scope is the balance source, which stays a separate switch.

- **Data:** revokes insert on the two simulated tables.
- **Done when:**
  - Given a database whose import has not finished, when the migration runs, then it fails and changes nothing.
  - Given the migration applied, when the runtime role inserts into either simulated table, then the database refuses.
  - Given mode `simulated` in a production build, when the service starts, then it refuses.
  - Given the simulated tables after the cutover, when read, then every row is as the simulation wrote it.
- **Proves:** JL61.

### A2h · Cutover journey, the refusal to go back, and the runbook | Cutover | Depends on A2g

Add an end to end journey that starts with the simulation, files returns, leaves one handoff in flight and one refused, switches to `real`, runs the import and finishes both. Then rehearse going back: before the real journal holds anything the simulation never saw, the switch back works; after it, the start is refused. Write `docs/accounting.md` with the flow, the record map and the cutover steps of section 8.4. Outside scope is any behaviour change.

- **Done when:**
  - Given the journey, when it ends, then every handoff is `posted` in Filing exactly once, every journal reference Filing holds exists in the real journal, and no business reference appears twice.
  - Given the journey after the real receiver has answered one handoff, when the service is started in `simulated`, then it refuses with `accounting_mode_regression`, and starting in `real` again loses nothing.
  - Given `docs/accounting.md`, when followed on a copy of a simulated database, then the readiness endpoint reports `real` and a finished import.
- **Proves:** JL61.

### Epic A3 · Money in: payments, allocation, suspense

Payment evidence comes from the settlement owner (S11). Until Release 4 the simulated Payments sender supplies it. All money is credit first (D16), so there is one allocation path whatever the money came from.

### A3a · Payments contract and simulated sender | ACC-005, ACC-009 | Depends on A0f

Add `payment_cleared` v1 to the catalogue as a consumed message: payment reference, amount, currency, value date, channel, bank account, and an optional target (registration and tax type, a liability, a plan, a purpose). Add `internal/simulated/payments` with its own outbox source `urn:civiclevy:payments`, a mode switch and a service-role intake route that turns a posted message into an outbox event. Add `instruction_refused` v1 as a published message. Outside scope is any posting.

- **Events:** `payment_cleared` v1 consumed. `instruction_refused` v1 published.
- **API:** `POST /api/v1/simulated-payments/messages`.
- **Reasons:** 403 `simulated_sender_disabled`; 422 `message_unknown` at `/message`; 422 `amount_scale_invalid` at `/amount`.
- **Done when:**
  - Given the payments mode is not `simulated`, when the intake route is called, then the answer is 403 with `simulated_sender_disabled`.
  - Given a valid message posted to the route, when the dispatcher runs, then Accounting's destination receives one event from `urn:civiclevy:payments`.
- **Proves:** none. Contract and test double.

### A3b · Receipt intake | ACC-005, ACC-009 | Depends on A3a, A1h

Create `receipt`. Handle `payment_cleared` as kind `payment`: debit the bank account's cash account, credit taxpayer credit, effective on the value date, and create a credit of origin `payment`. Deduplicate on the payment reference. A payment for a registration that is suspended or deregistering is posted like any other (D10). Outside scope are allocation and suspense.

- **Data:** `receipt`.
- **Moves:** receipt, none to `applied`.
- **Reasons:** refusal `instruction_reference_conflict`; refusal `currency_not_ledger_currency`.
- **Done when:**
  - Given a payment of 1,500.00 for a known account, when applied, then a credit of 1,500.00 exists with the bank value date and the cash account is debited.
  - Given the same payment reference with another amount, when delivered, then `instruction_refused` is published with `instruction_reference_conflict` and nothing posts.
  - Given a registration under suspension, when a payment arrives, then it posts.
- **Proves:** JL33, JL6.

### A3c · Allocation ordering | ACC-010, ACC-012, ACC-014, ACC-019 | Depends on A0e

Add the pure package `internal/accounting/allocation`. Given open liability components (each with liability type, tax type, due date, period and open amount), an amount of credit and a policy (ordered tiers and a component order), it returns the allocations and what is left. A part allocation leaves the rest of that component open with its due date untouched. Property tests: allocations never exceed the credit or any open amount, the order is total and stable, and the sum allocated plus the remainder equals the credit. Outside scope is the database.

- **Done when:**
  - Given 1,500.00 against one period with 1,000.00 tax, 300.00 penalty and 400.00 interest and the order interest, penalty, tax, when allocated, then interest and penalty are cleared and tax keeps 200.00 open.
  - Given two periods and the tier `due_date`, when allocated, then the earlier due date is cleared first.
  - Given any generated input, when allocated, then no allocation is negative and the totals balance.
- **Proves:** JL34, JL6.

### A3d · Pack: allocation policy | ACC-010, ACC-012 | Depends on A0g, A3c

Add `accounting.allocation` to the pack with its loader: the ordered tiers, the component order, whether a payer may earmark, and the sweep switches. Validation refuses an unknown tier name, a repeated tier and a component order that omits a component in the chart. Outside scope is posting.

- **Done when:**
  - Given a tier named `oldest`, when the pack loads, then it fails and lists the allowed names.
  - Given the reference pack, when loaded, then the policy is tiers due date, liability type, tax type, period and the order interest, penalty, tax.
- **Proves:** JL34.

### A3e · Allocation posting | ACC-010, ACC-014 | Depends on A3b, A3d

Create `allocation`. After a credit is created, and under the account lock, run the ordering over the account's open components that are not under a collection hold, and post kind `allocation`: debit taxpayer credit, credit each receivable. Write one allocation row per component cleared and update liability settlement. What is left stays as credit. Outside scope are earmarks and the sweep.

- **Data:** `allocation`.
- **Moves:** liability settlement to `part_settled` or `settled`.
- **Done when:**
  - Given a debt of 10,000.00 and a payment of 12,000.00, when applied, then the liability is `settled` and 2,000.00 remains as credit.
  - Given a debt of 10,000.00 and a payment of 4,000.00, when applied, then the liability is `part_settled`, 6,000.00 is open and its due date is unchanged.
  - Given two payments for one account arriving together, when both commit, then no component is cleared twice.
- **Proves:** JL6.

### A3f · Earmarked payments | ACC-009, ACC-010 | Depends on A3e

When the pack allows earmarking and a payment names a liability or a period, allocate to that target first, in component order, then treat the rest by the ordinary policy. A target the ledger cannot find is not a refusal: the payment is applied to the account without the earmark and the receipt records why. Outside scope are plan and advance purposes.

- **Done when:**
  - Given debts for January and March and a payment earmarked for March, when applied, then March is cleared first.
  - Given an earmark for a period with no liability, when applied, then the money goes to the oldest debt and the receipt shows `earmark_not_found`.
  - Given a pack that forbids earmarking, when an earmarked payment arrives, then the ordinary order is used.
- **Proves:** JL14, JL33.

### A3g · Reallocation after a reversal | ACC-014, ACC-025, FIL-041 | Depends on A3e, A1j

When a reversal leaves a liability with more allocated than assessed, release the excess in the same journal: append reversing allocation rows, return the money to its credit, and run the ordering again over the account. Outside scope is restating charges (A4j).

- **Moves:** liability settlement back toward `open`, or on to `settled`.
- **Done when:**
  - Given version 1 at 50,000.00 with 30,000.00 paid, when version 2 at 45,000.00 replaces it, then 30,000.00 is allocated to version 2's amount and 15,000.00 is open.
  - Given a liability of 5,000.00 fully paid, when it is cancelled, then 5,000.00 returns to credit and is applied to the account's next open debt if there is one.
  - Given an allocation already reversed, when a second reversal is attempted, then the database refuses it.
- **Proves:** JL4.

### A3h · Credit sweep | ACC-012, ACC-013 | Depends on A3e, A0m

Add a job of kind `credit_sweep` (A0m), and a route to start it for one taxpayer or for all, that takes each account with unspent, unreserved credit and an open liability and allocates in the pack order. When the pack allows a cross-tax sweep, credit on one account of a taxpayer may clear debt on another through kind `reallocation`. Credit that a sweep or a reallocation journal created is marked and never picked up again. A start with `preview` true lists what the sweep would allocate and posts nothing. The job claims, pages and resumes. Outside scope is set-off before a refund (A6f).

- **Data:** a `job_run` of kind `credit_sweep`.
- **API:** `POST /api/v1/credit-sweeps`, `GET /api/v1/credit-sweeps/{run}`.
- **Reasons:** 409 `job_running`.
- **Done when:**
  - Given an account with 300.00 credit and 500.00 debt, when the sweep runs, then 300.00 is allocated.
  - Given a sweep has just finished, when a second runs, then it posts nothing.
  - Given a sweep stopped after half the accounts, when resumed, then each account is processed once.
  - Given a sweep in progress, when another is started, then the answer is 409 with `job_running`.
  - Given a start with `preview` true, when it ends, then the run lists the allocations it would make and the count of generated credits it left out, and no journal exists.
- **Proves:** JL34.

### A3i · Suspense intake and ageing | ACC-011 | Depends on A3b

Create `suspense_item`. A payment that names no known account debits cash and credits suspense, and opens an item with the payer text and the bank value date. Publish `payment_held_in_suspense`. Add the queue read and a daily job that raises an alert for items older than the pack age. Outside scope is clearance (A5e).

- **Data:** `suspense_item`.
- **Moves:** receipt, none to `suspense`. Suspense item, none to `unallocated`.
- **Events:** `payment_held_in_suspense` v1.
- **API:** `GET /api/v1/suspense-items`, `GET /api/v1/suspense-items/{item}`.
- **Done when:**
  - Given a payment with an unknown registration, when applied, then a suspense item exists, the suspense account is credited and no taxpayer account changes.
  - Given an item older than the pack age, when the job runs twice, then one alert exists.
- **Proves:** JL7, JL33.

### A3j · Advance payments | ACC-006, ACC-009 | Depends on A3e

A payment whose purpose is `advance` for a tax type and period creates a credit earmarked for that period and is not allocated to other debt or swept. When an assessment for that period posts, the credit is applied to it first. Outside scope are withholding credits, which are parked (D35).

- **Done when:**
  - Given an advance of 18,000.00 for a tax year and older debt on the account, when applied, then the older debt is untouched and the credit shows its earmark.
  - Given that credit, when the year's assessment of 25,000.00 posts, then 18,000.00 is allocated to it and 7,000.00 is open.
- **Proves:** JL9.

### A3k · Receipt and allocation reads | ACC-009, ACC-047 | Depends on A3e, A1l

Add reads for an account's receipts, one receipt with where each part went, and an account's credits with spent and unspent amounts. Outside scope are reserved amounts (A1v).

- **API:** `GET /api/v1/taxpayer-accounts/{account}/receipts`, `GET /api/v1/receipts/{receipt}`, `GET /api/v1/taxpayer-accounts/{account}/credits`.
- **Done when:**
  - Given a payment split across two liabilities, when the receipt is read, then both allocations and the unspent remainder are shown and they sum to the payment.
  - Given a reversed allocation, when the receipt is read, then the original and its reversal both appear.
- **Proves:** JL33, JL6.

### A3l · Settlement events | ACC-005 | Depends on A3e, A1o

Publish `payment_allocated` v1 when a receipt is applied and make every allocation and allocation reversal publish `liability_settlement_changed` through the publisher of A1o, from the same transaction. These are what the PRD calls payment status for Filing. Outside scope is any consumer.

- **Events:** `payment_allocated` v1, `liability_settlement_changed` v1.
- **Done when:**
  - Given a payment that settles one liability and part settles another, when it commits, then one `payment_allocated` and two `liability_settlement_changed` events exist.
  - Given an allocation reversal that reopens a liability, when it commits, then a `liability_settlement_changed` event carries the new state.
- **Proves:** JL6, JL32.

### Epic A4 · Time passes: penalties and interest

One function per charge, pure and exact, and one rule for posting: post what the function says is due less what is already posted (D18).

### A4a · Charge model and remainder posting | ACC-015, ACC-016 | Depends on A1g

Create `charge`. Add the service that, for one liability, component and day, takes the amount a formula says is due through that day, subtracts what `charge` rows already posted, and posts the difference: a positive remainder with the component's kind, a negative one with its reversal kind. It writes a `charge` row with the basis, the value, the remainder and whether a cap applied, and publishes `charge_posted`. A zero remainder posts nothing. Outside scope is any formula.

- **Data:** `charge`.
- **Events:** `charge_posted` v1.
- **Done when:**
  - Given 100.00 due through today and 80.00 already posted, when brought up to date, then one entry of 20.00 posts.
  - Given 60.00 due after a recalculation and 80.00 already posted, when brought up to date, then one reversal entry of 20.00 posts.
  - Given the same liability and day brought up to date twice, when the second runs, then nothing posts.
- **Proves:** JL10, JL11.

### A4b · Principal timeline | ACC-004, ACC-015 | Depends on A4a, A3e

Add the function that builds, for one liability, the unpaid tax by effective day: assessed tax from its due date, less each allocation from the credit's effective day, plus each reversal. Days under a hold are marked with what the hold stops. It reads lines up to a recording cutoff. Property test: the timeline's last value equals the open tax. Outside scope is any formula.

- **Done when:**
  - Given tax of 10,000.00 due on the 1st and a payment of 4,000.00 effective on the 11th, when the timeline is built, then it shows 10,000.00 for ten days and 6,000.00 after.
  - Given a payment recorded today with an effective day last month, when the timeline is built, then the reduction starts last month.
- **Proves:** JL11.

### A4c · Penalty formula kinds and pack penalties | ACC-016, ACC-019 | Depends on A0g

Add the pure package `internal/accounting/charge` with penalty formula kinds: `fixed`, `percent_of_tax`, `percent_per_month_unpaid` and `per_day_late`, each with a cap as an amount or a share of the tax, and first-time relief by a count of late filings. Add `accounting.penalties` to the pack with dated rates. Every formula works in exact fractions and rounds once. Outside scope is posting.

- **Done when:**
  - Given 10% a month capped at 100% and 10,000.00 unpaid for three months, when computed, then the result is 3,000.00, and for twelve months 10,000.00.
  - Given a rate that changes mid-month in the dated table, when computed, then each month uses the rate in force on its first day.
  - Given a pack penalty with an unknown formula kind, when the pack loads, then it fails and lists the kinds.
- **Proves:** JL10, JL36.

### A4d · Late-filing penalty | ACC-016, FIL-019 | Depends on A4a, A4c, A1j

When an assessment posts, compute the late-filing penalty from its lateness facts (days late, nil, deemed, late filings in the lookback) and the pack formula, and bring the liability's late-filing component up to date. When a version is replaced, the function is evaluated on the standing version, so the remainder restates the penalty. First-time relief follows the pack. Outside scope is any penalty amount from Filing: none is sent (S9).

- **Builds on (merged):** the handoff's lateness facts (`internal/filing/handoff_contract.go:62-69`).
- **Done when:**
  - Given a return 12 days late with tax of 2,000.00 and a pack penalty of 5% of tax, when the handoff is applied, then a penalty of 100.00 posts once.
  - Given that return amended to tax of 1,000.00, when the handoff is applied, then a reversal of 50.00 posts and the penalty stands at 50.00.
  - Given a first late filing and a pack that waives the first, when applied, then no penalty posts and the charge row records the relief.
  - Given the same handoff redelivered, when handled, then the penalty is not posted again.
- **Proves:** JL10.

### A4e · Late-payment penalty | ACC-016 | Depends on A4b, A4c

Compute the late-payment penalty over the principal timeline from the liability's due date: once per month begun with tax unpaid, at the pack rate, up to the cap. Post it through the remainder rule. Outside scope is the nightly job that calls it.

- **Done when:**
  - Given tax of 10,000.00 one day past due and a 10% monthly penalty, when brought up to date, then 1,000.00 posts, and bringing it up to date again that month posts nothing.
  - Given the tax paid in full before the second month begins, when brought up to date in the second month, then nothing more posts.
  - Given penalties already at the cap, when another month begins, then nothing posts and the charge row is marked capped.
- **Proves:** JL10, JL36.

### A4f · Interest formula: simple interest, day count and rate slices | ACC-015, ACC-019 | Depends on A0j

Add simple interest to `internal/accounting/charge`: over a timeline of unpaid tax, with a dated rate table and a day count (`act_365`, `act_360`, `thirty_360`). A rate change splits the period on the day the rate changes. Exact fractions, one rounding by pack policy. Property test: splitting a period at any day gives the same total. Outside scope are compounding, grace and caps (A4g) and posting.

- **Done when:**
  - Given 10,000.00 unpaid for 30 days at 12% simple on `act_365`, when computed, then the result is 98.63.
  - Given the same case on `act_360`, when computed, then the result is 100.00.
  - Given a rate change on day 16, when computed, then the result equals the sum of the two parts at their own rates.
  - Given a timeline whose unpaid amount falls on day 10, when computed, then each part earns on its own amount.
- **Proves:** JL11.

### A4g · Interest formula: compounding, grace and caps | ACC-015, ACC-019 | Depends on A4f

Add monthly compounding, grace days and a cap to the interest function. Compounding adds interest to the base at each month end and never inside a month. Grace days earn nothing if the debt is paid within them. When it is not, the pack says whether interest runs from the due date or from the end of grace. The cap is a ratio of the unpaid tax and limits total interest on a liability, counting what is already due. Property tests: the result never exceeds the cap, and compounding over one period equals simple interest. Outside scope is posting.

- **Done when:**
  - Given interest of 9,950.00 already due on 10,000.00 of tax, a cap ratio of 1 and 80.00 more computed, when capped, then the total is 10,000.00.
  - Given 10,000.00 unpaid for two whole months at 1% a month compounded monthly, when computed, then the result is 201.00.
  - Given 5 grace days and payment on day 4, when computed, then the result is zero.
  - Given 5 grace days, the pack set to run from the due date and payment on day 10, when computed, then 10 days are charged.
- **Proves:** JL11.

### A4h · Pack: interest policy | ACC-015 | Depends on A0g, A4g

Add `accounting.interest` to the pack with its loader: day count, compounding, grace days, cap ratio, the dated rate table and the posting cadence. Validation refuses an unknown day count and a rate table with a gap. Outside scope is posting.

- **Done when:**
  - Given a rate table with no rate for a day inside its range, when the pack loads, then it fails and names the day.
  - Given the reference pack, when loaded, then interest is simple, `act_365`, capped at the unpaid tax, with a daily cadence.
- **Proves:** JL11.

### A4i · Nightly charges job | ACC-015, ACC-016 | Depends on A4e, A4h, A0m

Add the job of kind `charges` (A0m) that claims a run for a day, freezes its cutoff, pages liabilities with unpaid tax past their due date by a stable key, and brings interest and late-payment penalty up to that day for each, committing each liability with its progress. It records the pack version it used. Add the read of a run. Outside scope is recalculation after backdated changes.

- **Data:** a `job_run` of kind `charges`.
- **API:** `GET /api/v1/charge-runs/{run}`.
- **Done when:**
  - Given 50 overdue liabilities, when the job runs for a day, then each has interest through that day and the run records 50.
  - Given the job killed after 20, when it restarts, then the other 30 are charged and none of the first 20 is charged again.
  - Given the job run twice for the same day, when the second finishes, then it posts nothing.
- **Proves:** JL11, JL30.

### A4j · Recalculation after a backdated change | ACC-015, ACC-037 | Depends on A4i, A3g

Create `recalculation`. Any posting that changes a liability's principal timeline before the last charged day (a backdated payment, an amendment, a dishonour, a changed due date) queues the liability in the same transaction. A job, and the allocation path before it allocates, bring queued liabilities up to date, which posts one net entry per component. While an account has a queued recalculation, its balance answer says `incomplete`. Outside scope is any new formula.

- **Data:** `recalculation`.
- **Done when:**
  - Given interest charged through the 30th on 10,000.00 and a payment of 10,000.00 recorded on the 30th with a value date of the 10th, when recalculated, then one reversal entry removes the interest for the 10th to the 30th.
  - Given a deemed assessment of 8,000.00 with penalty and interest, when the filed return replaces it at 3,000.00, then the charges on the excess 5,000.00 are reversed in one entry per component.
  - Given a queued recalculation, when the registry asks for the balance, then the answer is `balance_incomplete` until it is done.
- **Proves:** JL12, JL5, JL8.

### A4k · Holds and accrual suspension | ACC-017 | Depends on A4i

Create `hold` and add `accounting.holds` to the pack: for each hold kind, whether it stops interest, penalties and collection. The principal timeline marks held days, and the formulas skip what the hold stops. A hold on a stated amount applies to that slice only. A daily job lifts holds whose end day has passed. Placing or lifting a hold queues a recalculation. Outside scope is who places each kind.

- **Data:** `hold`.
- **Moves:** hold, none to `active`, `active` to `lifted`.
- **Done when:**
  - Given a hold that stops interest from the 10th to the 20th, when interest is brought up to date on the 30th, then those ten days add nothing and the debt is unchanged.
  - Given a hold on 35,000.00 of a 50,000.00 liability, when charges run, then they are computed on 15,000.00.
  - Given a hold lifted with an effective day in the past, when recalculated, then charges for the days after it are posted.
- **Proves:** JL13.

### A4l · Relief holds from Enforcement | ACC-017, FIL-049 | Depends on A4k

Subscribe Accounting to `relief_hold_placed` and `relief_hold_lifted` from `urn:civiclevy:enforcement`, which Filing already consumes, and keep a hold of kind `relief` for the taxpayer and tax type. What it stops comes from the pack. It does not stop a filing obligation or the non-filer case, which are Filing's. Outside scope is any change to the simulated Enforcement sender.

- **Builds on (merged):** the simulated Enforcement events (`internal/simulated/enforcement/event.go:28`, `:30`).
- **Done when:**
  - Given a relief hold placed for a taxpayer and tax type, when the charges job runs, then no interest or penalty posts on that account while it is active.
  - Given the hold lifted, when the next run happens, then charges resume from the lift day.
  - Given the same placed event delivered twice, when handled, then one hold exists.
- **Proves:** JL13.

### A4m · Dispute holds from Audit and Appeals | ACC-017 | Depends on A4k, A0f

Add `dispute_hold_placed` and `dispute_hold_lifted` v1 to the catalogue as consumed messages from `urn:civiclevy:audit`: a liability reference, a disputed amount and effective instants. Add `internal/simulated/audit` with an outbox source and a service-role intake route. Keep a hold of kind `dispute` on the stated amount. The disputed slice leaves collectable arrears, is skipped by allocation unless a payment is earmarked for it, and stops charges as the pack says. Outside scope is the outcome of a dispute, which arrives as an amended assessment through Filing or as a penalty journal.

- **Events:** `dispute_hold_placed` v1, `dispute_hold_lifted` v1 consumed.
- **API:** `POST /api/v1/simulated-audit/messages`.
- **Reasons:** refusal `liability_unknown`; 403 `simulated_sender_disabled`.
- **Done when:**
  - Given a liability of 50,000.00 with 35,000.00 disputed, when the balance is read, then collectable arrears are 15,000.00 and the disputed amount is shown beside it.
  - Given an unearmarked payment of 20,000.00, when applied, then 15,000.00 clears the undisputed part and 5,000.00 stays as credit.
  - Given a hold for a liability the ledger does not know, when it arrives, then `instruction_refused` is published with `liability_unknown`.
- **Proves:** JL14.

### A4n · Charge notices | ACC-016 | Depends on A4d, A4i

Register Accounting as a notice source the way Filing is, and publish a penalty notice when a penalty first posts on a liability and an interest notice on the pack cadence. A notice states the liability, the component, the amount and the days covered. A reversal that removes a penalty publishes a correction. Outside scope is a payment order, which is Payments work.

- **Done when:**
  - Given a late-filing penalty posted, when the transaction commits, then one penalty notice exists for the taxpayer, and a redelivery adds none.
  - Given that penalty reversed in full, when the reversal commits, then a correction notice exists.
- **Proves:** JL10.

### A4o · Liability and charge reads | ACC-047 | Depends on A4a, A1l

Add reads for an account's liabilities and one liability with its components, due date history, charges and holds. Collectable and held amounts are shown separately. Outside scope is the statement.

- **API:** `GET /api/v1/taxpayer-accounts/{account}/liabilities`, `GET /api/v1/liabilities/{liability}`.
- **Done when:**
  - Given a liability with tax, a penalty and interest, when read, then each component shows assessed, cleared and open amounts that match the lines.
  - Given a liability under a dispute hold, when read, then the held amount and what the hold stops are shown.
- **Proves:** JL10, JL35.

### Epic A5 · Officer journals: makers and checkers

One request shape for every journal an officer raises (D14): draft, submit, decide, send back, complete, with a gapless voucher number and one open journal per taxpayer.

### A5a · Requests: draft, submit, read, cancel | ACC-021, ACC-024, ACC-050 | Depends on A0h, A1d

Create `request`. Add the shared shape of section 3.3 up to submission: a maker creates a draft through a kind's own route, edits it, submits it or cancels it. A draft is visible only to its maker. Each kind supplies a typed payload, a validator and a posting handler. Add the shared read, submission and cancellation routes and the work queue. Outside scope are decisions, voucher numbers and any kind.

- **Data:** `request`.
- **Moves:** request, none to `draft`, `draft` to `pending_approval`, `draft` to `cancelled`.
- **API:** `GET /api/v1/accounting-requests/{request}`, `POST /api/v1/accounting-requests/{request}/submission`, `POST /api/v1/accounting-requests/{request}/cancellation`, `GET /api/v1/accounting-work`.
- **Reasons:** 409 `invalid_state`; 409 `revision_conflict`; 403 `role_missing`.
- **Done when:**
  - Given a draft, when another officer reads it, then the answer is 404.
  - Given a submitted request, when its maker cancels it, then the answer is 409 with `invalid_state`.
  - Given a stale revision on submission, when sent, then the answer is 409 with `revision_conflict`.
- **Proves:** JL20, JL37.

### A5b · Voucher numbers | ACC-022 | Depends on A5a

Create `voucher_counter` and add `accounting.vouchers` to the pack. On submission a request gets a number of the form two digits of fiscal year, two letters of type, six digits of sequence, drawn from a counter row locked in the submitting transaction, so numbers have no gaps. The fiscal year comes from the pack's start month. A request sent back and resubmitted keeps its number. Outside scope are journal references, which every posting has anyway.

- **Data:** `voucher_counter`.
- **Done when:**
  - Given 20 requests of one type submitted at once, when all commit, then their numbers are 1 to 20 with none missing.
  - Given a submission that fails validation, when it rolls back, then no number is used.
  - Given a pack year starting in April and a submission on 2 April, when numbered, then the sequence restarts at 000001 under the new year.
- **Proves:** JL37.

### A5c · Decisions: approve, reject, send back | ACC-024 | Depends on A5a

Create `request_vote` and add `accounting.approvals` to the pack. A decision is a vote through the shared approval evaluator with the schedule pinned at submission: bands by amount, levels, distinct signers. The maker cannot vote, enforced by a trigger. Send back returns the request to its maker with a reason. On the last required approval the kind's handler posts in the same transaction and the request becomes `completed`. If the handler's guards fail, the vote is refused and nothing changes. Outside scope is any kind.

- **Builds on (merged):** the shared approval evaluator (`internal/approval`, ADR 0003 point 3).
- **Data:** `request_vote`.
- **Moves:** request, `pending_approval` to `sent_back`, `approved`, `completed` or `rejected`, and `sent_back` to `pending_approval` or `cancelled`.
- **API:** `POST /api/v1/accounting-requests/{request}/decision`.
- **Reasons:** 403 `maker_is_approver`; 403 `approval_level_missing`; 409 `already_voted`; 422 `reason_required` at `/reason`.
- **Done when:**
  - Given a request, when its maker votes, then the answer is 403 with `maker_is_approver`, and a direct insert of that vote is refused by the database.
  - Given an amount in a band that needs two levels, when one approves, then the request stays `pending_approval`, and when the second approves it becomes `completed` and one journal exists.
  - Given a send back without a reason, when sent, then the answer is 422 with `reason_required`.
  - Given a request sent back, corrected and resubmitted, when approved, then it completes under its original voucher number.
- **Proves:** JL20, JL37.

### A5d · One open journal per taxpayer | ACC-023 | Depends on A5a, A3h

Add the partial unique index of invariant 9 and `accounting.locks` to the pack. Submitting a request of a locking kind while the taxpayer has another open one is refused. A child request spawned by the system does not count. Automatic postings are never blocked by the lock (D27). The one exception is the automatic sweep, which moves credit as a reallocation journal does: it skips a taxpayer who holds the lock, counts the skip and picks the taxpayer up on its next run (D45). The account read and the consolidated balance show whether the lock is held. Outside scope is credit reservation (A1v).

- **Reasons:** 409 `journal_lock_active`.
- **Done when:**
  - Given a pending credit reallocation for a taxpayer, when an adjustment for the same taxpayer is submitted, then the answer is 409 with `journal_lock_active` and names the open request.
  - Given that pending request, when a payment arrives for the taxpayer, then it posts.
  - Given two submissions for one taxpayer at once, when both commit, then one succeeds.
  - Given that pending request, when the sweep runs, then the taxpayer is skipped and counted, and the first sweep after the request completes clears the credit.
  - Given that pending request, when the consolidated balance is read, then it shows the lock and the open request's reference.
- **Proves:** JL37.

### A5e · Suspense clearance | ACC-011 | Depends on A5c, A3i

Add the kind `suspense_clearance`: the maker names the account a suspense item belongs to. On completion it debits suspense and credits taxpayer credit with the item's bank value date, creates the credit, allocates it and publishes `suspense_cleared`. Outside scope is returning unidentified money to a payer, which needs payout details only Payments will have.

- **Moves:** suspense item, `unallocated` to `clearance_pending` to `cleared`, or back to `unallocated`.
- **Events:** `suspense_cleared` v1.
- **API:** `POST /api/v1/suspense-items/{item}/clearances`.
- **Reasons:** 409 `suspense_not_unallocated`; 422 `account_unknown` at `/account_reference`.
- **Done when:**
  - Given an item with value date 10 March cleared on 2 April, when completed, then the credit's effective day is 10 March and interest charged since then is queued for recalculation.
  - Given a clearance rejected, when read, then the item is `unallocated` again.
  - Given an item already `clearance_pending`, when a second clearance is submitted, then the answer is 409 with `suspense_not_unallocated`.
- **Proves:** JL7.

### A5f · Credit reallocation journal | ACC-013, ACC-021 | Depends on A5c, A5b, A3e

Add the kind `credit_reallocation` (voucher type CJ): move an amount of unspent, unreserved credit to another period of the same account or to another account of the same taxpayer. On completion it posts kind `reallocation`, creates a credit at the target marked as generated, and allocates it to the target only. Outside scope is the automatic sweep.

- **API:** `POST /api/v1/taxpayer-accounts/{account}/credit-reallocations`.
- **Reasons:** 422 `credit_insufficient` at `/amount`; 422 `target_other_taxpayer` at `/target_account`; 409 `credit_reserved`.
- **Done when:**
  - Given 800.00 of credit in one period, when 500.00 is reallocated to another period with debt, then that debt falls by 500.00 and 300.00 remains.
  - Given the reallocated credit, when a sweep runs, then the sweep does not move it.
  - Given a target account of another taxpayer, when submitted, then the answer is 422 with `target_other_taxpayer`.
- **Proves:** JL20, JL34.

### A5g · Adjustment journal | ACC-021 | Depends on A5c, A5b

Add the kind `adjustment` (voucher type AD): balanced lines drafted by the maker, with a reason code and the hash of an evidence document. Lines may use only chart accounts the pack opens to manual posting, and a taxpayer-level line must name a liability or a credit. Outside scope is any use of an adjustment to do what another kind does: cash and suspense accounts are closed to it.

- **API:** `POST /api/v1/taxpayer-accounts/{account}/adjustments`.
- **Reasons:** 422 `journal_unbalanced` at `/lines`; 422 `account_not_manual` at `/lines/0/ledger_account`; 422 `evidence_required` at `/evidence_sha256`; 422 `reason_code_unknown` at `/reason_code`.
- **Done when:**
  - Given lines that differ by 0.01, when submitted, then the answer is 422 with `journal_unbalanced`.
  - Given a line on the cash account, when submitted, then the answer is 422 with `account_not_manual`.
  - Given a valid adjustment approved, when read, then the journal carries the voucher number, the reason code and the evidence hash.
- **Proves:** JL20.

### A5h · Reversal journal | ACC-021, ACC-025 | Depends on A5c, A5b, A1j

Add the kind `reversal` (voucher type RJ): an officer asks to reverse one posted entry of a kind the register marks as officer-reversible. On completion it posts the paired reversal kind, releases any allocations that depended on it and queues recalculation. Entries owned by another source (an assessment, a payment) are not officer-reversible: those are reversed by their source. Outside scope is reversing a reversal.

- **API:** `POST /api/v1/journals/{journal_reference}/reversals`.
- **Reasons:** 409 `entry_already_reversed`; 422 `kind_not_reversible` at `/business_reference`; 422 `entry_unknown` at `/business_reference`.
- **Done when:**
  - Given a posted adjustment, when a reversal journal completes, then lines opposite to it exist and the adjustment is marked reversed once.
  - Given that adjustment, when a second reversal is submitted, then the answer is 409 with `entry_already_reversed`.
  - Given an assessment entry, when a reversal is submitted, then the answer is 422 with `kind_not_reversible`.
- **Proves:** JL20, JL37.

### A5i · Penalty imposition journal | ACC-016, ACC-021 | Depends on A5c, A5b, A4a

Add the kind `penalty` (voucher type P1): an officer imposes a penalty of a pack penalty kind on a liability or on the account, with a basis and evidence. It covers late registration and underpayment until the registry and Audit publish the facts that would let them be computed (D25). On completion it posts kind `penalty` and a charge row. Outside scope is computing either automatically.

- **API:** `POST /api/v1/liabilities/{liability}/penalties`.
- **Reasons:** 422 `penalty_kind_unknown` at `/penalty_kind`; 422 `amount_above_cap` at `/amount`; 422 `evidence_required` at `/evidence_sha256`.
- **Done when:**
  - Given a late-registration penalty of 500.00 imposed and approved, when read, then the account shows it under its own component and a notice exists.
  - Given an amount above the pack cap for that kind, when submitted, then the answer is 422 with `amount_above_cap`.
- **Proves:** JL36.

### A5j · Waiver and remission journal | ACC-018, ACC-021 | Depends on A5c, A5b, A4a

Add the kind `waiver` (voucher type P2): waive an amount or a share of a liability's open penalty or interest. On completion it debits remission expense and credits the receivable. The original charge and its lines stay, so the statement shows both. A waiver never exceeds the open amount of the component. Outside scope is waiving tax.

- **API:** `POST /api/v1/liabilities/{liability}/waivers`.
- **Reasons:** 422 `waiver_above_open` at `/amount`; 422 `component_not_waivable` at `/component`.
- **Done when:**
  - Given a penalty of 5,000.00 and a waiver of 80%, when completed, then 4,000.00 is credited, 1,000.00 is open and the statement shows the penalty and the waiver as two lines.
  - Given a waiver on the tax component, when submitted, then the answer is 422 with `component_not_waivable`.
  - Given a waiver larger than the open penalty, when submitted, then the answer is 422 with `waiver_above_open`.
- **Proves:** JL36, JL15.

### A5k · Write-off journal with tiers | ACC-026, ACC-021 | Depends on A5c, A5b, A3e

Create `write_off` and add `accounting.writeOffs` to the pack: tiers W1 to W4, whether each extinguishes the debt, and the approval chain for each. On completion it posts kind `write_off` for the liability's open amount, records the tier, and removes the amount from collectable arrears. Debt written off without extinction stays visible on the statement under its own heading (D28). Outside scope is reinstatement.

- **Data:** `write_off`.
- **API:** `POST /api/v1/liabilities/{liability}/write-offs`.
- **Reasons:** 422 `tier_unknown` at `/tier`; 422 `nothing_to_write_off` at `/liability`; 409 `liability_under_hold`.
- **Done when:**
  - Given 300.00 open and a W1 write-off completed, when the balance is read, then collectable arrears exclude it and the statement lists it as written off, not extinguished.
  - Given a tier whose chain needs the chief accountant, when a supervisor alone approves, then the request stays pending.
  - Given a liability under a dispute hold, when a write-off is submitted, then the answer is 409 with `liability_under_hold`.
- **Proves:** JL38, JL19.

### A5l · Write-back and reinstatement | ACC-027 | Depends on A5k

Add the kind `reinstatement`: bring back debt that was written off and not extinguished. On completion it posts `write_off_reinstatement` linked to the write-off, once, and the amount returns to collectable arrears with its original due date. Charges do not run for the time it was written off unless the pack says so. Outside scope is reinstating extinguished debt.

- **API:** `POST /api/v1/write-offs/{write_off}/reinstatements`.
- **Reasons:** 409 `write_off_extinguished`; 409 `write_off_already_reinstated`.
- **Done when:**
  - Given a W2 write-off of 12,000.00, when reinstated, then the liability shows 12,000.00 open with its original due date.
  - Given a W4 write-off whose tier extinguishes, when a reinstatement is submitted, then the answer is 409 with `write_off_extinguished`.
- **Proves:** JL38.

### A5m · Payment due-date extensions | ACC-034 | Depends on A5c, A1k

Create `payment_extension` and add `accounting.extensions` to the pack. A taxpayer, agent or officer asks for more time to pay one liability. At most two per liability: the first adds one tax period's length, the second half of one, by the pack multipliers. A second open request for the same liability is refused. On completion the new payment due date is appended to the liability's due dates with cause `payment_extension`. Outside scope is a filing extension, which is Filing's (D29).

- **Data:** `payment_extension`.
- **API:** `POST /api/v1/liabilities/{liability}/payment-extensions`.
- **Reasons:** 409 `extension_limit_reached`; 409 `extension_already_open`; 409 `liability_settled`.
- **Done when:**
  - Given a monthly liability due on 25 March, when a first extension completes, then its payment due date is 25 April, and a second moves it by half a month.
  - Given two extensions granted, when a third is requested, then the answer is 409 with `extension_limit_reached`.
  - Given an extension pending, when another is requested for the same liability, then the answer is 409 with `extension_already_open`.
- **Proves:** JL39.

### A5n · Extension effect on charges | ACC-035, ACC-017 | Depends on A5m, A4k

An approved payment extension places a hold of kind `extension` from the old due date to the new one. By the pack it stops the late-payment penalty and, in the reference pack, lets interest run. The late-payment penalty then counts months from the extended date. Where Filing has also moved the due date, the later date governs. Outside scope is any new formula.

- **Done when:**
  - Given tax due on 25 March extended to 25 April and unpaid on 30 April, when charges run, then one month of late-payment penalty is counted from 25 April and interest is counted from 25 March.
  - Given a pack where an extension also stops interest, when charges run, then interest starts on 25 April.
  - Given an extension granted after a penalty already posted, when recalculated, then that penalty is reversed in one entry.
- **Proves:** JL39.

### A5o · Problem payments: report and verify | ACC-036 | Depends on A5c, A3b

Create `problem_payment`. An officer, or a `payment_problem_reported` event from Payments, reports a problem against a receipt, with one of four classes and the source party. A second officer verifies it or closes it with a reason. A fraudulent class is flagged for audit referral in the record. Outside scope are the ledger effects (A5p), the cheque register itself, which is Payments, and a problem with a refund instrument, which Release 4 reports as `refund_recalled` (A6i, R4-1e).

- **Data:** `problem_payment`.
- **Moves:** problem payment, none to `reported`, `reported` to `verified` or `closed`.
- **Events:** `payment_problem_reported` v1 consumed.
- **API:** `POST /api/v1/receipts/{receipt}/problem-reports`, `GET /api/v1/problem-payments/{problem}`, `POST /api/v1/problem-payments/{problem}/verification`.
- **Reasons:** 422 `source_party_required` at `/source_party`; 422 `class_unknown` at `/class`; 403 `reporter_is_verifier`; 409 `receipt_already_reversed`.
- **Done when:**
  - Given a report without a source party, when sent, then the answer is 422 with `source_party_required`.
  - Given a report, when its reporter verifies it, then the answer is 403 with `reporter_is_verifier`.
  - Given a class of `fraudulent`, when verified, then the record carries the audit referral flag.
- **Proves:** JL40.

### A5p · Dishonour reversal | ACC-037, ACC-025 | Depends on A5o, A3g, A4a

When a problem payment of class dishonoured or fraudulent with the taxpayer as source party is verified, post `payment_reversal` for the receipt, release every allocation it funded so the liabilities reopen with their original due dates, queue recalculation and publish `payment_reversed`. If part of the credit was already refunded or set off, the reversal leaves the account in debit for that part. A second report of the same receipt finds the first reversal. Outside scope are the penalty and the other classes (A5q).

- **Moves:** receipt, `applied` to `reversed`. Problem payment, `verified` to `reversed`. Liability settlement back toward `open`.
- **Events:** `payment_reversed` v1.
- **Reasons:** 409 `receipt_already_reversed`.
- **Done when:**
  - Given a payment of 2,000.00 that settled a liability due on 25 March, when it is reversed on 20 April, then the liability is `open` for 2,000.00 with due date 25 March and interest from 25 March is queued.
  - Given a payment that settled two liabilities, when reversed, then both reopen with their own due dates in one journal.
  - Given a reversed receipt, when a second problem report for it is verified, then the answer is 409 with `receipt_already_reversed` and nothing posts.
- **Proves:** JL8, JL40.

### A5q · Dishonour penalty and closing the other classes | ACC-037, ACC-036 | Depends on A5p

Add `accounting.problemPayments` to the pack: the dishonour penalty as a dated table of bands. When a reversal posts for a payment the taxpayer caused, add the penalty as a fee liability with kind `dishonour_penalty`, once per receipt. A problem payment whose source party is the authority draws no penalty. Close the classes that move no taxpayer money: an unclaimed instrument is closed with custody evidence, and a suspected fraud stays open until a second officer records the outcome of its referral. Outside scope are refund cheques written back (A6i).

- **Moves:** problem payment, `reversed` to `closed`, and `verified` to `closed` for a class that moves no money.
- **Reasons:** 422 `evidence_required` at `/evidence`.
- **Done when:**
  - Given a pack band of 2% with a floor of 25.00 and never more than the payment, when payments of 12.00, 1,249.99, 1,250.00 and 5,000.00 are reversed, then fees of 12.00, 25.00, 25.00 and 100.00 post, once each.
  - Given a problem payment whose source party is the authority, when verified, then no penalty posts.
  - Given an unclaimed instrument, when closed without custody evidence, then the answer is 422 with `evidence_required` at `/evidence`.
  - Given a reversal replayed, when handled, then no second fee posts.
- **Proves:** JL40.

### Epic A6 · The ledger side of refunds, set-off and plans

Refunds and instalment plans are decided in Release 4 (S8). This epic is what the ledger must do for them: reserve credit, set off debt, book and unwind, and show the registry the result. Each handler is driven by an instruction from the simulated Payments sender. Nothing else in Release 3 waits on this epic, so it can be built last, or held until the Release 4 plan is written (D50). Its contract is provisional in one sense: a Release 4 PRD may change the instructions of section 10.1.

### A6a · Refundable net credit and the refundable balance search | ACC-019, ACC-020, ACC-047 | Depends on A1v, A1q

Add calculation entity CE-05 to `internal/accounting/calc`: eligible credit across a taxpayer's accounts less collectable debt across all of them, never below zero. Add it to the consolidated balance, publish it as the `LedgerFacts` query for Release 4, and add an officer search of accounts by refundable balance. Property test: the result is never negative and never exceeds unreserved credit. Outside scope is which tax types may be refunded, which is Release 4's rule.

- **API:** `GET /api/v1/taxpayers/{taxpayer_reference}/account-balance` gains `refundable_net_credit`. `GET /api/v1/refundable-balances`.
- **Reasons:** 422 `range_invalid` at `/minimum`.
- **Done when:**
  - Given 20,000.00 of credit in one tax and 7,500.00 of collectable debt in another, when computed, then refundable net credit is 12,500.00.
  - Given debt larger than credit, when computed, then the result is zero, not negative.
  - Given debt under a dispute hold, when computed, then it is not subtracted.
- **Proves:** JL35, JL16.

### A6b · Refund verification flag as a hold | ACC-017, FIL-022 | Depends on A1h, A4k

When a handoff with `refund_verify_hold` true creates a credit, place a hold of kind `refund_verify` on that credit. While it is active the credit cannot be reserved for a refund. Consume `refund_hold_released` v1 from Payments to lift it. The hold does not stop the credit being allocated to the taxpayer's own debt. Outside scope is the verification itself (R4-1f).

- **Builds on (merged):** the handoff's `refund_verify_hold` (`internal/filing/handoff_contract.go:91`).
- **Events:** `refund_hold_released` v1 consumed.
- **Reasons:** refusal `refund_hold_active`.
- **Done when:**
  - Given a flagged handoff of -60,000.00, when applied, then the credit exists with an active `refund_verify` hold.
  - Given that credit, when a refund reservation is requested, then it is refused with `refund_hold_active`.
  - Given the release event, when handled, then the hold is `lifted` and a reservation succeeds.
- **Proves:** JL16.

### A6c · Refund and plan instruction contract | ACC-005 | Depends on A3a

Add to the catalogue, as consumed messages from `urn:civiclevy:payments`, the instructions of section 10.1: `refund_reservation_requested`, `refund_cancelled`, `refund_approved`, `refund_disbursed`, `refund_failed`, `refund_recalled`, `refund_interest_due`, `tourist_refund_paid`, `plan_activated` and `plan_terminated`, all version 1, and the replies Accounting publishes. Teach the simulated Payments sender to send each. Register each kind's one source. Outside scope is any handler.

- **Events:** the ten consumed messages, and `refund_reserved`, `refund_ready`, `refund_settled`, `refund_returned`, `plan_booked`, `plan_settled`, `plan_unwound` v1 as published.
- **Done when:**
  - Given each message built by the simulated sender, when parsed by Accounting's parser, then every field matches the fixture.
  - Given a `refund_approved` from a source other than Payments, when it arrives, then it is refused with `source_not_authorised`.
- **Proves:** none. Contract only.

### A6d · Refund reservation on request | ACC-038, ACC-023 | Depends on A1v, A6b, A6c

Handle `refund_reservation_requested`: reserve the stated amount of the stated account's credit for the refund reference and publish `refund_reserved`, or publish `instruction_refused`. The instruction takes the taxpayer's journal lock, as an officer journal would (D27), and holds it until the refund ends. Handle `refund_cancelled` by releasing the reservation and the lock. Outside scope is eligibility and the payout floor (R4-1a).

- **Events:** `refund_reserved` v1.
- **Reasons:** refusal `journal_lock_active`; refusal `account_unknown`; refusal `reservation_unknown`.
- **Done when:**
  - Given 5,000.00 of unreserved credit, when a reservation of 5,000.00 is requested, then `refund_reserved` is published and available credit is zero.
  - Given an open officer journal for the taxpayer, when a reservation is requested, then it is refused with `journal_lock_active`.
  - Given a cancellation, when handled, then the reservation is `released` and an officer journal can be submitted.
- **Proves:** JL41.

### A6e · Set-off plan | ACC-039, ACC-019 | Depends on A3c

Add `accounting.setOff` to the pack and the set-off function in `internal/accounting/allocation`. Given a taxpayer's collectable debts on every account, the holds on them and an amount of reserved credit, it returns the ordered list of debts to clear and the residual. The order is the pack's. Debt under a hold that excludes set-off is skipped and listed. The function is pure: the same inputs in any order give the same plan. Outside scope is posting (A6f).

- **Done when:**
  - Given credit of 20,000.00 and debts of 5,000.00 and 2,500.00 on two other accounts, when planned, then both are cleared and the residual is 12,500.00.
  - Given debts of 30,000.00 against 20,000.00, when planned, then debts are cleared in pack order until the credit is used and the residual is zero.
  - Given a debt under a dispute hold, when planned, then it is skipped and listed as excluded with the hold's reference.
  - Given the debts supplied in any order, when planned, then the plan is the same.
- **Proves:** JL17, JL41.

### A6f · Set-off posting before a refund | ACC-039, ACC-021, ACC-025 | Depends on A6d, A6e, A3e, A5b

On `refund_approved`, read the taxpayer's debts again under the taxpayer's account locks, run the plan (A6e) and post it as a child request of voucher type NP, created `approved` by the system, with kind `set_off`: debit taxpayer credit on the refunding account, credit the receivables on the indebted accounts, through a clearing account so each tax keeps its own revenue. Lock the accounts in reference order. A retry returns the same child. Outside scope is raising the payable (A6g).

- **Done when:**
  - Given a reserved credit of 20,000.00 in one tax and debt of 7,500.00 in another, when set off, then the debt is `settled`, one NP voucher exists and 12,500.00 of the reservation remains.
  - Given new debt of 500.00 posted after the reservation and before the approval, when set off, then it is included.
  - Given `refund_approved` delivered twice, when handled, then one NP voucher exists.
  - Given no debt, when handled, then no voucher is created.
- **Proves:** JL17, JL41.

### A6g · Refund payable for the net residual | ACC-040 | Depends on A6f

Create `refund_payable`. Handle `refund_approved`: in one transaction run the set-off, then for what remains debit taxpayer credit and credit the refund payable account, consume the reservation, and publish `refund_ready` with the set-offs applied and the net residual. If nothing remains, publish `refund_ready` with a residual of zero and release the lock. The approved amount must equal the reservation. Outside scope is paying.

- **Data:** `refund_payable`.
- **Moves:** refund payable, none to `raised`.
- **Events:** `refund_ready` v1.
- **Reasons:** refusal `refund_amount_mismatch`; refusal `reservation_unknown`; refusal `refund_hold_active`.
- **Done when:**
  - Given a reservation of 20,000.00 and debt of 7,500.00 elsewhere, when approved, then `refund_ready` carries a residual of 12,500.00 and the payable is `raised` for that amount.
  - Given an approved amount that differs from the reservation, when handled, then it is refused with `refund_amount_mismatch` and nothing posts.
  - Given a failure after the set-off and before the payable, when the transaction rolls back, then neither exists.
- **Proves:** JL17, JL41.

### A6h · Refund paid | ACC-040 | Depends on A6g

Handle `refund_disbursed`: debit the refund payable, credit the refund bank account's cash account, mark the payable `settled`, release the lock and publish `refund_settled`. The amount must equal the payable. Outside scope are failure and recall (A6i) and the payout itself.

- **Moves:** refund payable, `raised` to `settled`.
- **Events:** `refund_settled` v1.
- **Reasons:** refusal `refund_amount_mismatch`; refusal `reservation_unknown`.
- **Done when:**
  - Given a payable of 12,500.00, when `refund_disbursed` for 12,500.00 arrives, then the payable is `settled`, cash is credited and the taxpayer's credit is unchanged at zero.
  - Given `refund_disbursed` for 12,000.00 against a payable of 12,500.00, when handled, then it is refused with `refund_amount_mismatch` and nothing posts.
  - Given `refund_disbursed` delivered twice, when handled, then one journal exists and the lock is released once.
- **Proves:** JL41.

### A6i · Refund failed, cancelled and recalled | ACC-040, ACC-036, ACC-025 | Depends on A6h

Handle `refund_failed`, and `refund_cancelled` when a payable is already raised: return the payable to taxpayer credit. Handle `refund_recalled`, for a refund cheque unclaimed or written back after it was paid: post `refund_reversal` so the money is the taxpayer's credit again. Both publish `refund_returned`. The set-off already posted stands. Outside scope is the payout itself.

- **Moves:** refund payable, `raised` to `returned`, and `settled` to `returned`.
- **Events:** `refund_returned` v1.
- **Reasons:** refusal `refund_already_returned`.
- **Done when:**
  - Given `refund_failed`, when handled, then 12,500.00 is the taxpayer's credit again and the set-off stands.
  - Given a settled refund recalled as unclaimed, when handled, then one reversal exists and a second recall is refused with `refund_already_returned`.
  - Given a returned refund, when the refundable net credit is read, then it includes the returned amount and the taxpayer's journal lock is free.
- **Proves:** JL41, JL40.

### A6j · Refund interest credit | ACC-041, ACC-015 | Depends on A6g, A4f

Add `accounting.refunds` to the pack: the refund interest rate as a dated table and the age limit in days. Handle `refund_interest_due`: for a refund reference and the days of delay Release 4 states, compute interest at that rate through the interest formula, debit refund interest expense and credit taxpayer credit, and add it to the payable. Posting is by the remainder rule, so a second instruction for a longer delay posts only the difference. Outside scope is the 30-day clock (R4-1g).

- **Done when:**
  - Given a payable of 12,000.00 delayed 30 days at 10% on `act_365`, when handled, then 98.63 is credited and the payable is 12,098.63.
  - Given a second instruction for 45 days, when handled, then only the difference posts.
- **Proves:** JL18, JL43.

### A6k · Tourist refund ledger posting | ACC-044 | Depends on A6c, A0g

Handle `tourist_refund_paid`: debit the tourist refund account and credit the refund bank account's cash account, by the posting rule for kind `tourist_refund`. No taxpayer account is touched, so the journal joins the general chain. Deduplicate on the claim reference. Outside scope is capturing or checking a claim (R4-3a to R4-3c).

- **Reasons:** refusal `instruction_reference_conflict`.
- **Done when:**
  - Given a paid claim of 240.00, when handled, then one journal debits tourist refunds and credits the refund cash account, and no taxpayer account changes.
  - Given the same claim reference with another amount, when delivered, then it is refused and nothing posts.
- **Proves:** JL43.

### A6l · Plan activation posting | ACC-030, ACC-006 | Depends on A6c, A3e

Create `plan_marker`. Handle `plan_activated`: the instruction lists the covered liabilities and amounts on one account and the instalments (number, due date, capital, interest). In one journal, credit each covered receivable for its amount, debit plan capital across one instalment liability per instalment, and debit plan interest against deferred plan interest. The capital must equal the covered total exactly. Place a hold of kind `plan` on the account, write the marker and publish `plan_booked`. If a covered amount is no longer open, refuse. Outside scope is deciding the plan.

- **Data:** `plan_marker`, and `liability` rows whose origin is a plan.
- **Moves:** plan marker, none to `active`.
- **Events:** `plan_booked` v1.
- **Reasons:** refusal `plan_cover_changed`; refusal `plan_schedule_unbalanced`; refusal `journal_lock_active`.
- **Done when:**
  - Given arrears of 12,000.00 over three periods and a plan of twelve instalments, when activated, then the three liabilities are `settled`, twelve instalment liabilities exist whose capital sums to 12,000.00, and tax revenue is unchanged.
  - Given instalment capital summing to 11,999.99, when activated, then it is refused with `plan_schedule_unbalanced`.
  - Given one covered liability paid since the plan was drawn up, when activated, then it is refused with `plan_cover_changed`.
- **Proves:** JL42, JL15.

### A6m · Instalment allocation and plan interest | ACC-030, ACC-010 | Depends on A6l

A payment that names a plan is allocated to that plan's instalments in due order, capital and interest of each together. When an instalment's interest is cleared, the same journal moves that amount from deferred plan interest to interest revenue. The down payment is instalment 1. Statutory interest and penalties do not run on instalment liabilities (A4k, hold kind `plan`). Outside scope is detecting a missed instalment (R4-2g).

- **Done when:**
  - Given an instalment of 1,000.00 capital and 50.00 interest, when 1,050.00 is paid for the plan, then the instalment is `settled` and 50.00 moves from deferred to interest revenue.
  - Given a payment of 500.00, when applied, then the instalment is `part_settled` and only the interest cleared is recognised.
  - Given the charges job, when it runs over an active plan, then no statutory interest posts on its instalments.
- **Proves:** JL42, JL15.

### A6n · Plan termination posting | ACC-032, ACC-025 | Depends on A6m

Handle `plan_terminated`: in one journal reverse the unpaid part of every instalment's capital and interest with the paired reversal kinds, raise one liability for the total unpaid capital due on the termination day, add the optional termination penalty the instruction states, lift the plan hold, mark the marker `unwound` and publish `plan_unwound`. Statutory charges run on the accelerated liability from that day. Outside scope is deciding to terminate.

- **Moves:** plan marker, `active` to `unwound`.
- **Events:** `plan_unwound` v1.
- **Reasons:** refusal `plan_unknown`; refusal `plan_not_active`.
- **Done when:**
  - Given twelve instalments of 1,000.00 capital with four paid, when terminated, then eight instalments are reversed, one liability of 8,000.00 is open, and unpaid plan interest is gone from both the receivable and the deferred account.
  - Given a termination penalty of 200.00, when terminated, then it posts as a penalty on the accelerated liability.
  - Given a plan already unwound, when terminated again, then it is refused with `plan_not_active`.
- **Proves:** JL42, JL15.

### A6o · Plan visibility | ACC-017, ACC-031, REG-039, REG-044 | Depends on A6m, A1q

Report the plan's reference as `active_plan` in the balance answer while a plan marker is `active`, and exclude instalments not yet due from `unpaid`. When the last instalment settles, mark the marker `settled`, lift the hold and publish `plan_settled`. Publish, through `liability_settlement_changed`, each instalment's settlement so Release 4 can watch for missed instalments. Add the plan facts to the `LedgerFacts` query. Outside scope is default detection.

- **Moves:** plan marker, `active` to `settled`.
- **Events:** `plan_settled` v1.
- **Done when:**
  - Given an active plan with no instalment overdue, when the registry asks, then `active_plan` is the plan's reference and `unpaid` is false.
  - Given an instalment 40 days overdue, when the registry asks, then `unpaid` is true.
  - Given the last instalment paid, when it commits, then `plan_settled` is published and `active_plan` is empty.
- **Proves:** JL42, JL25.

### A6p · Refund age report | ACC-041, ACC-008 | Depends on A8r, A6j

Add the refund age report as a second kind of `report_snapshot`: refund payables by days since they were raised, against the age limit of `accounting.refunds`, with the delay interest credited on each. The same daily job builds it. Outside scope is the refund clock itself, which Release 4 owns (R4-1g).

- **Done when:**
  - Given a payable raised 35 days ago, when the refund age report is read, then it is counted in the band beyond the 30-day limit.
  - Given a payable settled yesterday, when the report is read, then it is not counted as open and appears in the settled flow.
  - Given the report at a cutoff, when its open total is compared with the refund payable account in the trial balance at that cutoff, then they are equal.
- **Proves:** JL18, JL29.

### Epic A7 · General ledger and treasury

The revenue ledger as accountants use it: the chart, vouchers, ledger inquiry, cash journals, bank statements and reconciliation. Every figure is read from the one journal (D2).

### A7a · Chart search and tree read | ACC-048 | Depends on A1a

Add reads of the chart: the tree from any node, one account with its path and statistics code, and a search by code prefix or by words in the name that tolerates a small spelling difference. Mark which accounts are leaves and which are open to manual posting. Outside scope is editing the chart, which is pack content (D36).

- **API:** `GET /api/v1/ledger-accounts`, `GET /api/v1/ledger-accounts/{code}`.
- **Reasons:** 422 `query_too_short` at `/q`.
- **Done when:**
  - Given the reference chart, when searched for a misspelt account name one letter off, then the account is returned.
  - Given a node at level 3, when read, then its children and its path to the root are returned and every level is between 1 and 9.
  - Given a search of one character, when sent, then the answer is 422 with `query_too_short`.
- **Proves:** JL31.

### A7b · General ledger vouchers | ACC-050 | Depends on A5c, A5b

Add the kind `ledger_voucher` in three types, transfer, receipt and payment, each with its own voucher type letters. The maker drafts balanced lines on leaf accounts that are not taxpayer-level. A draft is private to its maker. A receipt voucher debits a cash account, a payment voucher credits one, a transfer touches none or two. Lines are stored debits first. On completion it posts kind `ledger_voucher` on the general chain. Outside scope is anything that belongs on a taxpayer account.

- **API:** `POST /api/v1/ledger-vouchers`.
- **Reasons:** 422 `journal_unbalanced` at `/lines`; 422 `account_not_leaf` at `/lines/0/ledger_account`; 422 `account_is_taxpayer_level` at `/lines/0/ledger_account`; 422 `voucher_type_mismatch` at `/type`.
- **Done when:**
  - Given a draft voucher, when another officer lists vouchers, then it is not shown.
  - Given lines entered credit first, when the completed voucher is read, then every debit line comes before every credit line.
  - Given a line on a taxpayer-level receivable, when submitted, then the answer is 422 with `account_is_taxpayer_level`.
  - Given a receipt voucher with no cash debit, when submitted, then the answer is 422 with `voucher_type_mismatch`.
- **Proves:** JL45.

### A7c · Period totals by ledger account | ACC-008, ACC-051 | Depends on A1d, A0m

Create `period_total`. A job extends, for each posting period, chart account and tax type, the debit and credit totals from the lines, and records the last journal it has counted. It only ever counts forward. Parent accounts are summed from their leaves at read time. Outside scope is any report.

- **Data:** `period_total`.
- **Done when:**
  - Given 1,000 journals in a period, when the job has caught up, then each account's totals equal the sum of its lines for that period.
  - Given the job stopped and restarted, when it catches up, then no journal is counted twice.
- **Proves:** JL46.

### A7d · General and subsidiary ledger inquiry | ACC-051 | Depends on A7c

Add the ledger inquiry: for a chart account and a period, the opening balance, the period's debits and credits and the closing balance, with the twelve months before it, and a drill-down from a month to its journals by voucher number or journal reference. For a taxpayer-level account, the subsidiary view lists taxpayer accounts and their share. The inquiry states the journal it is complete through. Outside scope is a trial balance.

- **API:** `GET /api/v1/ledger-accounts/{code}/ledger`.
- **Reasons:** 422 `period_invalid` at `/period`.
- **Done when:**
  - Given an account, when read for a period, then opening plus debits less credits equals closing by the account's normal side, and the opening equals the prior period's closing.
  - Given the tax receivable account, when the subsidiary view is read, then the taxpayer accounts sum to the account's balance.
  - Given a month, when drilled into, then each journal listed carries lines on that account.
- **Proves:** JL46.

### A7e · Bank accounts and cash journals | ACC-052 | Depends on A0g, A3b

Add the cash journal read: for a pack bank account, every line on its cash account in recording order, each with the opposite accounts of its entry listed in full, however many there are. Cash on hand is a bank account of purpose `cash_on_hand`. Outside scope is editing anything.

- **API:** `GET /api/v1/cash-journals/{bank_account}`.
- **Reasons:** 422 `bank_account_unknown` at `/bank_account`.
- **Done when:**
  - Given a receipt whose entry credits three accounts, when the cash journal is read, then the cash line shows all three opposite accounts and their amounts.
  - Given a bank account code not in the pack, when read, then the answer is 422 with `bank_account_unknown`.
- **Proves:** JL45.

### A7f · Bank references on cash lines | ACC-052 | Depends on A7e

Create `cash_reference`. A treasury officer may add a bank reference to a cash line that has none, once, until the line falls inside an approved reconciliation. The posted line is not changed: the reference is a separate row (the PRD's "editing" done without an update). Outside scope is changing a reference once given.

- **Data:** `cash_reference`.
- **API:** `POST /api/v1/cash-lines/{line}/bank-reference`.
- **Reasons:** 409 `bank_reference_present`; 409 `reconciliation_locked`.
- **Done when:**
  - Given a cash line with no reference, when one is added, then the cash journal shows it and the ledger line is unchanged.
  - Given a line with a reference, when another is added, then the answer is 409 with `bank_reference_present`.
  - Given a line inside an approved reconciliation, when a reference is added, then the answer is 409 with `reconciliation_locked`.
- **Proves:** JL45.

### A7g · Bank statement intake: CSV | ACC-053 | Depends on A7e

Create `bank_statement` and `bank_statement_line` and the pure package `internal/accounting/bankfile`. Load a CSV statement for a bank account in the column layout the pack gives: sequence number, statement date, opening and closing balance, and lines with an entry reference, value date, signed amount and reference text. Refuse a file already loaded, a sequence number that skips or repeats, an opening balance that differs from the last closing balance, and a duplicate entry reference. Outside scope is matching.

- **Data:** `bank_statement`, `bank_statement_line`.
- **API:** `POST /api/v1/bank-statements`, `GET /api/v1/bank-statements/{statement}`.
- **Reasons:** 409 `statement_already_loaded`; 422 `sequence_gap` at `/sequence_no`; 422 `opening_balance_mismatch` at `/opening_balance`; 422 `duplicate_entry_reference` at `/lines`; 422 `statement_total_mismatch` at `/closing_balance`.
- **Done when:**
  - Given statement 12 loaded, when statement 14 is loaded, then the answer is 422 with `sequence_gap`.
  - Given the same file loaded twice, when the second is sent, then the answer is 409 with `statement_already_loaded`.
  - Given lines that do not sum from the opening to the closing balance, when loaded, then the answer is 422 with `statement_total_mismatch` and no row is stored.
- **Proves:** JL47.

### A7h · Bank statement intake: end-of-day XML statement | ACC-053 | Depends on A7g

Add a parser to `bankfile` for the booked end-of-day statement (ISO 20022 camt.053), feeding the same tables as the CSV. The statement is the balance anchor: its opening balance, booked entries and closing balance must agree, and its sequence number must continue the last one. Test against fixture files written for the Republic of Example. Outside scope are notifications (A7i) and any transport: a file is uploaded.

- **Reasons:** 422 `file_format_unknown` at `/file`; 422 `file_malformed` at `/file`.
- **Done when:**
  - Given a statement with opening 1,000.00, entries of 1,200.00 in and 150.00 out, and closing 2,050.00, when loaded, then one statement and two lines exist.
  - Given an XML file with a missing closing balance, when loaded, then the answer is 422 with `file_malformed` and names the element.
  - Given an XML namespace the parser does not know, when loaded, then the answer is 422 with `file_format_unknown`.
- **Proves:** JL47.

### A7i · Bank notifications and intraday reports | ACC-053 | Depends on A7h

Add parsers for the itemised debit and credit notification (camt.054) and the intraday report (camt.052). They add lines and no balances. A line is deduplicated against the statement by bank account, sequence and entry reference, whichever file arrives first. A batch entry is split into its items when the file lists them. Outside scope is matching (A7j).

- **Done when:**
  - Given a notification and a later statement that contain the same entry, when both are loaded, then one line exists.
  - Given the statement first and the notification second, when both are loaded, then one line exists.
  - Given a batch credit of 1,200.00 itemised as 800.00 and 400.00, when loaded, then two item lines exist under one batch line and totals count the money once.
  - Given an intraday report, when loaded, then no statement balance changes.
- **Proves:** JL47.

### A7j · Automatic matching | ACC-054 | Depends on A7g, A7f

Create `bank_match` and add `accounting.bankReconciliation` to the pack. Matching runs whenever a statement is loaded or a bank reference is added. It matches each statement line to one cash line of the same bank account with the same signed amount and either the same reference or a value date within the pack tolerance, when exactly one candidate exists. Two candidates are left for an officer. A match is a row, never an update. Outside scope is manual matching.

- **Data:** `bank_match`.
- **Done when:**
  - Given a statement line of 1,500.00 with reference R and one cash line of 1,500.00 with reference R, when matching runs, then they are matched as automatic.
  - Given two cash lines of the same amount and no reference, when matching runs, then neither is matched and the line is listed for an officer.
  - Given matching run twice, when the second finishes, then no new match exists.
- **Proves:** JL48, JL21.

### A7k · Manual matching and exceptions | ACC-054 | Depends on A7j

Let a treasury officer match a statement line to one or several cash lines whose amounts sum to it, remove a match that is not yet inside an approved reconciliation, and mark a line as an explained difference with a reason (a bank charge awaiting its voucher, a payment not yet reported by Payments). A statement line with no cash line never creates a receipt (D22). Outside scope is approval.

- **API:** `POST /api/v1/bank-statement-lines/{line}/match`.
- **Reasons:** 422 `match_amount_mismatch` at `/ledger_lines`; 409 `line_already_matched`; 409 `reconciliation_locked`.
- **Done when:**
  - Given a statement line of 900.00 and cash lines of 400.00 and 500.00, when matched together, then all three are matched.
  - Given cash lines that sum to 890.00, when matched to 900.00, then the answer is 422 with `match_amount_mismatch`.
  - Given a bank line with no cash line, when left, then it appears as unexplained and no receipt is created.
- **Proves:** JL48, JL21.

### A7l · Bank reconciliation statement approval | ACC-054 | Depends on A7k, A5c

Create `bank_reconciliation` and the kind `bank_reconciliation`. A treasury officer opens one for a bank account and a date range. It shows the book balance, the bank balance, matched items, explained differences and the unexplained amount. It can be submitted only when the unexplained amount is within the pack tolerance. On approval by another officer it locks: matches and bank references in the range can no longer change. Outside scope is closing a period.

- **Data:** `bank_reconciliation`.
- **Moves:** bank reconciliation, all of section 3.8.
- **API:** `POST /api/v1/bank-reconciliations`, `GET /api/v1/bank-reconciliations/{reconciliation}`.
- **Reasons:** 409 `unexplained_difference`; 409 `statement_sequence_incomplete`; 403 `maker_is_approver`.
- **Done when:**
  - Given an unexplained 250.00 and a tolerance of zero, when submitted, then the answer is 409 with `unexplained_difference`.
  - Given a clean reconciliation approved, when a match in its range is removed, then the answer is 409 with `reconciliation_locked`.
  - Given a range with a missing statement, when opened, then the answer is 409 with `statement_sequence_incomplete`.
- **Proves:** JL48.

### A7m · Four-stream reconciliation | ACC-054 | Depends on A7l, A7c

Create `reconciliation_difference`. A weekly job compares four totals for the week and each bank account or tax type: assessments posted against the tax receivable's debits, receipts and refunds against the taxpayer credit account, cash lines against the cash account, and bank statement lines against cash lines. Each difference is recorded with both figures. The job runs dry by default and only ever adds rows. Outside scope is fixing a difference, which is a journal by an officer.

- **Data:** `reconciliation_difference`.
- **API:** `GET /api/v1/reconciliation-runs/{run}`.
- **Done when:**
  - Given books and bank that agree, when the job runs, then it records zero differences for all four streams.
  - Given a cash line with no bank line in an approved range, when the job runs, then one difference names the stream, the bank account and both amounts.
  - Given the job run twice for one week, when the second finishes, then no difference is recorded twice.
- **Proves:** JL48, JL21.

### A7n · Foreign currency receipts | ACC-007 | Depends on A3b, A0g

Add `accounting.fx` to the pack: dated rates per foreign currency and a tolerance. A `payment_cleared` in a foreign currency is translated to the pack currency at the rate for its value date, posted in the pack currency, and keeps its original currency and amount on the receipt. When the message also states the amount the bank settled in the pack currency and it differs beyond the tolerance, post the difference with kind `fx_difference`. A rate is never guessed: with no rate for the day, a payment that states its settled amount goes to suspense for that amount, and one that does not is refused. Outside scope are foreign-currency accounts (D33).

- **Reasons:** refusal `fx_rate_missing`.
- **Done when:**
  - Given a payment of 100.00 in a foreign currency at a rate of 18.50, when applied, then the credit is 1,850.00 and the receipt keeps 100.00 and the currency.
  - Given the bank settled 1,840.00, when applied, then 10.00 posts as an exchange loss and the credit is 1,850.00.
  - Given no rate for the value date and a settled amount of 1,840.00, when the payment arrives, then 1,840.00 goes to suspense with the reason recorded.
  - Given no rate and no settled amount, when the payment arrives, then `instruction_refused` is published with `fx_rate_missing`.
- **Proves:** JL28.

### Epic A8 · Close and reporting

Month and year close, the seal, impairment, financial statements, budgets, statements to taxpayers and the arrears reports.

### A8a · Accounting periods and the period lock | ACC-055, ACC-004 | Depends on A1d

Create `accounting_period`. A period opens with its first posting or at the start of its month, and belongs to a fiscal year by the pack's start month. Add the trigger of invariant 10: an entry whose posting period is not `open` or `closing` is refused. Because the posting period comes from the clock (D7), the trigger is a second line of defence, not a path callers meet. Add the period read. Outside scope is closing.

- **Data:** `accounting_period`.
- **Moves:** period, none to `open`.
- **API:** `GET /api/v1/accounting-periods/{period}`.
- **Reasons:** refusal `period_locked`.
- **Done when:**
  - Given a closed period, when an entry is inserted for it by any means, then the database refuses it with `period_locked`.
  - Given a pack year that starts in April, when a journal posts on 15 March, then its period belongs to the fiscal year that ends on 31 March.
- **Proves:** JL22.

### A8b · Trial balance | ACC-055 | Depends on A7c, A8a

Add the trial balance for a period: every leaf account with its debit and credit totals to the period's end, the sum of each side, and the control check that each taxpayer-level account equals the sum of its taxpayer accounts. It states the journal it is complete through and whether the period's totals have caught up. Outside scope is closing.

- **API:** `GET /api/v1/accounting-periods/{period}/trial-balance`.
- **Reasons:** 409 `totals_not_current`.
- **Done when:**
  - Given any set of posted journals, when the trial balance is read, then total debits equal total credits.
  - Given the tax receivable account, when the control check runs, then its balance equals the sum over taxpayer accounts.
  - Given totals that lag the journal, when the trial balance is asked for as final, then the answer is 409 with `totals_not_current`.
- **Proves:** JL49, JL22.

### A8c · Projection reconciliation | ACC-008 | Depends on A3e, A8a, A0m

Add the daily job that rebuilds `liability_balance` and `credit_balance` from lines for accounts changed since its last run, and all accounts weekly, and records any difference in `reconciliation_difference` with both figures. It changes nothing. An open difference blocks the period's close and makes the affected account's balance answer `incomplete`. Outside scope is repairing a projection, which is a reviewed migration.

- **API:** `GET /api/v1/reconciliation-runs/{run}`.
- **Done when:**
  - Given projections that match their lines, when the job runs, then no difference is recorded.
  - Given a projection row altered in a test, when the job runs, then one difference names the liability, the component and both amounts, and the registry is told `balance_incomplete` for that account.
- **Proves:** JL30, JL22.

### A8d · Account snapshots | ACC-008 | Depends on A1q, A8a, A0m

Create `account_snapshot`. A job builds, for each account changed that day and for every account at month end, a snapshot at a recording cutoff: balances by component, collectable arrears, credit, reserved credit. A snapshot is published only when complete and carries its cutoff. Statements may start from one. The balance gate may not (invariant 20). Outside scope is any report.

- **Data:** `account_snapshot`.
- **Done when:**
  - Given a snapshot at a cutoff, when compared with the balance query at the same cutoff, then every figure is equal.
  - Given a later backdated posting, when the earlier snapshot is read, then it is unchanged, because it is by recording time.
  - Given the registry's adapter, when its code is searched, then it does not read `account_snapshot`.
- **Proves:** JL35, JL29.

### A8e · Month close and seal | ACC-055, ACC-002 | Depends on A8b, A8c, A7l, A5c

Create `period_seal` and the kind `period_close`. A supervisor submits a close for a period that has ended. It completes only when the trial balance balances and is current, no reconciliation difference is open, every bank account has an approved reconciliation through the period's end, and no suspense alert is unreviewed. On completion the seal is written: a hash over the period's journals in order, chained to the prior period's seal. The period becomes `closed` and `period_closed` is published. There is no reopen (D7). Outside scope is the year end.

- **Data:** `period_seal`.
- **Moves:** period, `open` to `closing` to `closed`, or back to `open`.
- **Events:** `period_closed` v1.
- **API:** `POST /api/v1/accounting-periods/{period}/closes`.
- **Reasons:** 409 `period_not_ended`; 409 `difference_open`; 409 `bank_reconciliation_missing`; 409 `suspense_unreviewed`; 409 `previous_period_open`.
- **Done when:**
  - Given a period still running, when a close is submitted, then the answer is 409 with `period_not_ended`.
  - Given an open reconciliation difference, when the close is approved, then the vote is refused with `difference_open` and the period stays `closing`.
  - Given a clean period closed, when its seal is recomputed from the journal, then the hashes are equal and the seal names the prior period's hash.
- **Proves:** JL22.

### A8f · Chain verification | ACC-002 | Depends on A1c, A8e

Add verification of an account's hash chain and of a period seal: recompute from the stored rows and compare. Add a job that verifies every account changed since its last run and all accounts monthly, and records a failure as a reconciliation difference. Outside scope is repair.

- **API:** `GET /api/v1/account-chains/{account}/verification`.
- **Done when:**
  - Given an untouched account, when verified, then the result is intact with the number of links checked.
  - Given a line altered directly in a test database with triggers disabled, when verified, then the result names the first broken link.
- **Proves:** JL22, JL30.

### A8g · Fiscal year close: pre-close and adjusting entries | ACC-055 | Depends on A8e, A5g, A7b

Create `fiscal_year_close` and the kind `fiscal_year_close`. Submitting it for a year whose periods are closed, except the last, takes the year to `pre_close` and fixes a pre-close trial balance. The year's last period stays open until the year closes. Adjusting entries are ordinary adjustment journals and ledger vouchers marked as year-end adjustments, which puts them in that last period whatever day they are recorded: the one exception to the recording-day rule (D7). Accepting them fixes the adjusted trial balance. Outside scope are closing entries.

- **Data:** `fiscal_year_close`.
- **Moves:** fiscal year, none to `pre_close` to `adjusting` to `adjusted`.
- **API:** `GET /api/v1/fiscal-years/{year}`, `POST /api/v1/fiscal-years/{year}/closes`.
- **Reasons:** 409 `periods_not_closed`; 409 `year_not_ended`; 409 `year_close_not_open`.
- **Done when:**
  - Given a year with an open period in the middle, when a year close is submitted, then the answer is 409 with `periods_not_closed` and names the period.
  - Given two adjusting journals posted, when the adjusted trial balance is read, then it differs from the pre-close one by exactly those journals.
  - Given a year that ended on 31 March and an adjusting journal recorded on 20 April, when it posts, then its posting period is March, and an ordinary payment recorded the same day is in April.
  - Given no year close in progress, when a journal is marked as a year-end adjustment, then the answer is 409 with `year_close_not_open`.
- **Proves:** JL49.

### A8h · Fiscal year close: closing entries and lock | ACC-055 | Depends on A8g

On the last approval of the year close, post one journal of kind `closing` that brings every revenue and expense leaf to zero against the accumulated surplus account, close the last period with its seal, mark the year `closed_locked` and publish `fiscal_year_closed`. The closing journal is recorded in the last period and is the only kind with no reversal. Outside scope is reopening a year.

- **Moves:** fiscal year, `adjusted` to `closed_locked`.
- **Events:** `fiscal_year_closed` v1.
- **Reasons:** 409 `trial_balance_unbalanced`.
- **Done when:**
  - Given a year with revenue of 900,000.00 and expenses of 40,000.00, when closed, then every revenue and expense leaf is zero and accumulated surplus rose by 860,000.00.
  - Given the first journal of the next year, when the trial balance is read, then revenue shows only that journal.
  - Given a closed year, when any entry is inserted for one of its periods, then the database refuses it.
- **Proves:** JL49.

### A8i · Impairment allowance | ACC-056 | Depends on A8d, A0g

Add `accounting.impairment` to the pack: an allowance percentage by age band of collectable arrears. A month-end job computes the allowance from the month-end snapshots and posts the change from the last run with kind `impairment`: debit impairment expense, credit the allowance account, or the reverse. It is a ledger-level entry and touches no taxpayer account. Outside scope is any effect on what a taxpayer owes.

- **Done when:**
  - Given arrears of 100,000.00 over a year old at 50% and nothing younger, when the job runs, then the allowance stands at 50,000.00.
  - Given the allowance already at 50,000.00 and the same arrears next month, when the job runs, then nothing posts.
  - Given arrears paid down so the allowance should be 20,000.00, when the job runs, then a reversal of 30,000.00 posts.
- **Proves:** JL19.

### A8j · Statement of financial performance | ACC-056 | Depends on A8h, A8i

Add the statement of financial performance for a fiscal year or a closed period, built from the trial balance by the chart's classes and levels. Each figure lists the chart accounts behind it. Closing entries are left out. A statement for an open period is marked provisional. Outside scope are the position statement (A8k) and the cash flow statement (A8l).

- **API:** `GET /api/v1/fiscal-years/{year}/financial-statements`.
- **Reasons:** 422 `statement_kind_unknown` at `/kind`.
- **Done when:**
  - Given a closed year, when the performance statement is read, then revenue less expenses equals the amount the closing journal moved to accumulated surplus.
  - Given an agency receipt in the year, when the statement is read, then it adds nothing to revenue.
  - Given an open period, when a statement is read, then it is marked provisional and names the journal it is complete through.
- **Proves:** JL50.

### A8k · Statement of financial position | ACC-056 | Depends on A8j

Add the statement of financial position at a year end or the end of a closed period. Receivables are shown gross, less the impairment allowance, and net. Cash equals the cash accounts of the approved bank reconciliations. A statement of a closed year does not change when a later year posts a write-off. Outside scope is the cash flow statement (A8l).

- **Done when:**
  - Given the position statement, when read, then assets equal liabilities plus net assets, and net receivables equal gross less the allowance.
  - Given a closed year and a write-off posted in the next year, when the closed year's statement is read again, then it is unchanged.
  - Given the position and performance statements of one year, when compared, then the surplus in one equals the change in net assets in the other.
- **Proves:** JL50.

### A8l · Cash flow statement | ACC-056 | Depends on A8k, A7e

Add the direct-method cash flow statement: receipts from taxpayers by tax type, refunds paid, tourist refunds and other cash vouchers, from the lines on cash accounts grouped by the kind of their entry. Opening cash plus the flows equals closing cash. Outside scope is the indirect method.

- **Done when:**
  - Given a year, when the cash flow statement is read, then opening cash plus net flows equals the cash accounts' closing balance in the position statement.
  - Given a refund paid, when read, then it appears as an outflow under refunds and not as negative receipts.
- **Proves:** JL50.

### A8m · Revenue budgets | ACC-057 | Depends on A5c, A0g

Create `revenue_budget` and `revenue_budget_line` and the kind `revenue_budget`. A budget for a fiscal year has lines by month, tax type, chart account and revenue office. It is drafted, submitted and approved like any request. A revision is a new version that names the one it replaces. Only one version per year is current. Outside scope is expenditure budgeting.

- **Data:** `revenue_budget`, `revenue_budget_line`.
- **API:** `POST /api/v1/revenue-budgets`, `GET /api/v1/revenue-budgets/{budget}`.
- **Reasons:** 422 `account_not_revenue` at `/lines/0/ledger_account`; 422 `month_outside_year` at `/lines/0/month`; 409 `budget_version_stale`.
- **Done when:**
  - Given version 1 approved, when version 2 is approved, then version 2 is current and version 1 remains readable with its approvals.
  - Given a line on an expense account, when submitted, then the answer is 422 with `account_not_revenue`.
  - Given a revision drafted from version 1 after version 2 was approved, when submitted, then the answer is 409 with `budget_version_stale`.
- **Proves:** JL51.

### A8n · Budget against actuals | ACC-058 | Depends on A8m, A7c

Add the budget execution report: for a year to a chosen month, each budget line beside accrued revenue from the period totals and cash collected from allocations, with the variance of each. A note reconciles accrual to cash: revenue recognised and not yet collected, and cash collected for revenue of earlier periods. It names the budget version and the journal it is complete through. Outside scope is forecasting.

- **API:** `GET /api/v1/budget-execution`.
- **Reasons:** 409 `budget_not_approved`.
- **Done when:**
  - Given a budget of 100,000.00 for a tax, 90,000.00 assessed and 70,000.00 collected, when read, then accrual variance is 10,000.00, cash variance is 30,000.00 and the note shows 20,000.00 recognised and not collected.
  - Given a year with no approved budget, when read, then the answer is 409 with `budget_not_approved`.
- **Proves:** JL52.

### A8o · Consolidated statement | ACC-045 | Depends on A1m

Add the consolidated statement of account for a taxpayer: every account in turn with its opening balance, lines and closing balance, then the totals, collectable arrears, held amounts and credit. It takes the same range, effective day and recording cutoff as the interim statement. Outside scope is delivery.

- **API:** `GET /api/v1/taxpayers/{taxpayer_reference}/account-statement`.
- **Reasons:** 422 `range_invalid` at `/from`.
- **Done when:**
  - Given a taxpayer with two accounts, when read, then each account's closing balance equals its interim statement and the total equals their sum.
  - Given a recording cutoff in the past, when read, then nothing recorded after it appears in any account.
- **Proves:** JL44.

### A8p · Statement issue and delivery | ACC-046, REG-044 | Depends on A8o

Create `statement_issue`. Issuing fixes a statement at a recording cutoff, renders it as a document, stores the document's hash and sends it by the chosen channel through the notice mechanism: portal, email, post or print. The same issue fetched again returns the same bytes. A service caller can issue one for a registration, which is how a statement goes out at deregistration. Outside scope is signing.

- **Data:** `statement_issue`.
- **API:** `POST /api/v1/statement-issues`, `GET /api/v1/statement-issues/{issue}`.
- **Reasons:** 422 `channel_unknown` at `/channel`; 422 `subject_required` at `/taxpayer_reference`.
- **Done when:**
  - Given an issued statement, when a payment posts afterwards and the issue is fetched again, then the document and its hash are unchanged.
  - Given channel `post`, when issued, then a notice for postal dispatch exists with the document attached.
- **Proves:** JL44.

### A8q · Signed statement credential | ACC-046 | Depends on A8p

Sign an issued statement as a verifiable credential with `internal/credential`, of the type the pack names, carrying the taxpayer reference, the cutoff, the closing balances and the document hash, and print its verification code on the document. Add a public verification read that confirms the signature and that the hash matches. Outside scope is a tax clearance certificate (D34).

- **Builds on (merged):** the credential and document code (`internal/credential`).
- **API:** `GET /api/v1/statement-issues/{issue}/verification`.
- **Reasons:** 409 `credential_not_issued`.
- **Done when:**
  - Given a signed statement, when verified, then the result is valid and shows the cutoff and the closing balance.
  - Given the document altered by one byte, when verified, then the result is invalid.
- **Proves:** JL24, JL44.

### A8r · Arrears age report | ACC-008 | Depends on A8d, A0m

Create `report_snapshot` and add `accounting.reports` to the pack: the age bands. A daily job builds, from account snapshots and off the request path, the arrears report: stock and flow by tax type and age band, split into collectable, disputed, held and written off. Each published snapshot is complete and carries its cutoff. Outside scope are the refund age report (A6p) and any use of a report to decide anything.

- **Data:** `report_snapshot`.
- **API:** `GET /api/v1/accounting-reports/{kind}`.
- **Reasons:** 422 `report_kind_unknown` at `/kind`; 409 `report_not_ready`.
- **Done when:**
  - Given the arrears report at a cutoff, when its total is compared with the sum of account snapshots at that cutoff, then they are equal.
  - Given a build in progress, when the report is read, then the last complete snapshot is returned with its cutoff, never a part-built one.
  - Given the flow figures for a month, when recomputed from the journal's lines by the test kit's fold, then they are equal.
  - Given any code path that answers the registry, when traced, then it reads no report snapshot.
- **Proves:** JL29.

### A8s · Arrears escalation to Enforcement | ACC-008, REG-039 | Depends on A4i, A0f

Add `accounting.arrears` to the pack and a daily job that publishes `arrears_escalated` once per account and age band when collectable debt has been unpaid for longer than the band, counted from the payment notice date. It carries the amount, the oldest due date and the notice date. A plan, a dispute or a relief hold that stops collection keeps an account out. Outside scope is anything Enforcement does with it.

- **Events:** `arrears_escalated` v1.
- **Done when:**
  - Given collectable debt whose notice is 31 days old and a 30-day band, when the job runs, then one event is published, and the next day none.
  - Given that debt under a collection hold, when the job runs, then no event is published.
  - Given the debt paid and a new one later passing the band, when the job runs, then a new event is published.
- **Proves:** JL29, JL13.

## 10. Release 4 (provisional, incomplete)

**This section is not Release 3 work.** The captain placed refunds and instalment plans in Release 4, Payments & Refunds (S8). They are planned here in the same item and test format so they can be merged into the full Release 4 plan when it is written. Tourist refunds are refunds and sit with them. Nothing in section 9, and nothing in the Release 3 counts, increments, critical path and lanes of section 12, includes an R4 item.

What is incomplete: there is no Release 4 PRD yet. Receipt capture by channel, payment reference numbers, receipts to the payer, the payment order and problem instruments are planned only as the optional slice of section 10.4. The cheque register and the payment rails are not planned at all (section 10.6). The items below assume a Payments module with its own schema and role, and they depend on Release 3 items only through the interface in 10.1.

### 10.1 The interface Release 3 gives Release 4

Release 4 never writes a balance. It asks, and it instructs. Every instruction is a message from `urn:civiclevy:payments`, deduplicated on its reference, and answered by one published message or by `instruction_refused`. Until Release 4 exists, the simulated Payments sender sends them (A3a, A6c).

**Queries** (the `LedgerFacts` port, and the same data over HTTP)

| Query | Answers | Release 3 item |
| --- | --- | --- |
| Refundable net credit for a taxpayer | Per account: credit, reserved, available, credit under a verification hold. Across accounts: collectable debt, refundable net credit (CE-05) | A6a |
| Balance for an account at a cutoff | Debit and credit by component, collectable arrears, held amounts | A1q |
| Plan facts for an account | Open liabilities with component amounts and due dates, holds, whether a plan is active | A6o |
| Liability settlement | By event: `liability_settlement_changed` for every instalment and liability, from its first posting | A1o, A3l |

**Instructions**

| Release 4 sends | Release 3 does | Release 3 answers | Item |
| --- | --- | --- | --- |
| `refund_reservation_requested` (refund reference, account, amount) | Takes the taxpayer's journal lock and reserves the credit | `refund_reserved` | A6d |
| `refund_cancelled` | Releases the reservation and the lock | (none) | A6d |
| `refund_hold_released` (credit reference) | Lifts the refund verification hold | (none) | A6b |
| `refund_approved` (refund reference, amount) | Posts the mandatory set-off as a child journal, raises the refund payable for the residual | `refund_ready` with the set-offs and the net residual | A6f, A6g |
| `refund_interest_due` (refund reference, days of delay) | Credits delay interest and adds it to the payable | `account_balance_changed` | A6j |
| `refund_disbursed` (refund reference, amount, bank account) | Settles the payable against cash, releases the lock | `refund_settled` | A6h |
| `refund_failed`, `refund_recalled` | Returns the money to the taxpayer's credit | `refund_returned` | A6i |
| `tourist_refund_paid` (claim reference, amount, bank account) | Posts the tourist refund | (none) | A6k |
| `plan_activated` (plan reference, account, covered liabilities and amounts, instalments) | Credits the covered debts, debits instalment capital and deferred interest, places the plan hold | `plan_booked` with the instalment liability references | A6l |
| A payment that names a plan | Allocates to instalments in due order, recognises plan interest | `payment_allocated`, `liability_settlement_changed` | A6m |
| `plan_terminated` (plan reference, optional penalty) | Reverses unpaid instalments, raises one accelerated liability | `plan_unwound` | A6n |
| (nothing: the last instalment settles) | Lifts the plan hold | `plan_settled` | A6o |

**What stays with Release 3 whatever Release 4 becomes:** every posting, the set-off before a refund, reserving credit under lock, the refund payable, balances, the active plan reference and the unpaid flag the registry reads, and the one-open-journal lock.

### 10.2 Provisional data and states

Tables would sit in a schema `payments` with its own role: `refund_claim`, `refund_claim_event`, `plan`, `plan_instalment`, `plan_termination`, `tourist_claim`, `tourist_claim_batch`, and the module's own request, vote and outbox tables.

| Thing | From | To | Cause | Guard |
| --- | --- | --- | --- | --- |
| Refund claim | (none) | `submitted` | A taxpayer, an officer or the registry's instruction opens it | Tax type refundable. Amount at or above the payout floor. Payout account verified. `refund_reserved` received |
| | `submitted` | `pending_approval` | Submission for approval | No verification hold on the credit |
| | `pending_approval` | `approved_pending_set_off` | The last approval | Not the maker. `refund_approved` sent |
| | `approved_pending_set_off` | `set_off_posted` | `refund_ready` received | The residual is recorded |
| | `set_off_posted` | `disbursed` | The payout is confirmed | `refund_disbursed` sent and `refund_settled` received |
| | `set_off_posted` | `closed_no_payout` | The residual is zero | None |
| | `set_off_posted`, `disbursed` | `returned` | The payout fails or is recalled | `refund_returned` received |
| | `submitted`, `pending_approval` | `rejected`, `cancelled` | A checker rejects, or the claimant withdraws | `refund_cancelled` sent |
| Plan | (none) | `draft` | A simulation is saved as a request | Arrears at or above the floor. Filing compliant |
| | `draft` | `pending_approval` | Submission | Down payment amount set |
| | `pending_approval` | `awaiting_down_payment` | Approval | Not the maker |
| | `awaiting_down_payment` | `active` | The down payment clears | `plan_activated` sent and `plan_booked` received |
| | `active` | `completed` | `plan_settled` received | None |
| | `active` | `termination_pending` | A missed instalment passes the grace period, or an officer proposes it | The instalment is unsettled |
| | `termination_pending` | `terminated` | Termination approved | `plan_terminated` sent and `plan_unwound` received |
| | `termination_pending` | `active` | Termination rejected, or the arrears are caught up | None |
| Tourist claim | (none) | `captured` | An officer or a batch upload records it | Required fields present |
| | `captured` | `checked` | Risk controls pass | Seller registered for VAT. Spend above the minimum. Departure inside the window |
| | `captured` | `inspection_required` | A high-value flag | None |
| | `checked` | `paid` | Payout confirmed | Payout mode allowed. `tourist_refund_paid` sent |
| | `captured`, `inspection_required` | `rejected` | A control fails | A reason is given |

### 10.3 Provisional backlog

Every item below carries a Status line. None of them is Release 3 work.

#### R4-0 · Groundwork

### R4-0a · Payments module skeleton | Groundwork | Depends on A6c

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create `internal/payments` with schema `payments`, its own role, migration set, outbox source `urn:civiclevy:payments` and catalogue `api/asyncapi-payments.yaml`, taking the source over from the simulated sender the way Accounting takes over from its simulation. Declare the `LedgerFacts` port. Outside scope is everything in 10.6.

- **Done when:**
  - Given the module, when the boundary test runs, then it imports no other module and no other module imports it except wiring.
  - Given the simulated sender's fixtures, when the real builders build the same messages, then they are equal.
- **Proves:** none. Groundwork.

#### R4-1 · Refunds

### R4-1a · Refund claim and eligibility | ACC-038 | Depends on R4-0a, A6a, A6d

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create `refund_claim`. A taxpayer, agent or officer opens a claim on an account's credit. It is accepted only for a tax type the pack lists as refundable, for an amount at or above the pack payout floor and not above refundable net credit, and to a payout account the registry reports as verified. Below the floor the credit is left to carry forward and the claimant is told. An accepted claim asks the ledger to reserve the credit. Outside scope is approval.

- **Data:** `payments.refund_claim`.
- **Moves:** refund claim, none to `submitted`.
- **API:** `POST /api/v1/taxpayer-accounts/{account}/refund-claims`, `GET /api/v1/refund-claims/{claim}`.
- **Reasons:** 422 `below_refund_floor` at `/amount`; 422 `tax_type_not_refundable` at `/account`; 422 `amount_above_refundable` at `/amount`; 409 `payout_account_unverified`; 409 `journal_lock_active`.
- **Done when:**
  - Given a credit of 8.00 and a floor of 10.00, when claimed, then the answer is 422 with `below_refund_floor` and the credit is unchanged.
  - Given a claim for 500.00 where refundable net credit is 300.00, when sent, then the answer is 422 with `amount_above_refundable`.
  - Given an accepted claim, when read, then the ledger shows the credit reserved for its reference.
- **Proves:** JL55.

### R4-1b · Refund approval | ACC-021, ACC-024 | Depends on R4-1a

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Approve a claim through the shared approval evaluator with bands by amount from `payments.refunds`. The refund is the PRD's journal category RP and takes a voucher number of that type from Accounting's `refund_ready` answer. The maker cannot approve. A claim on a credit under a verification hold cannot be submitted for approval. Outside scope is the set-off.

- **Moves:** refund claim, `submitted` to `pending_approval` to `approved_pending_set_off`, or to `rejected`.
- **API:** `POST /api/v1/refund-claims/{claim}/submission`, `POST /api/v1/refund-claims/{claim}/decision`.
- **Reasons:** 403 `maker_is_approver`; 409 `refund_hold_active`; 409 `invalid_state`.
- **Done when:**
  - Given a claim, when its maker approves it, then the answer is 403 with `maker_is_approver`.
  - Given the last approval, when it commits, then `refund_approved` is in the outbox and the claim is `approved_pending_set_off`.
  - Given a rejected claim, when read, then `refund_cancelled` was sent and the ledger shows the credit unreserved.
- **Proves:** JL55.

### R4-1c · Set-off cascade | ACC-039 | Depends on R4-1b, A6g

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Consume `refund_ready`. Record the set-offs the ledger applied and the net residual, move the claim to `set_off_posted`, and tell the claimant what was set off against which tax. A residual of zero closes the claim with no payout. A refusal from the ledger returns the claim to `pending_approval` with the reason. Outside scope is computing the set-off, which is the ledger's (A6f).

- **Moves:** refund claim, `approved_pending_set_off` to `set_off_posted` or `closed_no_payout`.
- **Done when:**
  - Given a claim of 20,000.00 and debt of 7,500.00 in another tax, when `refund_ready` arrives, then the claim shows a set-off of 7,500.00 and a residual of 12,500.00.
  - Given debt that takes the whole credit, when `refund_ready` arrives with a residual of zero, then the claim is `closed_no_payout` and no payout is created.
- **Proves:** JL55.

### R4-1d · Net residual payout instruction | ACC-040 | Depends on R4-1c

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create a payout for the residual to the claim's verified payout account and hand it to a payout channel behind an interface. Provisional and incomplete: the only channel here is a file of approved payouts for a treasury officer to act on. A bank payment file and a direct rail wait for the Release 4 PRD. Outside scope is confirming the payout.

- **API:** `GET /api/v1/refund-payouts`, `GET /api/v1/refund-payouts/{payout}`.
- **Reasons:** 409 `payout_account_unverified`.
- **Done when:**
  - Given a claim at `set_off_posted` with a residual of 12,500.00, when the payout is created, then it is for 12,500.00, not the claimed 20,000.00.
  - Given the payout account's verification withdrawn since the claim, when the payout is created, then the answer is 409 with `payout_account_unverified` and nothing is handed over.
- **Proves:** JL56.

### R4-1e · Payout outcome and problem refund instruments | ACC-040, ACC-036 | Depends on R4-1d, A6h

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Record the outcome of a payout: confirmed, failed, or, for a cheque, unclaimed or written back. Send `refund_disbursed`, `refund_failed` or `refund_recalled` to the ledger and move the claim when the ledger answers. An unclaimed or written-back cheque is a problem instrument whose source party is the authority. Outside scope is the cheque register (10.6).

- **Moves:** refund claim, `set_off_posted` to `disbursed` or `returned`, `disbursed` to `returned`.
- **API:** `POST /api/v1/refund-payouts/{payout}/outcome`.
- **Reasons:** 422 `outcome_unknown` at `/outcome`; 409 `payout_already_settled`.
- **Done when:**
  - Given a confirmed payout, when recorded, then the claim is `disbursed` once `refund_settled` arrives.
  - Given a failed payout, when recorded, then the claim is `returned` and the ledger shows the residual as the taxpayer's credit again.
  - Given an outcome recorded twice, when the second is sent, then the answer is 409 with `payout_already_settled`.
- **Proves:** JL56.

### R4-1f · Refund verification | FIL-022, ACC-017 | Depends on R4-1a, A6b

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Consume Filing's `refund_claim_flagged`, open a verification task for the credit, and let a refund officer record the outcome with evidence under two-person approval. Releasing sends `refund_hold_released` to the ledger. Declining leaves the hold and rejects any claim on the credit. Outside scope is risk scoring, which is Release 5.

- **API:** `GET /api/v1/refund-verifications/{verification}`, `POST /api/v1/refund-verifications/{verification}/decision`.
- **Reasons:** 422 `evidence_required` at `/evidence_sha256`; 403 `maker_is_approver`.
- **Done when:**
  - Given a flagged credit, when a claim on it is submitted for approval, then the answer is 409 with `refund_hold_active`.
  - Given the verification released, when the claim is submitted again, then it proceeds.
- **Proves:** JL57.

### R4-1g · Refund age and delay interest | ACC-041 | Depends on R4-1b, A6j

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Start a clock when a claim is submitted complete. Days the claimant caused (awaiting documents) do not count. When the authority's days pass the pack limit, send `refund_interest_due` with the days of delay, and again at payout with the final count. Show each open claim's age. Outside scope is the interest arithmetic, which is the ledger's (A6j).

- **Done when:**
  - Given a claim 45 days old with 10 claimant days and a 30-day limit, when the daily check runs, then `refund_interest_due` is sent for 5 days.
  - Given a claim 25 days old, when the check runs, then nothing is sent.
  - Given the check run twice in a day, when the second finishes, then no second instruction is sent.
- **Proves:** JL57.

### R4-1h · Registry refund clearance | ACC-040, REG-039, REG-044, REG-049 | Depends on R4-1e

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Take the registry's refund clearance instruction, which is addressed to destination `accounting` today, by routing it to destination `refunds`, which already exists in the registry's closed set. Open a refund claim for the registration's credit with the case reference. When the claim is `disbursed`, confirm it to the registry through its refund settlement route so the deregistration or suspension case can complete. The routing change is in wiring and needs the registry's agreement. Outside scope is any change to the registry's gate.

- **Reasons:** refusal `account_unknown`.
- **Done when:**
  - Given a deregistration with a credit balance, when the registry sends its refund instruction, then a claim exists carrying the case reference.
  - Given that claim disbursed, when confirmed, then the registry's case shows the refund settled with the refund reference.
  - Given the instruction delivered twice, when handled, then one claim exists.
- **Proves:** JL56.

### R4-1i · Refund reads | ACC-047 | Depends on R4-1a

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Add a taxpayer's refund claims with their state, set-offs, residual, payout and age, visible to the taxpayer, an agent with a mandate action and officers. Outside scope is anything the ledger already shows.

- **API:** `GET /api/v1/taxpayers/{taxpayer_reference}/refund-claims`.
- **Reasons:** 403 `mandate_action_missing`.
- **Done when:**
  - Given a claim that was set off in part, when its owner reads it, then the claimed amount, each set-off and the residual are shown and they sum.
- **Proves:** JL55.

#### R4-2 · Instalment plans

### R4-2a · Schedule calculators (CE-06, CE-07) | ACC-029, ACC-019 | Depends on A0j

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Add a pure package with the two schedule functions. The annuity method gives equal instalments from principal, periodic rate and count. The equal-principal method gives equal capital and interest on the remaining balance. Both work in exact fractions, round each instalment once by pack policy, and make the last instalment's capital the principal less the capital of all the others. Property tests: capital always sums to the principal exactly, no instalment is negative, and a rate of zero gives equal capital. Outside scope is any storage.

- **Done when:**
  - Given 12,000.00 over 12 months at 1% a month by the annuity method, when computed, then the first eleven instalments are 1,066.19 and capital sums to exactly 12,000.00.
  - Given 12,000.00 over 12 months at 1% a month by equal principal, when computed, then capital is 1,000.00 each month and interest falls from 120.00 to 10.00.
  - Given any generated principal, rate and count, when computed, then capital sums to the principal with no remainder.
- **Proves:** JL53.

### R4-2b · Pack: plan policy | ACC-028, ACC-029, ACC-031 | Depends on R4-0a

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Add `payments.plans` to the pack: the minimum arrears, whether a down payment is required and its minimum share, the allowed methods, the longest term, the plan interest rate as a dated table, the grace days before a missed instalment counts, whether default terminates automatically, and the termination penalty. Outside scope is any behaviour.

- **Done when:**
  - Given a pack with an unknown method name, when it loads, then it fails and lists the allowed methods.
  - Given the reference pack, when loaded, then the floor is 1,000.00, both methods are allowed and the grace is 14 days.
- **Proves:** none. Pack only.

### R4-2c · Plan simulation and eligibility | ACC-028 | Depends on R4-2a, R4-2b, A6o

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Add a simulation that stores nothing: for an account, a term, a method and a down payment, it returns whether the taxpayer is eligible and the schedule. Eligible means collectable arrears on the account at or above the floor, no active plan on it, and no outstanding returns, asked of Filing through a port. Outside scope is saving a plan.

- **API:** `POST /api/v1/taxpayer-accounts/{account}/plan-simulations`.
- **Reasons:** 409 `arrears_below_plan_floor`; 409 `returns_outstanding`; 409 `plan_already_active`; 422 `term_too_long` at `/instalments`; 422 `method_not_allowed` at `/method`; 422 `down_payment_too_small` at `/down_payment`.
- **Done when:**
  - Given arrears of 800.00 and a floor of 1,000.00, when simulated, then the answer is 409 with `arrears_below_plan_floor`.
  - Given an outstanding return, when simulated, then the answer is 409 with `returns_outstanding` and names the obligation.
  - Given an eligible account, when simulated twice with the same inputs, then the schedules are identical.
- **Proves:** JL53.

### R4-2d · Plan request and approval | ACC-028, ACC-024 | Depends on R4-2c

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create `plan` and `plan_instalment`. Save a simulation as a request, which pins the schedule and the covered liabilities and amounts as they stood. Approve it through the approval evaluator with bands by amount and term. A rejection sends a notice with the reason. Outside scope is activation.

- **Data:** `payments.plan`, `payments.plan_instalment`.
- **Moves:** plan, none to `draft` to `pending_approval` to `awaiting_down_payment`, or to `rejected`.
- **API:** `POST /api/v1/taxpayer-accounts/{account}/plans`, `GET /api/v1/plans/{plan}`, `POST /api/v1/plans/{plan}/submission`, `POST /api/v1/plans/{plan}/decision`.
- **Reasons:** 403 `maker_is_approver`; 409 `plan_already_active`; 409 `invalid_state`.
- **Done when:**
  - Given an approved plan, when read, then its instalments equal the simulation it was saved from.
  - Given a plan approved by its maker, when attempted, then the answer is 403 with `maker_is_approver`.
- **Proves:** JL53.

### R4-2e · Down payment as instalment 1 | ACC-028, ACC-030 | Depends on R4-2d

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

An approved plan waits for its down payment. The taxpayer pays with the plan reference. When `payment_allocated` shows money for the plan at least equal to the down payment, the plan may activate. If none arrives within the pack's days, the approval lapses. Outside scope is taking the payment, which is receipt capture (10.6).

- **Moves:** plan, `awaiting_down_payment` to `active` (with R4-2f), or to `lapsed`.
- **Reasons:** 409 `down_payment_not_cleared`.
- **Done when:**
  - Given an approved plan with a down payment of 1,000.00, when 600.00 has arrived, then activation is refused with `down_payment_not_cleared`.
  - Given no payment within the pack's days, when the daily check runs, then the plan is `lapsed` and the taxpayer is told.
- **Proves:** JL53.

### R4-2f · Plan activation | ACC-030 | Depends on R4-2e, A6l, A6m

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

When the down payment has cleared, send `plan_activated` with the pinned covered amounts and the schedule, the down payment as instalment 1. On `plan_booked` the plan is `active` and holds the instalment liability references. If the ledger refuses because a covered amount changed, the plan returns to `draft` for a new simulation. Outside scope is the posting, which is the ledger's.

- **Moves:** plan, `awaiting_down_payment` to `active`, or back to `draft`.
- **Done when:**
  - Given a cleared down payment, when activated, then `plan_booked` arrives, the plan is `active` and instalment 1 is `settled`.
  - Given a covered liability paid off since approval, when activated, then the ledger refuses with `plan_cover_changed` and the plan is `draft` with the reason shown.
- **Proves:** JL53.

### R4-2g · Default detection | ACC-031 | Depends on R4-2f

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Track each instalment's settlement from `liability_settlement_changed`. A daily check finds instalments unsettled after their due date plus the pack grace. By the pack, a default either opens a termination for an officer to decide or terminates automatically. A reminder goes out before each due date. Outside scope is the termination posting.

- **Moves:** plan, `active` to `termination_pending`.
- **Done when:**
  - Given an instalment due on the 1st and a grace of 14 days, when unpaid on the 14th, then nothing happens, and on the 16th the plan is `termination_pending`.
  - Given the instalment paid on the 10th, when the check runs, then the plan stays `active`.
  - Given the check run twice in a day, when the second finishes, then one termination exists.
- **Proves:** JL54.

### R4-2h · Termination and acceleration | ACC-032 | Depends on R4-2g, A6n

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create `plan_termination`. Approving a termination sends `plan_terminated` with the pack's termination penalty if any. On `plan_unwound` the plan is `terminated` and records the accelerated amount. Rejecting it, or the taxpayer catching up before approval, returns the plan to `active`. Outside scope is the reversal and the accelerated debit, which are the ledger's.

- **Data:** `payments.plan_termination`.
- **Moves:** plan, `termination_pending` to `terminated` or back to `active`.
- **API:** `POST /api/v1/plans/{plan}/terminations`, `POST /api/v1/plan-terminations/{termination}/decision`.
- **Reasons:** 403 `maker_is_approver`; 409 `plan_not_active`.
- **Done when:**
  - Given a plan with eight unpaid instalments of 1,000.00 capital, when terminated, then the plan records an accelerated amount of 8,000.00 and the registry sees no active plan.
  - Given a termination pending and the arrears then paid, when the daily check runs, then the plan is `active` again.
- **Proves:** JL54.

### R4-2i · Plan notices | ACC-033 | Depends on R4-2d, R4-2h

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Publish approval, rejection, instalment reminder and termination notices through the notice mechanism that exists, each with the full schedule where it applies. The PRD's "Release 6 notification adapters" are not waited for. Outside scope are new delivery channels.

- **Done when:**
  - Given an approved plan, when the approval commits, then one approval notice exists with every instalment's date and amount.
  - Given an instalment due in the pack's reminder days, when the check runs twice, then one reminder exists.
- **Proves:** JL54.

### R4-2j · Plan completion and Enforcement events | ACC-031, ACC-032 | Depends on R4-2f, R4-2h

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

On `plan_settled` the plan is `completed`. Publish `plan_completed`, `plan_defaulted` and `plan_terminated` from the Payments source for Enforcement's case queues. Add the plan reads for the taxpayer and officers. Outside scope is what Enforcement does.

- **API:** `GET /api/v1/taxpayers/{taxpayer_reference}/plans`.
- **Done when:**
  - Given the last instalment paid, when `plan_settled` arrives, then the plan is `completed` and `plan_completed` is published once.
  - Given a terminated plan, when read, then the schedule, what was paid and the accelerated amount are shown.
- **Proves:** JL53.

#### R4-3 · Tourist refunds

### R4-3a · Tourist refund claim capture | ACC-042 | Depends on R4-0a

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create `tourist_claim`. An officer records a claim: passport number, departure details, each tax invoice with its seller's VAT registration and amounts, and the payout mode. The seller's registration is checked against the registry through a port. Passport data is protected and its reads are audited. Outside scope are the risk controls and payout.

- **Data:** `payments.tourist_claim`.
- **Moves:** tourist claim, none to `captured`.
- **API:** `POST /api/v1/tourist-claims`, `GET /api/v1/tourist-claims/{claim}`.
- **Reasons:** 422 `seller_not_registered` at `/invoices/0/seller_registration`; 422 `passport_required` at `/passport_number`; 422 `payout_mode_unknown` at `/payout_mode`.
- **Done when:**
  - Given an invoice from a seller with no VAT registration, when captured, then the answer is 422 with `seller_not_registered`.
  - Given a claim read by an officer, when the read completes, then a protected-read audit record exists.
- **Proves:** JL58.

### R4-3b · Bulk upload by registered agents | ACC-042 | Depends on R4-3a

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Create `tourist_claim_batch`. A registered refund agent uploads a CSV of claims. Each row is validated like a single claim and reported back by row with field-named reasons. Valid rows become claims. The same file uploaded twice creates nothing new. Outside scope is a partial retry of a file.

- **Data:** `payments.tourist_claim_batch`.
- **API:** `POST /api/v1/tourist-claim-batches`, `GET /api/v1/tourist-claim-batches/{batch}`.
- **Reasons:** 409 `batch_already_loaded`; 403 `agent_not_registered`; 422 `file_malformed` at `/file`.
- **Done when:**
  - Given a file of 100 rows with 3 bad, when uploaded, then 97 claims exist and the result lists the 3 rows with their reasons.
  - Given the same file again, when uploaded, then the answer is 409 with `batch_already_loaded`.
- **Proves:** JL58.

### R4-3c · Risk and leakage controls | ACC-043 | Depends on R4-3a

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Add `payments.touristRefunds` to the pack: the minimum spend per invoice, the departure window, the value above which goods must be inspected, and whether a local bank account may be paid. Check a captured claim against them. A high-value claim waits for an inspection result. A failed control rejects with its reason. Outside scope is the border system that confirms departure, which is a port with a test double.

- **Moves:** tourist claim, `captured` to `checked`, `inspection_required` or `rejected`.
- **Reasons:** 409 `spend_below_minimum`; 409 `departure_outside_window`; 409 `local_payout_not_allowed`; 409 `inspection_pending`.
- **Done when:**
  - Given an invoice below the minimum spend, when checked, then the claim is `rejected` with `spend_below_minimum`.
  - Given goods above the inspection value, when checked, then the claim is `inspection_required` and cannot be paid.
  - Given a pack that forbids local bank payout and a local account, when checked, then the claim is `rejected` with `local_payout_not_allowed`.
- **Proves:** JL59.

### R4-3d · Tourist refund payout | ACC-044, ACC-040 | Depends on R4-3c, A6k, R4-1d

- **Status:** provisional, Release 4. Do not dispatch as Release 3 work.

Pay a checked claim through the same payout channel as taxpayer refunds, by the claim's payout mode, and on confirmation send `tourist_refund_paid` to the ledger. Provisional and incomplete in the same way as R4-1d. Outside scope are card and cash payout integrations.

- **Moves:** tourist claim, `checked` to `paid`.
- **Reasons:** 409 `inspection_pending`; 409 `claim_already_paid`.
- **Done when:**
  - Given a checked claim of 240.00 confirmed as paid, when recorded, then the claim is `paid` and the ledger holds one tourist refund journal of 240.00.
  - Given a paid claim, when paid again, then the answer is 409 with `claim_already_paid`.
- **Proves:** JL59.

### 10.4 Optional early slice: thin payment capture (not scheduled)

**Not scheduled. Not Release 3 work.** The captain decided on 26 December that the ledger only consumes cleared-payment evidence and that the simulated sender stands in until Release 4 (S11). This slice is the alternative that was on the table: a thin Payments intake built straight after epic A3. It is kept here, complete enough to dispatch, in case real payment evidence is wanted before the full Release 4 plan exists. If it is ever taken, R4-Ca replaces R4-0a, and nothing in Release 3 changes, because the slice sends the same `payment_cleared` contract the simulated sender sends.

It depends on Release 3 through three things only: the Payments contract (A3a), the liability facts (A1o) and the allocation results (A3l).

### R4-Ca · Payments intake skeleton and sender takeover | ACC-009 | Depends on A3a

- **Status:** provisional, optional and not scheduled. Do not dispatch as Release 3 work.

Create `internal/payments` with schema `payments`, its own role, migration set, outbox source `urn:civiclevy:payments` and catalogue `api/asyncapi-payments.yaml`. Take the `payment_cleared` and `payment_problem_reported` builders over from the simulated sender and prove on shared fixtures that both build the same messages. Add `CIVICLEVY_PAYMENTS_MODE` with `simulated` and `real`. Outside scope is any capture.

- **Done when:**
  - Given the module, when the boundary test runs, then it imports no other module and no other module imports it except wiring.
  - Given the simulated sender's fixtures, when the real builders build the same messages, then they are equal.
  - Given mode `real`, when the simulated intake route is called, then it is refused.
- **Proves:** none. Groundwork.

### R4-Cb · Payment orders and payment reference numbers | ACC-009, FIL-040 | Depends on R4-Ca, A1o

- **Status:** provisional, optional and not scheduled. Do not dispatch as Release 3 work.

Consume `liability_settlement_changed` and keep one payment order per open liability: the amount open by component, the due date and a payment reference number with a check digit. A later event for the same liability replaces the order's amounts and keeps its number. A settled or void liability closes its order. Add the read a payer or a bank adapter uses to look an order up. Outside scope is taking money.

- **Data:** `payments.payment_order`.
- **API:** `GET /api/v1/payment-orders/{payment_reference}`, `GET /api/v1/taxpayer-accounts/{account}/payment-orders`.
- **Reasons:** 404 `not_found`; 422 `payment_reference_invalid` at `/payment_reference`.
- **Done when:**
  - Given a first return of 1,200.00, when its event is consumed, then one order exists for 1,200.00 with a reference whose check digit verifies.
  - Given an amendment to 900.00, when its event is consumed, then the same order shows 900.00 and the reference is unchanged.
  - Given events delivered out of order, when consumed, then the order follows the highest account revision.
  - Given a reference with a wrong check digit, when looked up, then the answer is 422 with `payment_reference_invalid`.
- **Proves:** JL60.

### R4-Cc · Record a cleared payment by channel | ACC-009 | Depends on R4-Cb

- **Status:** provisional, optional and not scheduled. Do not dispatch as Release 3 work.

Let a cashier or a bank adapter record a payment for one of the six channels (bank transfer, real-time gross settlement, mobile money, card, cheque, cash) with its bank day, amount, bank reference and payment reference number. A payment is recorded `pending` or `cleared`. Only a cleared payment publishes `payment_cleared`, once. The same channel and bank reference with different content is refused. A reference that matches no order is still sent on, so the ledger holds the money in suspense. Outside scope are bank files and card rails.

- **Data:** `payments.payment`.
- **Moves:** payment, `pending` to `cleared` or `rejected`.
- **Events:** `payment_cleared` v1.
- **API:** `POST /api/v1/payments`, `GET /api/v1/payments/{payment}`, `POST /api/v1/payments/{payment}/clearance`.
- **Reasons:** 409 `payment_reference_conflict`; 422 `channel_unknown` at `/channel`; 422 `amount_invalid` at `/amount`; 422 `value_day_in_future` at `/value_on`.
- **Done when:**
  - Given a pending payment, when read by the ledger's intake, then nothing has been published.
  - Given that payment cleared, when it commits, then one `payment_cleared` exists and a second clearance returns the first result.
  - Given the same channel and bank reference with another amount, when recorded, then the answer is 409 with `payment_reference_conflict`.
  - Given a payment reference that matches no order, when cleared, then `payment_cleared` is published and the ledger answers `payment_held_in_suspense`.
- **Proves:** JL60, JL33.

### R4-Cd · Receipt to the payer | ACC-009 | Depends on R4-Cc, A3l

- **Status:** provisional, optional and not scheduled. Do not dispatch as Release 3 work.

Consume `payment_allocated` and `payment_held_in_suspense` and give each cleared payment one receipt: its number, channel, bank day, amount, payment reference number and where the ledger applied it. The receipt is readable as soon as the ledger has answered. Money in suspense gets a receipt that says it is unallocated and names no taxpayer account. Outside scope is delivery by post or message.

- **API:** `GET /api/v1/payments/{payment}/receipt`.
- **Reasons:** 409 `receipt_not_ready`.
- **Done when:**
  - Given six cleared payments on six channels, when the ledger has answered each, then six receipts exist, one per payment, each with its allocations.
  - Given a payment the ledger has not answered yet, when its receipt is asked for, then the answer is 409 with `receipt_not_ready`.
  - Given a payment held in suspense, when its receipt is read, then it shows the amount as unallocated and no account.
- **Proves:** JL60, JL33.

### R4-Ce · Report a problem instrument | ACC-036 | Depends on R4-Cc, A5o

- **Status:** provisional, optional and not scheduled. Do not dispatch as Release 3 work.

Let a cashier report a cleared payment as dishonoured, unclaimed, written back or fraudulent, with the source party and bank evidence, and publish `payment_problem_reported`. The ledger opens the problem payment and does the rest (A5o to A5q). Consume `payment_reversed` and mark the payment. Outside scope is the cheque register.

- **Moves:** payment, `cleared` to `problem_reported`, `problem_reported` to `reversed`.
- **Events:** `payment_problem_reported` v1.
- **Reasons:** 422 `source_party_required` at `/source_party`; 409 `payment_not_cleared`.
- **Done when:**
  - Given a cleared cheque payment, when reported as dishonoured with the taxpayer as source party, then one `payment_problem_reported` exists and the ledger shows a problem payment `reported`.
  - Given a report with no source party, when sent, then the answer is 422 with `source_party_required` at `/source_party`.
  - Given `payment_reversed` from the ledger, when consumed, then the payment is `reversed` and its receipt says so.
- **Proves:** JL60, JL40.

### R4-Cf · Switch a deployment from the simulated sender | Cutover | Depends on R4-Cd, R4-Ce

- **Status:** provisional, optional and not scheduled. Do not dispatch as Release 3 work.

Make the switch safe. In mode `real` the simulated intake route is refused and Payments is the only source of `urn:civiclevy:payments` messages. A payment reference the simulated sender already used cannot be reused with different content, because the ledger's identity is the source and reference. Add the journey that runs both senders against the ledger with the same evidence and compares the results. Write the steps in `docs/payments.md`. Outside scope is removing the simulated sender, which stays as a test double.

- **Done when:**
  - Given the same six payments sent by the simulated sender and by the module in two fresh databases, when both runs end, then receipts, allocations and balances are equal.
  - Given mode `real`, when a message arrives on the simulated route, then it is refused and nothing posts.
  - Given a deployment switched to `real`, when the registry's balance gate reads the ledger, then payments captured after the switch are reflected in the balance.
- **Proves:** JL60.

### 10.5 Order within the provisional section

R4-0a first. Then three lanes that do not touch each other's tables: refunds (R4-1a to R4-1i), plans (R4-2a to R4-2j) and tourist refunds (R4-3a to R4-3d). R4-2a is pure and can be built any time after A0j. R4-1d is shared by R4-3d. None of it can start before A6c, and each lane's first real journey needs the A6 item named in its Depends line. The optional slice of section 10.4 is separate from all three lanes and needs only A3a, A1o and A3l.

### 10.6 What Release 4 needs that is not planned here

| Not planned | Why | Ledger PRD |
| --- | --- | --- |
| Receipt capture by channel (transfer, mobile money, card, cheque, cash) and the receipt given to the payer | No Release 4 PRD. The captain chose the simulated sender until then (S11). Section 10.4 holds a thin version, not scheduled | ACC-009 |
| Payment reference numbers and the payment order after ledger commit | Parked by Filing until a Payments contract exists (FR D24). Accounting publishes `liability_settlement_changed` for it (A1o). Section 10.4 holds a thin version | ACC-009, FIL-040 |
| The cheque register and the lifecycle of an instrument | Payments. The ledger effects are built (A5o to A5q, A6i) | ACC-036 |
| Payment files to the bank and direct rails | No Release 4 PRD | ACC-040 |
| Turning bank statement lines into payment evidence | Payments (D22). Accounting reconciles its cash lines to the statement (A7g to A7l) | ACC-053 |
| Card and cash payout for tourist refunds, and the border departure check | No Release 4 PRD | ACC-042, ACC-043 |

## 11. Journeys

Each journey is to be proved end to end through the API, with the simulated senders standing in for modules that do not exist. Not every journey reaches that level yet (see [the journey test index](journey-test-index.md)). 53 journeys belong to Release 3 and 8 to the provisional Release 4 section. [The ledger journey list](journeys-ledger-v1.md) gives the purpose of each, what changed from the two testing plans, and the traceability from every requirement. The step by step scripts are the testing plans' (the original ledger test plan for JL1 to JL30 and its v1.2 addendum for JL31 to JL60), read with the changes listed in [section 1 of the journey list](journeys-ledger-v1.md#1-how-to-read-the-testing-plans-scripts).

Release 3 journeys were planned to run as `TestAccountingJLnn`, and provisional ones as `TestPaymentsJLnn`. No test uses those prefixes. [The journey test index](journey-test-index.md) names the tests that exist and the level each journey reaches.

| Journey | Title | Release | Items |
| --- | --- | --- | --- |
| JL1 | Open the correct account only once | Release 3 | A1a, A1u |
| JL2 | Post a debit, a credit and a nil version | Release 3 | A1b, A1g, A1h, A1i, A1l |
| JL3 | Recover without paying or notifying twice | Release 3 | A1e, A1f, A1i, A1x |
| JL4 | Replace a partly paid return, then cancel and restore | Release 3 | A1j, A1x, A3g |
| JL5 | Replace a deemed or provisional amount and its charges | Release 3 | A1j, A4j |
| JL6 | Allocate partial payments, settle an order and keep the excess | Release 3 | A1o, A3b, A3c, A3e, A3k, A3l |
| JL7 | Age and clear a suspense receipt using the original bank day | Release 3 | A3i, A5e |
| JL8 | A cleared payment bounces | Release 3 | A4j, A5p |
| JL9 | Keep advance credits in their year | Release 3 | A3j |
| JL10 | Charge lateness once on the correct dates | Release 3 | A4a, A4c, A4d, A4e, A4n, A4o |
| JL11 | Run daily interest over a rate change, grace and cap | Release 3 | A4a, A4b, A4f, A4g, A4h, A4i |
| JL12 | Correct ninety charged days across closed months | Release 3 | A1k, A4j |
| JL13 | Freeze one tax and still open a non-filer case | Release 3 | A4k, A4l, A8s |
| JL14 | Separate audit debt, disputed principal and a deposit | Release 3 | A3f, A4m |
| JL15 | Honour an instalment plan, then default or waive | Release 3 | A5j, A6l, A6m, A6n |
| JL16 | Carry a credit and protect a held claim | Release 3 | A1h, A1v, A6a, A6b |
| JL17 | Offset all collectible arrears before a single net refund | Release 3 | A6e, A6f, A6g |
| JL18 | Pay delay interest only for eligible days | Release 3 | A6j, A6p |
| JL19 | Report impairment without erasing legal debt | Release 3 | A5k, A8i |
| JL20 | Make, reject, approve and correct a manual journal | Release 3 | A5a, A5c, A5f, A5g, A5h |
| JL21 | Reconcile Treasury cash and trace a missing sweep | Release 3 | A7j, A7k, A7m |
| JL22 | Seal November, correct later and control any reopening | Release 3 | A8a, A8b, A8c, A8e, A8f |
| JL23 | Reproduce both the old statement and the corrected basis | Release 3 | A1m |
| JL24 | Explain the balance behind a clearance decision and verify a signed statement | Release 3 | A8q |
| JL25 | Give suspension and transfer the correct balance | Release 3 | A1q, A1r, A1s, A1t, A2f, A6o |
| JL26 | Deregister only after business confirmation | Release 3 | A1t |
| JL27 | Race two writers and recover the original reply | Release 3 | A1e, A1v, A1w |
| JL28 | Translate a foreign currency receipt and post the exchange difference | Release 3 | A7n |
| JL29 | Recompute the reported indicators from known movements | Release 3 | A6p, A8d, A8r, A8s |
| JL30 | Resume work after a crash and reconstruct every balance | Release 3 | A0m, A1c, A1w, A4i, A8c, A8f |
| JL31 | Find a posting leaf and resolve its rule | Release 3 | A0g, A1d, A7a |
| JL32 | Commit one entry to both views or to neither | Release 3 | A1b, A1d, A1o, A3l |
| JL33 | Issue six receipts and route uncertain cash | Release 3 | A3b, A3f, A3i, A3k, R4-Cc, R4-Cd |
| JL34 | Clear in four tiers and stop the next sweep | Release 3 | A3c, A3d, A3h, A5f |
| JL35 | Calculate CE-01 through CE-05 at one cutoff | Release 3 | A1p, A1q, A4o, A6a, A8d |
| JL36 | Assess four penalty kinds and remit once | Release 3 | A4c, A4e, A5i, A5j |
| JL37 | Send a journal back and preserve a gapless series | Release 3 | A5a, A5b, A5c, A5d, A5h |
| JL38 | Write debt off the books and reinstate it lawfully | Release 3 | A5k, A5l |
| JL39 | Grant at most two payment extensions | Release 3 | A5m, A5n |
| JL40 | Attribute and resolve problem cheques | Release 3 | A5o, A5p, A5q, A6i, R4-Ce |
| JL41 | Reserve credit, post one NP child and release only the residual | Release 3 | A1v, A6d, A6e, A6f, A6g, A6h, A6i |
| JL42 | Post activation, service and acceleration of an approved plan | Release 3 | A6l, A6m, A6n, A6o |
| JL43 | Book authorised delay interest and tourist refunds | Release 3 | A6j, A6k |
| JL44 | Deliver an interim and a consolidated statement | Release 3 | A1m, A8o, A8p, A8q |
| JL45 | Post private ledger vouchers and expand cash lines | Release 3 | A7b, A7e, A7f |
| JL46 | Follow twelve months from GL to source | Release 3 | A7c, A7d |
| JL47 | Ingest three ISO 20022 feeds and CSV once | Release 3 | A7g, A7h, A7i |
| JL48 | Match four streams and approve the weekly bank reconciliation | Release 3 | A7j, A7k, A7l, A7m |
| JL49 | Close the fiscal year in guarded stages | Release 3 | A8b, A8g, A8h |
| JL50 | Reconstruct the three IPSAS statements | Release 3 | A8j, A8k, A8l |
| JL51 | Revise a budget with a traceable approval | Release 3 | A8m |
| JL52 | Explain a budget variance using cash evidence | Release 3 | A8n |
| JL53 | Simulate both plan methods, approve and complete | Release 4 (provisional) | R4-2a, R4-2c, R4-2d, R4-2e, R4-2f, R4-2j |
| JL54 | Review a missed instalment and accelerate once | Release 4 (provisional) | R4-2g, R4-2h, R4-2i |
| JL55 | Carry small credits and complete the mandatory set-off cascade | Release 4 (provisional) | R4-1a, R4-1b, R4-1c, R4-1i |
| JL56 | Send one net pain.001 and reconcile its outcome | Release 4 (provisional) | R4-1d, R4-1e, R4-1h |
| JL57 | Start, pause and stop the refund clocks | Release 4 (provisional) | R4-1f, R4-1g |
| JL58 | Capture tourist VAT claims at a desk and by agent CSV | Release 4 (provisional) | R4-3a, R4-3b |
| JL59 | Inspect high-value goods and settle each tourist rail | Release 4 (provisional) | R4-3c, R4-3d |
| JL60 | Match a payment order and notify the correct owners | Release 4 (provisional) | R4-Cb, R4-Cc, R4-Cd, R4-Ce, R4-Cf |
| JL61 | Cut over from the simulation with a handoff in flight | Release 3 | A2a, A2b, A2c, A2d, A2e, A2g, A2h |

## 12. Order of work

### 12.1 Epics and increments

| Epic | Subject | Items | Checks |
| --- | --- | --- | --- |
| A0 | Groundwork | 14 | 44 |
| A1 | Walking skeleton: a filed return becomes a balance | 24 | 76 |
| A2 | Cutover from the simulation | 8 | 26 |
| A3 | Money in: payments, allocation, suspense | 12 | 32 |
| A4 | Time passes: penalties and interest | 15 | 44 |
| A5 | Officer journals: makers and checkers | 17 | 53 |
| A6 | The ledger side of refunds, set-off and plans | 16 | 47 |
| A7 | General ledger and treasury | 14 | 43 |
| A8 | Close and reporting | 19 | 51 |
| **Release 3** | | **139** | **416** |
| Section 10 | Release 4 (provisional, incomplete), of which 6 are the optional slice | 30 | 76 |

Checks are the Given, When, Then cases under Done when. Each becomes at least one automated test.

| Increment | Epics | Items | What works when it ships |
| --- | --- | --- | --- |
| 1. Real journal behind Filing | A0, A1, A2 | 46 | Every return Filing posts lands in a balanced, append-only, chained journal. Amendments, cancellations, restores and deemed replacements net in one step. A taxpayer, an agent and an officer can read an account and a statement as it stood on any past day. The registry's gates can be answered from the journal. The real receiver is the default and the simulation's records are kept. **This is the first usable increment.** It shows what is assessed, not what is paid, so the registry keeps its own balance source until increment 2 is live in a deployment |
| 2. Money in | A3 | 12 | Payment evidence becomes credit and clears debt in the pack order. Overpayments wait as credit. Unidentified money waits in suspense. Balances are now true wherever payment evidence arrives, and the registry's balance source can be switched for that deployment |
| 3. Time passes | A4 | 15 | Late-filing and late-payment penalties, interest, restatement after a backdated change, holds that stop charges |
| 4. Officer journals | A5 | 17 | Numbered, checked journals for reallocation, adjustment, reversal, penalties, waivers, write-off and reinstatement. Suspense clearance. Payment extensions. Problem payments |
| 5. General ledger and treasury | A7 | 14 | Chart, vouchers, ledger inquiry, cash journals, bank statements, reconciliation, foreign receipts |
| 6. Close and reporting | A8 | 19 | Month and year close, impairment, financial statements, budgets, consolidated and signed statements, arrears reports and escalation |
| 7. Ledger side of refunds and plans | A6 | 16 | Everything Release 4 needs from the ledger, proved with the simulated sender. Held until last because its contract leans on Release 4's shape (D50). It can start any time after increment 4 if the Release 4 plan arrives sooner |

Release 4 (Payments & Refunds) needs increment 7 before its refund and plan work can be proved against the real ledger. Its optional payment capture slice (section 10.4) needs only increment 2.

### 12.2 Critical path

The longest chain of dependencies in Release 3 has 23 items. No amount of parallel work makes Release 3 shorter than this chain.

| Step | Item | Title |
| --- | --- | --- |
| 1 | A0a | Adopt the PRD and record the Accounting model as ADR 0007 |
| 2 | A0e | Module skeleton and schema takeover |
| 3 | A0g | Pack: chart of accounts and posting rules |
| 4 | A1a | Accounts and chart tables |
| 5 | A1b | Journal tables and database guards |
| 6 | A1c | Account hash chain |
| 7 | A1d | Posting service: one balanced journal |
| 8 | A1e | Posting identity: replay and conflict |
| 9 | A1f | Handoff intake and validation |
| 10 | A1g | Assessed liability posting |
| 11 | A1h | Credit assessment posting |
| 12 | A3b | Receipt intake |
| 13 | A7e | Bank accounts and cash journals |
| 14 | A7g | Bank statement intake: CSV |
| 15 | A7j | Automatic matching |
| 16 | A7k | Manual matching and exceptions |
| 17 | A7l | Bank reconciliation statement approval |
| 18 | A8e | Month close and seal |
| 19 | A8g | Fiscal year close: pre-close and adjusting entries |
| 20 | A8h | Fiscal year close: closing entries and lock |
| 21 | A8j | Statement of financial performance |
| 22 | A8k | Statement of financial position |
| 23 | A8l | Cash flow statement |

The first usable increment (46 items) has a longest chain of 20:

| Step | Item | Title |
| --- | --- | --- |
| 1 | A0a | Adopt the PRD and record the Accounting model as ADR 0007 |
| 2 | A0e | Module skeleton and schema takeover |
| 3 | A0g | Pack: chart of accounts and posting rules |
| 4 | A1a | Accounts and chart tables |
| 5 | A1b | Journal tables and database guards |
| 6 | A1c | Account hash chain |
| 7 | A1d | Posting service: one balanced journal |
| 8 | A1e | Posting identity: replay and conflict |
| 9 | A1f | Handoff intake and validation |
| 10 | A1g | Assessed liability posting |
| 11 | A1h | Credit assessment posting |
| 12 | A1p | Balance functions (CE-01 to CE-04) |
| 13 | A1q | Balance snapshot query |
| 14 | A1w | Prove the ADR 0004 invariants on synthetic journals |
| 15 | A2b | Accounting mode switch |
| 16 | A2c | History port and import job |
| 17 | A2d | Import check and report |
| 18 | A2e | Start gate and readiness |
| 19 | A2g | Real by default, simulation kept as evidence and as a test double |
| 20 | A2h | Cutover journey, the refusal to go back, and the runbook |

With epic A6 held back, the longest chain in the rest of Release 3 has 23 items and ends at A8l.

### 12.3 Waves

An item is in the first wave where all its dependencies have merged. Waves are a lower bound on elapsed time, not a schedule: the widest wave has 19 items, and section 12.5 limits how many of them can be open at once.

| Wave | Items that can start once the wave before has merged | Count |
| --- | --- | --- |
| 1 | A0a, A0b, A0j | 3 |
| 2 | A0c, A0e, A4f | 3 |
| 3 | A0d, A0f, A0g, A0h, A0i, A0k, A0m, A3c, A4g | 9 |
| 4 | A0l, A0n, A1a, A3a, A3d, A4c, A4h, A6e | 8 |
| 5 | A1b, A1u, A6c, A7a | 4 |
| 6 | A1c, A6k | 2 |
| 7 | A1d | 1 |
| 8 | A1e, A1n, A5a, A7c, A8a | 5 |
| 9 | A1f, A5b, A5c, A7d, A8b | 5 |
| 10 | A1g, A5g, A7b, A8m | 4 |
| 11 | A1h, A1i, A1k, A1l, A1o, A4a, A8n | 7 |
| 12 | A1j, A1m, A1p, A1v, A3b, A4o, A5i, A5j, A5m | 9 |
| 13 | A1q, A1x, A2a, A3e, A3i, A4d, A5h, A5o, A7e, A7n, A8o | 11 |
| 14 | A1r, A1w, A3f, A3g, A3h, A3j, A3k, A3l, A4b, A5e, A5f, A5k, A6a, A6l, A7f, A7g, A8c, A8d, A8p | 19 |
| 15 | A1s, A1t, A2b, A2f, A4e, A5d, A5l, A5p, A6m, A7h, A7j, A8i, A8q, A8r | 14 |
| 16 | A2c, A4i, A5q, A6n, A6o, A7i, A7k | 7 |
| 17 | A2d, A4j, A4k, A4n, A7l, A8s | 6 |
| 18 | A2e, A4l, A4m, A5n, A6b, A7m, A8e | 7 |
| 19 | A2g, A6d, A8f, A8g | 4 |
| 20 | A2h, A6f, A8h | 3 |
| 21 | A6g, A8j | 2 |
| 22 | A6h, A6j, A8k | 3 |
| 23 | A6i, A6p, A8l | 3 |

The first usable increment is complete at the end of wave 20.

### 12.4 Lanes

Lanes group items that touch the same code. Work inside a lane is mostly serial. Lanes run beside each other once their starting items have merged.

| Lane | Items | Starts after | Touches |
| --- | --- | --- | --- |
| CI time | A0b, A0c, A0d | Nothing | The workflow, the test database template, the end to end harness |
| Documents, skeleton, catalogue | A0a, A0e, A0f | Nothing | Docs, the module skeleton, the event catalogue |
| Pack | A0g, A0h, A0j, then each pack item (A3d, A4c, A4h) | A0e | The reference pack, one section per item |
| Views and jobs | A0k, A0l, A0m, A0n | A0e, A0d | The registration view, the job runner, the test kit |
| Journal core | A1a to A1e | A0g, A0i, A0n | The posting service. One item at a time |
| Filing handoff | A1f to A1k, A1x | A1e | The handoff handlers and Filing's edge cases |
| Reads and the registry | A1l to A1v | A1g | Reads, events, balance functions, the adapter and its callers |
| Cutover | A1w, then A2a to A2h | A1j, A1q, A1v | Wiring and the import |
| Money in | A3a to A3l | Increment 1 | Receipts, allocation, suspense |
| Charges | A4a to A4o | A1g, and A3e for the timeline | Charge functions (pure, any time after A0j) and the nightly job |
| Officer journals | A5a to A5q | A1d, A0h | Requests, votes, voucher numbers, each journal kind |
| General ledger and treasury | A7a to A7n | A1a for the chart, A5c for vouchers, A3b for cash | Vouchers, inquiry, bank files (pure parsers any time), matching |
| Close and reporting | A8a to A8s | A1d for periods, A7c for the trial balance | Periods, seals, statements, budgets, reports |
| Ledger side of refunds and plans | A6a to A6p | A3a, A3e, A4k, A5b | Reservations, set-off, payables, plan postings. Separable (D50) |

Three to four lanes are open at once in the first increment (CI time, pack, views and jobs, then journal core). After the cutover, money in, charges and officer journals overlap, with the general ledger lane beside them. Pure packages (`calc`, `allocation`, `charge`, `bankfile`) can be written ahead of the items that post their results.

### 12.5 Where parallel work collides

| Shared thing | Items that touch it | Rule |
| --- | --- | --- |
| Migration numbers in `internal/accounting/migrations` | Every item with a Data line | Take the next number at merge time. Rebase, never renumber a merged file |
| `api/openapi.yaml` and its drift test | Every item with an API line | One path block per item, merged in id order when two are open |
| `api/asyncapi-accounting.yaml` | Every item with an Events line | The same |
| `republic-of-example.json` | A0g, A0h, and each pack item | One section per item. Two items never edit the same section |
| The movement kind register | A0i and every handler | Add a row. Never edit another kind's row |
| The posting service | A1d, A1e, then A1n, A1o, A4j, A8a | These six change it. Everything else calls it |
| `internal/wiring/delivery.go` | A0k, A1u, A2b, A3a, A4l, A4m | Each adds one subscription. Merge in order |
| `job_run` kinds | A0m and every job item | Add a kind. Never change another kind's handler |
| `.github/workflows/ci.yml` | A0b, A0e | A0b adds one step. A0e adds one package pattern. Nothing else edits the workflow |
| The test kit and its fold | A0n, A1b, A1w | Later epics add generators beside the kit and do not change the fold |
| The simulated Payments sender | A3a, A6c | A6c only adds messages |
| Section 3 and section 4.3 of this file | Any item that adds a state or a kind | Edited in the same pull request (Precedence 4 and 5) |

### 12.6 Time budget

CI is one job with a 10 minute limit (`.github/workflows/ci.yml:19`). Measured on main on 26 December: of the last eleven runs, eight succeeded in 468 to 547 seconds (median 480) and three were cancelled at the limit. The testing plan measured one run at 540 seconds: tests 327, Sonar 99, everything else 114. There is no room for the ledger until time is recovered, which is why A0b to A0d come first (D43).

| Budget | Figure | Basis |
| --- | --- | --- |
| Test step before any ledger test | 230 seconds | The target of A0d, from the testing plan |
| Release 3 ledger tests in total | 45 seconds more | Pure and guard tests 5, handler and event tests 8, database and job tests 15, journeys 17 |
| Provisional Release 4 tests | 15 seconds more, later | The testing plan |
| Pure packages (`calc`, `allocation`, `charge`, `bankfile`) | 10 seconds each | No database. Property tests run a fixed, seeded number of cases |
| One API journey | 2.0 seconds locally | Filing's budget |
| A journey that needs the charges job or the sweep | 3.0 seconds locally | One job run with an injected clock |
| New browser tests | None | APIs first (S4) |

Trip wires, written into `docs/ci-budget.md` by A0b: a median of 480 seconds over the last ten successful runs on main, or any run of 540 seconds, starts recovery work before the next ledger item merges. A run of 570 seconds or a timeout is investigated at once. Coverage stays at 85% per package with `./internal/accounting/...` added to the gate (A0e), and Sonar stays at zero issues. Nothing is sharded and no check is skipped.

## 13. Traceability

Every version 1.2 requirement, with the Release 3 items and the provisional Release 4 items that implement it and the journeys that prove it. A0a adopts the whole catalogue and is left out of the lists.

| ACC | Requirement | Release 3 items | Release 4 items (provisional) | Journeys | Where | Note |
| --- | --- | --- | --- | --- | --- | --- |
| ACC-001 | Taxpayer account provisioning | A0k, A0l, A1a, A1u | none | JL1 | Release 3 | Also opens at first posting (D9) |
| ACC-002 | Append-only ledger store | A1b, A1c, A1w, A8e, A8f | none | JL2, JL22, JL27, JL30, JL32 | Release 3 | Chain per account (D11) |
| ACC-003 | Balanced double entry | A0j, A1b, A1d, A1w | none | JL2, JL27, JL30, JL31, JL32 | Release 3 | Integer minor units (D4) |
| ACC-004 | Effective and posting dates | A1d, A1k, A4b, A8a | none | JL11, JL12, JL22, JL31, JL32 | Release 3 | D6, D7 |
| ACC-005 | Idempotent event ingestion | A0f, A0i, A1e, A1f, A1g, A1h, A1i, A1n, A1o, A1w, A2a, A2c, A2d, A3a, A3b, A3l, A6c | none | JL2, JL3, JL6, JL16, JL27, JL30, JL32, JL33, JL61 | Release 3 | Key is source, kind and business reference (ADR 0004) |
| ACC-006 | Liability component tagging | A0g, A1b, A1g, A3j, A6l | none | JL2, JL9, JL15, JL31, JL32, JL42 | Release 3 | `DUTIES` parked with Filing's ad hoc duty returns |
| ACC-007 | Multi-currency translation | A7n | none | JL28 | Release 3 | Foreign receipts only (D33) |
| ACC-008 | Period-end balance snapshots | A0m, A6p, A7c, A8c, A8d, A8r, A8s | none | JL13, JL18, JL22, JL29, JL30, JL35, JL46 | Release 3 | Never read for clearance (D21) |
| ACC-009 | Multi-channel receipt capture | A1o, A3a, A3b, A3f, A3j, A3k | R4-Ca, R4-Cb, R4-Cc, R4-Cd | JL6, JL9, JL14, JL32, JL33, JL60 (provisional) | Release 3, completed in Release 4 | Ledger side only. Capture is Release 4 (S11). A thin version is the optional slice of section 10.4 |
| ACC-010 | Configurable waterfall | A3c, A3d, A3e, A3f, A6m | none | JL6, JL14, JL15, JL33, JL34, JL42 | Release 3 | Typed pack table |
| ACC-011 | Unallocated receipts in suspense | A3i, A5e | none | JL7, JL33 | Release 3 |  |
| ACC-012 | Four-tier automatic reconciliation | A3c, A3d, A3h | none | JL6, JL34 | Release 3 |  |
| ACC-013 | Prevent repeated reallocation | A3h, A5f | none | JL20, JL34 | Release 3 |  |
| ACC-014 | Partial clearing and remaining principal | A3c, A3e, A3g | none | JL4, JL6, JL34 | Release 3 |  |
| ACC-015 | Statutory interest | A4a, A4b, A4f, A4g, A4h, A4i, A4j, A6j | none | JL5, JL8, JL10, JL11, JL12, JL18, JL30, JL43 | Release 3 |  |
| ACC-016 | Automated penalty posting | A4a, A4c, A4d, A4e, A4i, A4n, A5i | none | JL10, JL11, JL30, JL36 | Release 3 |  |
| ACC-017 | Interest and penalty suspension | A4k, A4l, A4m, A5n, A6b, A6o | R4-1f | JL13, JL14, JL16, JL25, JL39, JL42, JL57 (provisional) | Release 3, completed in Release 4 | Relief holds added from the built contract |
| ACC-018 | Waivers and remissions | A5j | none | JL15, JL36 | Release 3 |  |
| ACC-019 | Calculation entities CE-01 to CE-07 | A0j, A1p, A3c, A4c, A4f, A4g, A6a, A6e | R4-2a | JL6, JL10, JL11, JL16, JL17, JL34, JL35, JL36, JL41, JL53 (provisional) | Release 3, completed in Release 4 | CE-06 and CE-07 belong to plans |
| ACC-020 | Refundable net credit calculation | A1h, A1v, A6a | none | JL2, JL16, JL27, JL35, JL41 | Release 3 |  |
| ACC-021 | Seven journal categories | A5a, A5f, A5g, A5h, A5i, A5j, A5k, A6f | R4-1b | JL15, JL17, JL19, JL20, JL34, JL36, JL37, JL38, JL41, JL55 (provisional) | Release 3, completed in Release 4 | The refund category is Release 4 |
| ACC-022 | Voucher numbering | A5b | none | JL37 | Release 3 |  |
| ACC-023 | One open journal per taxpayer | A1v, A5d, A6d | none | JL16, JL27, JL37, JL41 | Release 3 |  |
| ACC-024 | Maker-checker approval and send-back | A0h, A5a, A5c | R4-1b, R4-2d | JL20, JL37, JL53 (provisional), JL55 (provisional) | Release 3, completed in Release 4 |  |
| ACC-025 | Reversal pairs | A0i, A1j, A1w, A3g, A5h, A5p, A6f, A6i, A6n | none | JL4, JL5, JL8, JL15, JL17, JL20, JL27, JL30, JL37, JL40, JL41, JL42 | Release 3 |  |
| ACC-026 | Write-off tiers and non-extinction | A5k | none | JL19, JL38 | Release 3 |  |
| ACC-027 | Write-back and reinstatement | A5l | none | JL38 | Release 3 |  |
| ACC-028 | Plan eligibility and floor | none | R4-2b, R4-2c, R4-2d, R4-2e | JL53 (provisional) | Release 4 | Release 4 |
| ACC-029 | Dual amortisation methods | none | R4-2a, R4-2b | JL53 (provisional) | Release 4 | Release 4 |
| ACC-030 | Plan activation accounting | A6l, A6m | R4-2e, R4-2f | JL15, JL42, JL53 (provisional) | Release 3, completed in Release 4 | Posting in Release 3, decision in Release 4 |
| ACC-031 | Automated default detection | A6o | R4-2b, R4-2g, R4-2j | JL25, JL42, JL53 (provisional), JL54 (provisional) | Release 3, completed in Release 4 | Facts in Release 3, watching in Release 4 |
| ACC-032 | Plan termination and acceleration | A6n | R4-2h, R4-2j | JL15, JL42, JL53 (provisional), JL54 (provisional) | Release 3, completed in Release 4 |  |
| ACC-033 | Statutory plan notices | none | R4-2i | JL54 (provisional) | Release 4 | Release 4 |
| ACC-034 | Bounded due-date extensions | A1k, A5m | none | JL12, JL39 | Release 3 | Payment extension, distinct from Filing's (D29) |
| ACC-035 | Effect of payment extensions on accrual | A5n | none | JL39 | Release 3 |  |
| ACC-036 | Problem cheque lifecycle | A5o, A5q, A6i | R4-1e, R4-Ce | JL40, JL41, JL56 (provisional), JL60 (provisional) | Release 3, completed in Release 4 | The cheque register itself is Release 4, not yet planned |
| ACC-037 | Dishonour reversal and penalty | A4j, A5p, A5q | none | JL5, JL8, JL12, JL40 | Release 3 |  |
| ACC-038 | Refund eligibility and de minimis | A6d | R4-1a | JL41, JL55 (provisional) | Release 3, completed in Release 4 | Release 4, with the reservation in Release 3 |
| ACC-039 | Mandatory cross-tax set-off | A6e, A6f | R4-1c | JL17, JL41, JL55 (provisional) | Release 3, completed in Release 4 | The set-off is Release 3 |
| ACC-040 | Net residual disbursement | A6g, A6h, A6i | R4-1d, R4-1e, R4-1h, R4-3d | JL17, JL40, JL41, JL56 (provisional), JL59 (provisional) | Release 3, completed in Release 4 | Rails not yet planned |
| ACC-041 | Refund processing time and delay interest | A6j, A6p | R4-1g | JL18, JL29, JL43, JL57 (provisional) | Release 3, completed in Release 4 | The posting and the age report are Release 3. The clock is Release 4 |
| ACC-042 | Tourist refund capture | none | R4-3a, R4-3b | JL58 (provisional) | Release 4 | Release 4 |
| ACC-043 | Tourist refund risk controls | none | R4-3c | JL59 (provisional) | Release 4 | Release 4 |
| ACC-044 | Tourist refund posting to the general ledger | A6k | R4-3d | JL43, JL59 (provisional) | Release 3, completed in Release 4 |  |
| ACC-045 | Interim and consolidated statements | A1m, A8o | none | JL23, JL44 | Release 3 |  |
| ACC-046 | Statement delivery and verifiable proof | A8p, A8q | none | JL24, JL44 | Release 3 |  |
| ACC-047 | Running balance API | A0h, A0k, A1l, A1p, A1q, A3k, A4o, A6a | R4-1i | JL2, JL6, JL10, JL16, JL25, JL33, JL35, JL55 (provisional) | Release 3, completed in Release 4 |  |
| ACC-048 | Nine-level chart of accounts | A0g, A1a, A7a | none | JL1, JL31 | Release 3 | Pack content (D36) |
| ACC-049 | Declarative posting rules | A0g, A0i, A1d | none | JL31, JL32 | Release 3 |  |
| ACC-050 | Revenue journal vouchers | A5a, A7b | none | JL20, JL37, JL45 | Release 3 |  |
| ACC-051 | General and subsidiary ledger inquiries | A7c, A7d | none | JL46 | Release 3 |  |
| ACC-052 | Cash journals | A7e, A7f | none | JL45 | Release 3 | Bank reference as a separate row, not an edit |
| ACC-053 | Bank statement ingestion | A7g, A7h, A7i | none | JL47 | Release 3 |  |
| ACC-054 | Automatic and manual bank reconciliation | A7j, A7k, A7l, A7m | none | JL21, JL48 | Release 3 |  |
| ACC-055 | Guided fiscal year-end close | A8a, A8b, A8e, A8g, A8h | none | JL22, JL49 | Release 3 | Month seal kept (D38) |
| ACC-056 | Financial statements | A8i, A8j, A8k, A8l | none | JL19, JL50 | Release 3 |  |
| ACC-057 | Revenue budget lifecycle | A8m | none | JL51 | Release 3 |  |
| ACC-058 | Budget versus actuals | A8n | none | JL52 | Release 3 |  |

58 requirements. 38 are implemented by Release 3 items alone. 15 are started in Release 3 and completed by provisional Release 4 items. 5 are Release 4 only. None is left without an item. What is parked inside a requirement is named in its note and in section 14.

## 14. Not in this backlog

| Left out | Why | What would bring it in |
| --- | --- | --- |
| Receipt capture, payment reference numbers, the payment order, the cheque register, payment rails | Payments is the settlement owner (ADR 0004, D3). No Release 4 PRD | The Release 4 plan. A thin slice is ready in section 10.4 and is not scheduled (S11) |
| Refund decisions, plan decisions, tourist claim capture | Release 4 by the captain's decision (S8) | Section 10, merged into the Release 4 plan |
| Withholding credits | Version 1.0 only, and no document says where one comes from | A named source and a contract |
| Automatic late-registration penalty | The registry publishes no late-registration facts | A registry event with the liable-from date and the registration date |
| Automatic underpayment penalty and audit reassessment | Audit is not built | An Audit contract for additional assessments |
| Abandoning a refused handoff | Filing work (FR D34). The reasons a retry cannot fix are named in section 4.5 | A Filing item |
| Ad hoc duty returns and the `DUTIES` liability type | Parked by Filing (FIL-028) | Filing's ad hoc return |
| Foreign-currency taxpayer accounts and revaluation | One pack currency (D33). Filing parked FIL-012 | A pack with a second currency |
| Carry-forward limited to N periods | Version 1.0 only | A pack rule and one item |
| Reopening a closed period or year | Corrections go in the open period (D7). A reopen would break the seal | A captain decision and a seal that versions |
| A tax clearance certificate and a composed eligibility verdict | Dropped by version 1.2 (D34) | A named issuer |
| Returning unidentified suspense money to its payer | Needs payout details only Payments will hold | Release 4 |
| An officer terminal interface, and row-level security by office | APIs first (S4). Office scope is in the service (D31) | A frontend plan |
| Scale rehearsal against the PRD's figures | A separate exercise by S10 | The rehearsal plan, with a charges run and a sweep included as ADR 0005 asks |
| Expenditure accounting, payroll, assets | Not in the PRD. The revenue ledger is a revenue ledger | A different product |
| A standalone accounting API document and `/v1/tac`, `/v1/rac` paths | One service and one contract (section 5.4) | A decision to publish a module contract generated from `api/openapi.yaml` |
| UUID keys, enumerated types and row policies from the captain's schema | The repository's conventions (section 2.3) | A repository-wide change of convention, by ADR |
| A staged or per-taxpayer cutover | The simulation holds handoffs only, so there is no money to stage (section 8) | A deployment that holds real money in a simulated ledger |
| The registry's rule that a balance is fresh by UTC day, for a pack zone that is not UTC | Registry work (`internal/registration/balance.go:126-130`, `internal/countrypack/validate.go:143-147`). A1s records what the gate does at the day boundary | A registry item |

**Rehearsal targets.** These are the PRD's figures, to be proved by the separate scale exercise (S10, ADR 0005), not by CI. Each job item still records the rate it measured on its own fixture.

| Target | Figure |
| --- | --- |
| Postings | 500 a second, each with both views |
| Balance and statement reads | 95th percentile under 200 ms |
| Nightly sweep and charges | 1,000,000 accounts in under 25 minutes |
| Recovery | No committed posting lost. Service back within 15 minutes |

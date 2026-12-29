# ADR 0007. The Accounting model

Status: Accepted

Date: 2026-12-26

## Context

[ADR 0004](0004-ledger.md) gives Accounting sole responsibility for postings and leaves two questions to the Accounting specification. Can a suspended registration receive a posting? Where does a correction go after the books close? Both arise when an assessment or payment reaches Accounting late.

The Taxpayer & Revenue Accounting (TAC + RAC) PRD v1.2 requires the taxpayer sub-ledger and the revenue general ledger to agree. The [ledger roadmap](../../specs/roadmap-ledger-v1.md) defines the implementation for ACC-001 through ACC-058. Decision numbers below refer to that roadmap.

## Decision

### One journal, two views (D2)

Accounting owns the `accounting` schema, the `civiclevy_accounting_runtime` role and its outbox in the existing service. It publishes as `urn:civiclevy:accounting`. Other modules use versioned events and published queries under [ADR 0001](0001-module-boundaries-and-event-contracts.md). Accounting builds its own registration view from Registry events and a snapshot. No cross-module table access or foreign keys are needed.

A `ledger_journal` records one atomic posting. Its ordered `ledger_entry` rows identify movements. Each `ledger_line` names an active chart leaf and names a taxpayer account exactly when the leaf is at taxpayer level. The revenue view groups all lines by chart account. The taxpayer view selects those same lines by taxpayer account. Summing the taxpayer accounts for a taxpayer-level leaf must therefore give its control total. Rebuild and compare the totals independently to detect projection errors.

Use positive integer minor units and an explicit debit or credit side. A deferred constraint checks that debits equal credits per entry and currency at commit. A zero assessment gets a traceable entry with no lines so it can be replayed or reversed. Use the pack currency and scale, translate foreign receipts at a pinned dated rate and keep the original amount on the receipt. Apply [ADR 0003](0003-shared-core.md) for exact arithmetic, one rounding at the rule output and replay of the pinned policy.

### The movement kind register

[Roadmap section 4.3](../../specs/roadmap-ledger-v1.md#43-the-movement-kind-register) is the sole register of kinds, authorised sources, inverse kinds and posting sides. Register exactly one Accounting handler per kind. Reject duplicate handlers at startup and unknown kinds or wrong sources at intake. Add a movement and its reversal pair to the register together. Only the year-end `closing` entry has no inverse.

| Source | Forward kinds |
| --- | --- |
| Filing | `assessment` |
| Payments | `payment`, `non_tax_receipt`, `refund`, `refund_agency_offset`, `refund_interest`, `tourist_refund`, `verification_deposit`, `plan_capital`, `plan_interest` |
| Accounting | `allocation`, `reallocation`, `interest`, `late_payment_penalty`, `late_filing_penalty`, `penalty`, `waiver`, `adjustment`, `write_off`, `suspense_clearance`, `dishonour_penalty`, `set_off`, `ledger_voucher`, `fx_difference`, `impairment`, `closing` |

An entry's identity is `(source, kind, business_reference)` across the journal, independent of delivery ID. Compare the content digest on retry. An exact replay returns the original result. A change conflicts and posts nothing. Storage forbids updates and deletes. Reverse a posted entry once by appending its linked opposite with a reason, then append any replacement under a fresh reference. Reverse allocations by reference once as well.

Keep [Filing's handoff](0006-filing-model.md) intact. Apply every entry in order in one journal, including a reversal followed by a replacement. Acknowledge the handoff with its business references and one stable journal reference, or refuse the whole instruction with a reason. A transport receipt proves delivery only. Filing supplies lateness facts. Accounting calculates the penalty.

### Credit first (D16, S11)

Payments owns settlement. Until Release 4, a simulated sender supplies its cleared-payment evidence. Accounting neither captures payments nor infers them from bank statements. It reconciles cash against those statements. An unidentified receipt waits in suspense until approved clearance preserves its bank value date.

A payment, refundable assessment or incoming reallocation creates credit. One allocation path spends available credit against eligible components in pack order. For example, an assessment of 80 debits receivables and credits revenue. A cleared payment of 100 debits bank cash and credits taxpayer credit. Allocation debits that credit by 80 and credits receivables by 80. The debt is settled and 20 remains available.

Reserve credit under the account lock. Spent plus reserved must never exceed granted. Apply set-off before a refund, then debit taxpayer credit and credit the payable for the residual. Payout debits the payable and credits bank cash. This prevents a second spend of the reserved credit.

### Charges as remainders (D18)

For each liability and component, compute the amount due through the chosen day from the principal history, holds and dated rules. Subtract the net amount already posted. Post a positive remainder with the charge kind, a negative remainder with its inverse and nothing for zero. If a backdated payment reduces interest due from 12 to 9, post a reversal of 3. The next unchanged run posts nothing.

Queue recalculation in the transaction that changes past principal or due dates. Recalculate before allocation or in a claimed job. Mark the balance incomplete while recalculation is pending. This keeps late evidence and amendments on the same calculation path as the daily run.

### Posting during suspension (D10)

Accept assessments, payments, charges and corrections during suspension, during deregistration and after deregistration. Registry status cannot invalidate a cleared payment or erase an existing debt. Open the account on activation or first posting, whichever arrives first, since the sources have no shared delivery order. Use one account per registration, tax type and currency. Check office scope for officer access separately. A specific hold may stop collection or accrual without changing settlement or blocking receipt of money.

### Closed periods (D7)

Derive the posting period from the injected clock's recording day in the pack zone. Callers cannot choose it. Keep the effective day separately under [ADR 0002](0002-effective-dates-and-as-of-reads.md). Use the handoff due date for assessments, the bank value date for payments and the last covered day for charges. Never backdate the recording instant.

Close only after the period ends and the balance, reconciliation and suspense checks pass. Chain the seal to its predecessor. Storage refuses postings to a closed period. Never reopen it, because doing so would invalidate the seal and the figures already reported. Append a correction in the current open period with its original effective day and link to the original entry. A read at an earlier recording cutoff still returns the earlier position.

Only fiscal year-end adjusting and closing entries use the year's last period while the close is in progress. Keep that period open for them. Ordinary entries still follow their recording day. The final approval posts the closing journal, seals the last period and locks the year together.

### One lock and chain per account (D11)

Lock every affected taxpayer account in reference order before posting. Under the same lock advance its revision once per journal and append one `account_chain` link using the previous hash and the canonical journal lines for that account. Registry sees this revision. Journals touching no taxpayer use one named chain. This order serialises competing allocations and keeps the chain from forking. Commit the journal, evidence, projections, revisions, links, history, audit and outbox together.

The separate one-open-journal rule covers locking root requests per taxpayer, including refund and plan instructions. A system-created child inherits its parent's authority. The sweep skips a locked taxpayer until its next run. Handoffs, payments and charges continue.

### Two cutover switches (D37)

1. **Filing receiver.** Prove the [ADR 0004 invariants](0004-ledger.md#before-accounting) on synthetic journals before intake. Replay acknowledged handoffs from Filing in order without republishing events while the simulation still answers. Preserve every journal reference and continue the existing sequence, because Filing rejects a changed reference. On switching `CIVICLEVY_ACCOUNTING_MODE` to `real`, hold delivery for a final import and comparison. A mismatch keeps the receiver unavailable. The dispatcher retries undelivered handoffs without issuing a business refusal. Refuse rollback once the real journal contains a handoff absent from the simulation. When real mode becomes the default, retain the simulation's journal and acknowledgements read-only and refuse simulated mode in production.
2. **Registry balance source.** Made: the registry reads the Accounting journal in every deployment, and the second switch no longer exists. It was to wait for a clean comparison with the registry's pushed snapshots, but nothing in the service pushed one, so the comparison never had a pair to judge and the registry's balance gates failed `balance_unavailable` by default. The pushed snapshot route, its table (migration 00206), the comparison and `CIVICLEVY_BALANCE_SOURCE` are retired. Never fall back to another source. Assessments alone cannot establish what remains unpaid, so a deployment reads paid tax only where payment evidence reaches its ledger.

Authorise reads at request time. Use one repeatable-read snapshot for the effective day and inclusive recording cutoff. Return journal evidence for the registration, tax type and currency, including source revision, debits, credits, net, reserved and available credit and the active plan reference. Recheck before finalisation. Stale, incomplete or unavailable evidence blocks mandatory checks. Only a complete answer can establish zero. Settlement requires matching business confirmation. Under [ADR 0005](0005-peak-load-and-reporting.md), claimed jobs build bounded statement and report snapshots separately. Those snapshots never answer clearance queries.

### State names

[Roadmap section 3](../../specs/roadmap-ledger-v1.md#3-state-machines) defines the only allowed transitions and guards. Each move records history and advances the revision. Refuse any other move with `409 invalid_state`. The lists below give the vocabulary for each record, independent of transition order.

| Record | States |
| --- | --- |
| Liability settlement (derived from lines) | `open`, `part_settled`, `settled`, `void` |
| Receipt | `applied`, `suspense`, `reversed` |
| Request | `draft`, `pending_approval`, `sent_back`, `approved`, `completed`, `rejected`, `cancelled` |
| Suspense item | `unallocated`, `clearance_pending`, `cleared` |
| Hold | `active`, `lifted` |
| Problem payment | `reported`, `verified`, `reversed`, `closed` |
| Refund payable | `raised`, `settled`, `returned` |
| Plan marker | `active`, `settled`, `unwound` |
| Bank reconciliation | `open`, `reconciling`, `pending_approval`, `approved_locked` |
| Accounting period | `open`, `closing`, `closed` |
| Fiscal year | `pre_close`, `adjusting`, `adjusted`, `closed_locked` |
| Job run | `claimed`, `running`, `finished`, `stopped` |

### Release 3 schema and API contract (D48, D49)

[Section 2.3](../../specs/roadmap-ledger-v1.md#23-the-captains-schema-what-is-adopted-and-what-changes) maps all 24 proposed tables. Keep the append-only and deferred balance guards, active leaves, reversal links, voucher numbering and categories, extension limits, problem payment classes, write-off tiers, unique bank entries, staged close and budget versions.

Use the existing schema, identity keys, text references and checked lower-case states. Replace the two table families with the journal above. Put holds and write-offs on linked records so they can change without editing entries. Forbid cascading deletion of submitted evidence. Keep the chart, bank accounts and dated posting rules in the pack. Issue a gapless voucher number by fiscal year and type at submission, separate from the journal reference. Separate statements, matches and reconciliation approvals. Check scope in the service and audit protected reads. Pin approval schedules on submission, record distinct votes through the shared evaluator, exclude makers and contributors, and commit the final vote with its effect.

[Section 5.4](../../specs/roadmap-ledger-v1.md#54-the-captains-api-contract-what-is-adopted-and-what-changes) maps all 13 operations and eight problem types. Keep balance and lock inquiry, sweep preview, private drafts, decisions, extensions, problem verification, vouchers, bank intake and staged close. Use the original bank file for duplicate and gap checks. Replace arbitrary line submission with authorised events and typed requests. Only adjustments and vouchers accept drafted lines on eligible leaves.

Use noun paths under `/api/v1` in [the service contract](../../api/openapi.yaml), existing authentication and access policies, integer revisions, pack-scale decimal strings and RFC 9457 problems with field pointers and named reasons. The optional `Idempotency-Key` supplements the mandatory business identity. Refund and tourist claims, plan creation and termination decisions belong to Release 4. Accounting keeps reservations, set-off, payables, plan markers and the resulting postings.

## Consequences

One write supplies both views and a reproducible history. The cost is permanent evidence storage, contention on busy accounts and independent reconciliation of projections. Keeping two writable ledger families would require a second write and a comparison on every posting to maintain the same agreement.

# Accounting

## Deployment settings

- `CIVICLEVY_ACCOUNTING_MODE` selects the handoff receiver. The service accepts `real`; simulation is a test double only.
- `CIVICLEVY_ACCOUNTING_BANK_STATEMENT_MAX_BYTES` is the largest accepted bank statement upload in bytes. It defaults to 64 MiB (67108864). A file above the limit answers 413 and stores nothing.

## From a filed return to a journal

[Filing](filing.md) records a liability handoff and publishes
`liability_handoff_requested` through its outbox. A first posting has one
`post` entry. A replacement can reverse the old assessment and post its
successor in one instruction. Accounting applies the whole instruction in
one journal. An identical retry reuses the original journal reference.
Filing treats a different reference for the same acknowledgement as a conflict.

- **Acknowledged.** Accounting publishes `liability_handoff_acknowledged`.
  Filing records `acknowledged` on the handoff and moves the handed-over
  return version to `posted`. Posting records the assessment. Settlement
  requires separate payment evidence.
- **Unavailable.** The handoff stays `requested`. The dispatcher retries
  delivery with backoff, including while the import check is pending.
- **Refused.** Accounting publishes `liability_handoff_refused`. Filing records
  the reason. After the cause is resolved a supervisor can retry the same
  handoff. A refusal reserves no journal reference.

### Record map

| Follow this record | Where it leads |
| --- | --- |
| `filing.liability_handoff.reference` | Match `filing.liability_handoff_entry.handoff` and read the entries in `sequence` order. Each carries a business reference. The request in `filing.outbox` preserves the payload used for replay. |
| `accounting.handoff_acknowledgement` | The simulation recorded the request digest, business references and one journal reference per handoff. Its `accounting.journal` holds the individual entries by `handoff_reference`. |
| `accounting.instruction` | Source, message and handoff reference identify an applied request. Its `journal_id` points to `accounting.ledger_journal.id`. The journal reference must match the one in Filing. |
| `accounting.ledger_entry` | Each movement belongs to a journal. Source, kind and business reference identify it. Simulation kinds `post` and `reverse` become `assessment` and `assessment_reversal`. A reversal points to the original entry. |
| `accounting.ledger_line` and `accounting.assessment` | Both use `entry_id`. Lines balance debits and credits. A nil entry has no lines. The assessment links the return version to its liability and records the amount in minor units. |
| `accounting.outbox` and `filing.inbox_event` | Follow the reply by event ID. Check the handoff's `journal_reference` and the transition to `posted` in `filing.return_version_history`. |
| `accounting.job_run` and `accounting.import_progress` | The import job tracks committed work. Progress records the replay watermark, cumulative counts and closing comparison. |

## Cutover runbook

**Use a transition build for steps 1 to 4.** [Revision eac09a69](https://github.com/mtjikuzu/civiclevy/commit/eac09a69bac6311c250f4b0b392ca741d011b4ab)
supports both modes and the checked import. It predates
[migration 00081](../internal/accounting/migrations/00081_simulation_cutover.sql).
The current service accepts only `real`. Fresh installations can start at step 5.

Rehearse on an isolated copy of the whole deployment database. Include Filing,
the simulation, the shared sequence, outboxes and delivery state. Point
`DATABASE_URL` at the copy in both the server and command shells. Use the
same pack and deployment settings. Build the earlier binary with
`go build -o transition ./cmd/civiclevy` at the linked revision and the
current one with `go build -o civiclevy ./cmd/civiclevy`. The HTTP
examples assume the [local synthetic setup](../README.md#quick-start)
on port 8080 with fictional data. Use authenticated staff access in a deployment.

### 1. Prepare the schema while the simulation answers

Start the transition build with `CIVICLEVY_ACCOUNTING_MODE=simulated ./transition`.
Let startup apply migrations and load the chart. Check `GET /readyz` for
`status` of `ready` and `accounting_mode` of `simulated`. On the first
pass the real journal is empty. The registry's balance gates read this journal in every mode.

### 2. Import and compare

In the command shell, run the import and read its [report](../api/guide.md#handoff-import)
as Accounting staff.

```sh
./transition accounting-import
curl -fsS -H 'X-Synthetic-Principal: accounting-a' \
  http://localhost:8080/api/v1/accounting-import
```

The command uses the deployed schema. Replay reads acknowledged handoffs
in order, applies the original Filing requests with the simulation's journal
references and publishes no replies. Run it again to resume a stopped job
or catch up with new acknowledgements. Read the report after each pass.

- Require `state` of `finished`. Compare each `simulated_` count with its
  `real_` counterpart for `handoffs`, `entries` and `acknowledgements`.
  The counts cover the same cutoff. A replacement can have multiple entries.
- Record `handoffs_imported` and `entries_imported`. These are cumulative.
  The closing check also compares business references, amounts, digests
  and journal references, and checks that the shared `journal_reference_seq`
  will issue a higher reference.
- On `import_mismatch`, stop. Investigate `mismatch_business_reference`
  against the records above. Keep real delivery closed and preserve the
  evidence. The import makes no repairs.

### 3. Switch receivers and finish outstanding handoffs

Stop the simulated instances. Restart with
`CIVICLEVY_ACCOUNTING_MODE=real ./transition`. Startup makes a final pass.
If a worker already owns the job, let it finish. Delivery waits for the
closing check even when the HTTP service is ready.

```sh
curl -fsS http://localhost:8080/readyz
```

Require `status` of `ready`, `accounting_mode` of `real` and
`accounting_import_state` of `finished`. Compare `accounting_handoffs_imported`
(a string) with the final report's `handoffs_imported`. For one imported
handoff the response looks like this.

```json
{"accounting_handoffs_imported":"1","accounting_import_state":"finished","accounting_mode":"real","status":"ready"}
```

Read `GET /api/v1/liability-handoffs/{reference}` as a supervisor. Let the
dispatcher retry a pending delivery. For a resolved refusal, use
`POST /api/v1/liability-handoffs/{reference}/retry`. Check that each
handoff is acknowledged, its journal reference resolves in the real
journal and the version was posted once. Keep the existing delivery rows.

### 4. Know when rollback closes

Only the transition build allows a return to `simulated`, and only while
every Filing entry in the real journal is also in the simulated journal.
To rehearse this safely, switch back after import on a quiet copy **before**
allowing any new handoff to post. Repeat steps 2 and 3 to return to real mode.
Once the real receiver posts a handoff unknown to the simulation, a simulated
start fails with `accounting_mode_regression`. Restart in `real` on the same
database and repeat the readiness and handoff checks.

### 5. Retire the simulation

Stop the transition build and start `CIVICLEVY_ACCOUNTING_MODE=real ./civiclevy`.
Real mode is now the default. Migration 00081 checks the imported evidence
and revokes runtime inserts on both simulation tables. If it fails because
the import is incomplete, finish the checked import before retrying the upgrade.
Preserve both tables as read-only evidence. The current build rejects
`simulated` even on an empty database. Repeat the step 3 checks.

### 6. The registry reads the ledger

The registry needs no switch of its own. Its suspension, deregistration,
transfer and succession gates always ask this ledger for the balance, so a
registration whose account is not open reports `balance_unavailable` and an
unfinished import or reconciliation reports `balance_incomplete`. The ledger
knows what is assessed from the first posting and what is paid only where
payment evidence reaches it, so a ledger that holds no payment evidence
reads assessed tax as still owed. The registry's former pushed snapshot route
and `GET /api/v1/balance-source-comparisons` are gone: nothing in the service
pushed a snapshot, so the comparison had nothing to compare.

[Journey JL61](../test/e2e/ledger_cutover_test.go) rehearses the switch with
the retained test double, a pending delivery and a refused handoff. See
[ADR 0007](adr/0007-accounting-model.md#two-cutover-switches-d37) for the
the cutover decisions.

## Filing handoff edge cases (A1x)

Three Filing handoff edge cases were reproduced through Filing's HTTP routes against the real Accounting handoff receiver (`internal/accounting`). The tests are in `test/e2e/filing_handoff_edges_test.go`.

### Refused replacement retry

A replacement handoff whose reverse target is not posted in the real journal is refused with `reversal_target_not_posted` (`TestA1xRefusedReplacementRetriedThroughFilingAPI`). After the target posts, a supervisor retries the handoff through Filing's API and the delivery dispatcher carries the same instruction to the real receiver. One journal then holds both the reverse and the post, and no business reference appears twice.

The retry rebuilds each entry from its stored business reference, so the business sequence (for example `v3/post/1`) survives even though the entry rows are numbered 1 and 2 by their order inside the handoff. Before [issue 523](https://github.com/mtjikuzu/civiclevy/issues/523) was fixed, the retry builder used the row order as the business sequence, produced different references for a two-entry replacement and answered HTTP 500.

### Restored refund return

When a standing version is cancelled and restores a refund version whose assessment has `refund_flag = true`, the cancellation handoff posts the restored version with `refund_verify_hold = false` (`TestA1xRestoredRefundReturnHandoffFlagThroughFilingAPI`), even though the original handoff carried `true`.

Filing is at fault: `RequestService.planCancellationHandoff` builds `assessmentInput` without setting `refundHold`, and `loadCancellationVersionFacts` does not read the restored version's `assessment.refund_flag`. Filing item: [Filing: cancellation restore handoff drops refund_verify_hold](https://github.com/mtjikuzu/civiclevy/issues/522). Outside A1x scope; Filing is unchanged.

### Handoff refused twice for one reason

With the real receiver, a handoff refused twice for the same reason publishes a distinct refusal event each time with a fresh outbox event id, sequence and the second refusal's instant. Filing receives both refusals, and after a supervisor retry the handoff record moves back to `refused` with the next revision (`TestA1xSecondRefusalThroughFilingAPI`).

Twin-test exception (for A2a): the simulated receiver gives a repeated identical refusal the same deterministic event identity (`accounting-refused`, derived from the handoff reference, digest and reason) and inserts it with `ON CONFLICT DO NOTHING`, so the second refusal produces no outbox event and Filing never sees it. The real receiver must continue to give every refusal reply a fresh event identity and instant. `TestAccountingReceiverRefusesHandoffWithUnpostedReverse` in `internal/simulated/accounting` shows the simulated suppression.

Gap with the receiver's fix: Filing's `liability_handoff` record stores no refusal instant (only `requested_at`, `state`, `refusal_reason` and `revision`). After a second refusal the handoff view shows `refused`, `attempts` and the bumped revision, but the second refusal's instant survives only on the Accounting refusal event and in `filing.inbox_event.applied_at`; `requested_at` remains the earlier retry instant. The real receiver's side is correct as built (a fresh refusal event per refusal). Filing item for the missing record: [Filing: handoff record does not store refusal instants](https://github.com/mtjikuzu/civiclevy/issues/524).

## Registry suspension and transfer reading the ledger (A1s)

The registry's suspension clearance and office transfer gates read the Accounting balance query through the registry's own routes (`test/e2e/ledger_registry_gates_test.go`):

- A 1,200.00 debit reports `kind: debit`, `amount: 1200.00`, `unpaid: true`, the payment notice date and `source_revision`; once 30 days pass after the notice it escalates to Enforcement and the case stays blocked. Replacing the liability with a nil return reports an explicit `kind: none`, `amount: 0.00` answer with the account revision advanced, and the gate passes.
- A credit of 100.00 with 30.00 reserved reports `credit: 100.00`, `reserved_credit: 30.00` and `available_credit: 70.00`, and routes the refund.
- An explicit zero on an opened account passes; a missing account reports `balance_unavailable` and an unfinished import reports `balance_incomplete`. Both fail the gate, and the office transfer carries the ledger's balance warning with the same amount and kind as the account read, at the account read's revision.
- On the office transfer, non-zero debits and credits appear as `balance` warnings with `balance_kind` and `amount`, an explicit zero produces no balance warning, and an unavailable or incomplete ledger produces an unavailable balance warning.

### Tax posted but not yet due

Assessed tax is effective on its due date (D6), so a posted return reads as `kind: none` before then. The balance answer carries the amount in `not_yet_due`: the posted debit not yet effective and not yet settled, net of any credit already recorded against it such as an amendment's reversal. A payment made before the due date settles the tax and the figure drops to zero. The registry's ledger adapter copies the figure from the answer, and an answer that omits it reads as zero.

- Deregistration (including a tax type closure) does not pass while the figure is above zero. The balance gate fails with `posted_not_yet_due` and the entry names the amount. It is evaluated on the proposal, on the daily recheck and on approval, and it passes once the tax is paid. No refund request is raised while it is outstanding.
- Suspension does not block. The balance check detail records `not_yet_due` beside the rest of the balance, so the officer decides.
- Office transfer does not block. The handover carries a `balance` warning with `not_yet_due`, with `balance_kind` and `amount` only when the account also has a debit or credit.

`TestNotYetDueJourneyDeregistrationWaitsAndSuspensionAndTransferShowIt` in `test/e2e` runs this on the production build.

### UTC day boundary

The registry counts a balance answer as fresh by UTC day (`internal/registration/balance.go` `BalanceQuery.covers`). The journey asks the suspension gate at 23:59 UTC and again at 00:01 UTC after the next day begins: the Accounting adapter re-reads the journal at each evaluation instant, so both answers are fresh and the recorded gate cutoff follows the clock. A debit whose due date is the boundary day is not yet `unpaid` at 23:59 and becomes `unpaid` with a payment notice date at 00:01. The office transfer approved at 00:01 sees the fresh debit as well.

Registry follow-up (not fixed here): `BalanceQuery.covers` compares UTC calendar days without the pack timezone. A pack whose zone is not UTC could treat a balance as fresh or stale at the wrong hour relative to the pack's statutory day; that is registry work, not an Accounting adapter defect.

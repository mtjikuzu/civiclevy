# Accounting

## Filing handoff edge cases (A1x)

Three Filing handoff edge cases were reproduced through Filing's HTTP routes against the real Accounting handoff receiver (`internal/accounting`). The tests are in `test/e2e/filing_handoff_edges_test.go`.

### Refused replacement retry

A replacement handoff whose reverse target is not posted in the real journal is refused with `reversal_target_not_posted` (`TestA1xRefusedReplacementRetriedThroughFilingAPI`). After the target posts, the real receiver applies the unchanged handoff instruction in one journal holding both the reverse and the post, and no business reference appears twice.

Filing is at fault for the supervisor retry path: `HandoffService.retryPayload` / `retryEntryInputs` rebuilds an entry's business reference from the handoff row's `sequence` (the entry order) instead of the stored `business_reference`. A two-entry replacement stores rows 1 and 2 while its post business reference has sequence 1 (and a reverse replacing a reposted version can have sequence 2), so the retry builder produces different references and returns an internal error instead of re-emitting the same instruction. Filing item: [Filing: refused replacement handoff retry rebuilds different business references](https://github.com/mtjikuzu/civiclevy/issues/523). Outside A1x scope; Filing is unchanged.

### Restored refund return

When a standing version is cancelled and restores a refund version whose assessment has `refund_flag = true`, the cancellation handoff posts the restored version with `refund_verify_hold = false` (`TestA1xRestoredRefundReturnHandoffFlagThroughFilingAPI`), even though the original handoff carried `true`.

Filing is at fault: `RequestService.planCancellationHandoff` builds `assessmentInput` without setting `refundHold`, and `loadCancellationVersionFacts` does not read the restored version's `assessment.refund_flag`. Filing item: [Filing: cancellation restore handoff drops refund_verify_hold](https://github.com/mtjikuzu/civiclevy/issues/522). Outside A1x scope; Filing is unchanged.

### Handoff refused twice for one reason

With the real receiver, a handoff refused twice for the same reason publishes a distinct refusal event each time with a fresh outbox event id, sequence and the second refusal's instant. Filing receives both refusals, and after a supervisor retry the handoff record moves back to `refused` with the next revision (`TestA1xSecondRefusalThroughFilingAPI`).

Twin-test exception (for A2a): the simulated receiver gives a repeated identical refusal the same deterministic event identity (`accounting-refused`, derived from the handoff reference, digest and reason) and inserts it with `ON CONFLICT DO NOTHING`, so the second refusal produces no outbox event and Filing never sees it. The real receiver must continue to give every refusal reply a fresh event identity and instant. `TestAccountingReceiverRefusesHandoffWithUnpostedReverse` in `internal/simulated/accounting` shows the simulated suppression.

Gap with the receiver's fix: Filing's `liability_handoff` record stores no refusal instant (only `requested_at`, `state`, `refusal_reason` and `revision`). After a second refusal the handoff view shows `refused`, `attempts` and the bumped revision, but the second refusal's instant survives only on the Accounting refusal event and in `filing.inbox_event.applied_at`; `requested_at` remains the earlier retry instant. The real receiver's side is correct as built (a fresh refusal event per refusal). Filing item for the missing record: [Filing: handoff record does not store refusal instants](https://github.com/mtjikuzu/civiclevy/issues/524).

## Registry suspension and transfer reading the ledger (A1s)

With `CIVICLEVY_BALANCE_SOURCE=accounting` the registry's suspension clearance and office transfer gates read the Accounting balance query through the registry's own routes (`test/e2e/ledger_registry_gates_test.go`):

- A 1,200.00 debit reports `kind: debit`, `amount: 1200.00`, `unpaid: true`, the payment notice date and `source_revision`; once 30 days pass after the notice it escalates to Enforcement and the case stays blocked. Replacing the liability with a nil return reports an explicit `kind: none`, `amount: 0.00` answer with the account revision advanced, and the gate passes.
- A credit of 100.00 with 30.00 reserved reports `credit: 100.00`, `reserved_credit: 30.00` and `available_credit: 70.00`, and routes the refund.
- An explicit zero on an opened account passes; a missing account reports `balance_unavailable` and an unfinished import reports `balance_incomplete`. Both fail the gate, and the office transfer carries the ledger's balance warning with the same amount and kind as the account read, at the account read's revision.
- On the office transfer, non-zero debits and credits appear as `balance` warnings with `balance_kind` and `amount`, an explicit zero produces no balance warning, and an unavailable or incomplete ledger produces an unavailable balance warning.

### UTC day boundary

The registry counts a balance answer as fresh by UTC day (`internal/registration/balance.go` `BalanceQuery.covers`). The journey asks the suspension gate at 23:59 UTC and again at 00:01 UTC after the next day begins: the Accounting adapter re-reads the journal at each evaluation instant, so both answers are fresh and the recorded gate cutoff follows the clock. A debit whose due date is the boundary day is not yet `unpaid` at 23:59 and becomes `unpaid` with a payment notice date at 00:01. The office transfer approved at 00:01 sees the fresh debit as well.

Registry follow-up (not fixed here): `BalanceQuery.covers` compares UTC calendar days without the pack timezone. A pack whose zone is not UTC could treat a balance as fresh or stale at the wrong hour relative to the pack's statutory day; that is registry work, not an Accounting adapter defect.

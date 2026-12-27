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

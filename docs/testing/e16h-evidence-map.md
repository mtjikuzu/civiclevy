# E16h evidence map

Expected outcomes come from [E16h in the roadmap](../../specs/roadmap-v1.2.md) and the [balance contract](../adr/0004-ledger.md). Tests are in `internal/registration/e16h_test.go`. The shipped binary reads every balance from the Accounting ledger. These registry tests run in a package that cannot reach the ledger, so they seed the answer the ledger would give in a stand-in port (`seededLedger` in `balance_fixture_test.go`) and drive the registry's own routes. The ledger itself is covered end to end in `test/e2e/ledger_registry_gates_test.go` and the registry lifecycle journeys, which post through Accounting's handoff intake.

## Dated evidence rule

An answer counts when its cutoff falls on the evaluation day (the pack-local day, which the pack validator fixes to UTC) and is not after the evaluation instant. An earlier day or a later instant reads as `balance_stale`. No answer reads as `balance_unavailable`. The registry applies this to whatever port answers, and approval rechecks. The ledger answers at the evaluation instant, so only a port that returns an old or future cutoff can be stale.

## Behaviour and evidence

| Actor, starting state and action | Expected response and durable checks | Go evidence |
| --- | --- | --- |
| Maker proposes closure with no evidence. The ledger then answers with a previous-day cutoff, a future-dated one and today's zero. The service runs the daily recheck route after each post, and a checker tries to approve each time. | Approval returns 409 naming `balances:balance_unavailable`, then `balances:balance_stale` twice, then 200. The stored balance gate moves through the same reasons to `passed:zero_balance`. The taxpayer ends deregistered with an approved request, three refusal audit rows. | `TestE16hClosureWaitsForDatedBalanceEvidence` (closure journey) |
| Four registrations of one type have today's zero, no evidence, previous-day evidence and future-dated evidence. A checker records each balance gate. | Only the confirmed registration passes. The others fail with the stored and visible reason, and the case read reports suspension not permitted. | `TestE16hOnlyConfirmedRegistrationPasses` (table rows) |
| A checker approves the case with no evidence, the ledger answers today's zero, and the checker records the gate and approves again. | 409 naming `balances:failed`, then the gate passes and approval returns 200. The registration is suspended and the case executed. | `TestE16hOnlyConfirmedRegistrationPasses` (suspension journey) |
| After the confirmed gate passed, the ledger answers with a previous-day cutoff, then today's zero. | Approval returns 409 and the registration stays active, then approval returns 200 and the registration is suspended. Registrations without fresh evidence stay active. | `TestE16hOnlyConfirmedRegistrationPasses` (approval recheck) |
| The ledger answers credit 100 with 30 reserved and a plan. A checker records the balance gate. | The gate detail shows credit 100.00, reserved 30.00, available 70.00 and the plan, and the stored gate detail keeps the reservation and available credit. | `TestE16hCreditReservationRemainsVisible` |
| The ledger port answers with another registration, tax type or currency, no cutoff or revision, unreadable or negative components, a reservation above the spendable credit, or declared totals that disagree with the components. | Each answer reads as `balance_incomplete` and is never used as evidence. A consistent answer is accepted. | `TestE16hInconsistentLedgerAnswerIsIncomplete` |
| The ledger answers credit 100 with 30 reserved before a closure. | Approval returns 409 naming `balances:credit_reserved`. No refund task or refund request is stored. | `TestE16hReservedCreditDoesNotDispatchRefund` |

## Limits

- The ledger is stood in for. These tests seed its answers rather than post through it; the journeys in `test/e2e` post through the real ledger.
- The clock is controlled. The tests fix or set the service clock, so a day boundary passing during a request is not exercised.
- A remote balance adapter is not shipped. `TestE5iSourceFailuresAndUnpreparedObligations` still injects a failing port to cover an unreachable source.

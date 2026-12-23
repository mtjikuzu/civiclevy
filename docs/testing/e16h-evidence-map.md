# E16h evidence map

Expected outcomes come from [E16h in the roadmap](../../specs/roadmap-v1.2.md) and the [balance contract](../adr/0004-ledger.md). Tests are in `internal/registration/e16h_test.go`. Every test uses the adapter the shipped binary uses, so balances exist only after the simulated Accounting module posts them through `POST /api/v1/registrations/{registration_reference}/balance-snapshots`.

## Dated evidence rule

A snapshot counts when its cutoff falls on the evaluation day (the pack-local day, which the pack validator fixes to UTC) and is not after the evaluation instant. An earlier day or a later instant reads as `balance_stale`. No snapshot reads as `balance_unavailable`. The latest post for a registration and currency supersedes earlier ones, and approval rechecks.

## Behaviour and evidence

| Actor, starting state and action | Expected response and durable checks | Go evidence |
| --- | --- | --- |
| Maker proposes closure with no evidence. Accounting then posts a previous-day snapshot, a future-dated one and today's zero. The service runs the daily recheck route after each post, and a checker tries to approve each time. | Approval returns 409 naming `balances:balance_unavailable`, then `balances:balance_stale` twice, then 200. The stored balance gate moves through the same reasons to `passed:zero_balance`. The taxpayer ends deregistered with an approved request, three refusal audit rows and one audit row per post. | `TestE16hClosureWaitsForDatedBalanceEvidence` (closure journey) |
| Four registrations of one type have today's zero, no evidence, previous-day evidence and future-dated evidence. A checker records each balance gate. | Only the confirmed registration passes. The others fail with the stored and visible reason, and the case read reports suspension not permitted. | `TestE16hOnlyConfirmedRegistrationPasses` (table rows) |
| A checker approves the case with no evidence, Accounting posts today's zero, and the checker records the gate and approves again. | 409 naming `balances:failed`, then the gate passes and approval returns 200. The registration is suspended and the case executed. | `TestE16hOnlyConfirmedRegistrationPasses` (suspension journey) |
| After the confirmed gate passed, Accounting posts a previous-day snapshot, then today's zero. | Approval returns 409 and the registration stays active, then approval returns 200 and the registration is suspended. Registrations without fresh evidence stay active. | `TestE16hOnlyConfirmedRegistrationPasses` (approval recheck) |
| Accounting posts credit 100 with 30 reserved and a plan. A checker records the balance gate. | The response shows credit 100.00, reserved 30.00, available 70.00 and the plan. Stored minor units are 0, 10000 and 3000. The stored gate detail keeps the reservation and available credit. | `TestE16hCreditReservationRemainsVisible` |
| Accounting posts thirteen inconsistent snapshots, and a checker, the owner and an unknown registration are tried. | Each inconsistent post returns 422 naming the field and reason, stores nothing and adds one failed audit row. Access returns 403, 403 and 404. The gate stays `balance_unavailable`. A replayed revision returns the stored post and a changed replay returns 409, leaving one row. | `TestE16hRejectInconsistentEvidence` |
| Accounting posts credit 100 with 30 reserved before a closure. | Approval returns 409 naming `balances:credit_reserved`. No refund task or refund request is stored. | `TestE16hReservedCreditDoesNotDispatchRefund` |

## Limits

- Accounting is simulated. The tests post snapshots as the service principal rather than from a real ledger.
- The clock is controlled. The tests fix or set the service clock, so a day boundary passing during a request is not exercised.
- A remote balance adapter is not shipped. `TestE5iSourceFailuresAndUnpreparedObligations` still injects a failing port to cover an unreachable source.

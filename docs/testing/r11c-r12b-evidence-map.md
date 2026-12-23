# R11c, R12b and E13l evidence map

Expected outcomes come from [R11c and R12b in the registry build pack](../../specs/registry-build-pack.md) and [E13l in the roadmap](../../specs/roadmap-v1.2.md). Tests are in `internal/registration`.

## Entry points

| Behaviour | Production entry point | What tests drive |
| --- | --- | --- |
| Expire overdue verification attempts and dispatch due retries | `DispatchDueChecks`, run by the event-delivery loop after every poll (wired in `cmd/civiclevy`) | The same hook, after moving the injected clock |
| Retry review alerts to joint risk | `DispatchDueRiskDeliveries`, run by the same loop | The same hook, on a freshly built service for restart cases |
| Late provider result | `POST /api/v1/registrations/{id}/verification-results`, service principal only | The route with real synthetic principals |
| Reasoned new verification cycle | `POST /api/v1/registrations/{id}/verification-cycles`, independent checker | The route with real synthetic principals |

## R11c recover safely from outages

| Actor, starting state and action | Expected response and durable checks | Go evidence |
| --- | --- | --- |
| Owner submits while the civil provider is unavailable, returns malformed, unreadable, timeout or empty replies, or never answers. The clock moves to just before and exactly at each retry or deadline instant. | No attempt before its instant, one at it. The third failure is exhausted and keeps no schedule. The owner sees `civil_verification_pending` until then and `civil_verification_exhausted` after, with no fourth attempt a day later. The civil history lists every outcome in order, and every retry row is written by the retry pass. | `TestR11cPilotOutageRetriesThenReasonedCycle` (seven rows, one beside a duplicate hold) |
| Applicant, maker and service try to start a cycle. A checker sends a blank reason, no revision, a stale revision, an unknown provider or a provider that is not exhausted. | 403, 422 or 409 as listed in the test. Attempts stay at three and no authorisation is recorded. | Same test |
| Provider restored. Independent checker starts a reasoned cycle, then repeats it. | 200. Cycle 2 attempt 1 passes, one authorisation history row names the checker and reason, the bank check is unchanged and only an unrelated duplicate hold remains. The repeat returns 409. | Same test |
| Duplicate-held application is corrected and resubmitted. The gateway posts an old revision success, an unknown attempt, invalid identities, then the current success twice and a late failure. Applicant and checker try to post a verdict. | Old and unknown results return 409 and leave both holds. Invalid identities return 422 or 400. Staff and applicants get 403. The current success clears only the civil hold. The repeat returns `applied: false` and the late failure 409. One duplicate candidate stays open throughout and the ignored-result reasons are recorded in order. | `TestR11cPilotCorrectedApplicationIgnoresOldSuccess` |
| A result for attempt 1 arrives after the retry pass started attempt 2. A malformed verdict arrives, then the retry pass runs. A failure arrives for a submitted application. | Superseded result 409, current attempt clears. Malformed verdict schedules a retry at +60s, which the retry pass runs to a pass. Failure moves submitted back to held with one history row. | `TestR11cPilotLateResultsWithinOneRevision` |
| The gateway posts the same bank verdict eight times at once. | All 200, exactly one applied, one held-to-submitted transition, seven duplicate audit rows. | `TestR11cConcurrentVerdictsApplyOnce` |

## R12b deliver one logical alert

| Actor, starting state and action | Expected response and durable checks | Go evidence |
| --- | --- | --- |
| Receiver stores the event but the acknowledgement is lost. The service restarts and the retry pass runs at the retry instant, then again. | One receiver event, two attempts (failed, acknowledged), one receipt, one audit row by the retry pass. The second pass adds nothing. | `TestRetryAfterLostAcknowledgementAndRestartIsIdempotent` |
| Sharing authority is revoked before the retry, then restored. | Retry is withheld with reason `disabled`, no receiver event or receipt. After restoring, the next pass acknowledges with one receiver event. | `TestRevokedAuthorityBlocksRetryUntilRestored` |
| Receiver stays unavailable through two retries, then recovers. | Attempts follow the pack delays (60s, 300s, 1800s). No attempt one second early. The fourth attempt is acknowledged with one receipt. | `TestRiskDeliveryRecordsRetryTimesAndReceipts` |
| Flagged trader's alert is acknowledged by the retry pass after a restart. | Both enquiry recipients still see review required. | `TestR12cCase6AcknowledgedAlertStillRequiresReview` |

## E13l verification adapters

| Actor, starting state and action | Expected response and durable checks | Go evidence |
| --- | --- | --- |
| Telecom and utility results for revision 1 arrive after a correction. | Both return 409. Revision 2 attempts stay pending and both holds remain. | `TestE13lDelayedContactChecksCannotClearCorrection` |
| Queued ownership result arrives with a caller-supplied basis, then without one. | The basis field is refused with 400. The clean post passes, keeps the grant basis and clears the hold. | `TestE13lQueuedOwnershipKeepsDispatchGrant` |

## Controlled faults

Each fault was a separate local Go build overlay. All tests above pass on the unchanged implementation.

| Fault | Failing tests |
| --- | --- |
| Verification retry hook does nothing | Outage pilot, late results pilot |
| Risk retry hook does nothing | All three R12b retry tests and R12c case 6 |
| Accept results for any revision | Corrected application pilot, E13l delayed contact checks |
| Drop the duplicate hold on reconcile | Corrected application pilot, outage pilot (duplicate row) |
| Let staff post a provider verdict | Corrected application pilot |
| Allow a fourth attempt per cycle | Outage pilot, `TestR11cStaleScheduledAttemptIsCleared` |

## Production wiring

[TestProductionWiringRunsSchedulerAndDispatcherHooks](../../cmd/civiclevy/production_wiring_test.go)
boots the service and waits for the dispatcher to retry a due verification
and a due review alert. The alert check distinguishes the retry audit row
from the initial attempt and verifies one receipt and one receiver event.

## Limits of the registration tests

- Providers and the joint risk receiver are in-process simulations; their faults are set on the service.
- Time moves through an injected clock, not real waiting. The poll interval of the event-delivery loop is not exercised.
- These tests call the two hooks directly; the production wiring test above exercises the loop.

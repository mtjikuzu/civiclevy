# R7c and J07 evidence map

Expected outcomes come from [R7c and J07 in the registry build pack](../../specs/registry-build-pack.md). Tests are in `internal/registration` unless qualified.

## R7c approval and activation

| Actor, starting state and action | Expected response and durable checks | Go evidence |
| --- | --- | --- |
| Owner requests VAT today and PAYE on day 30 for an active business. Independent checker approves both. | Both return 200. VAT alone is a member today, with monthly frequency. Stored VAT is active with first period starting today. PAYE is approved without a schedule or activation event. | `TestR7cApproveTodayAndFutureStartsAndDueWorkIdempotent` (original) and `TestR7cPilotTableDrivenDueWork` (pilot) |
| Service runs due work on days 29, 30 and 30 again. | All return 200. Only the middle call returns the active PAYE reference. Two registrations and two day 30 memberships remain. The pilot checks stored states (approved, active, active), unchanged day 30 start and activation history counts (0, 1, 1). | Original and pilot. `TestR7cConcurrentDueWorkActivatesOnce` also checks one history row per type under concurrent runs. |
| Owner reads before VAT starts and at PAYE’s future start before due work. | Empty, then VAT only. The read leaves a protected-read audit record. | `TestR7cDatedMembershipReadAndAccess` |
| Checker and service try to activate pending VAT. Checker rejects with a reason and owner reapplies. | Activation conflicts (HTTP 409), with pending state and zero active rows. Rejection returns 200 and leaves no membership. A fresh pending reference coexists with the rejected row and its decision. | `TestR7cPendingActivationRejectedAndFreshRequestAfterRejection` |
| Contributor tries to approve their own pending request. Maker withdraws a separate pending request with a reason. | Self-approval returns 403. Withdrawal returns 200 and stores cancellation, history and a decision that survives a fresh approval. | `TestR7cIndependentDecisionsAndWithdrawalPreserveHistory` |
| Service retries approved PAYE after eligibility is lost, then restored. | Approval stays blocked with one block decision and history row across retries. Restoring employees allows activation and preserves the decision. | `TestR7cDueWorkBlockedUntilEligibilityRestoredAndIdempotentBlockNotice` |

**Limits of the two tests.** They check VAT frequency in the response only. Neither reads back the approval decision actor. `TestR7cApproveActionErrorBranches` checks that a failed decision or history write makes approval fail.

## J07 boundaries and future starts

| Actor, starting state and action | Expected response and durable checks | Go evidence and gaps |
| --- | --- | --- |
| Economically active owners register and evaluate VAT around both thresholds. | Refuse below 100,000. Require election from 100,000 to below 500,000. Allow direct selection from 500,000. Evaluations are audited. | `TestR7aVATEligibilityThresholdsOnboardingAndLaterRequests` covers 99,999.99, 100,000 and 500,000. `countrypack.TestTaxChoiceVATEligibilityBoundaries` adds 499,999.99 and 750,000 as rule checks only. **Gap** in registered profiles at those latter values. |
| Owner saves VAT with and without election, or PAYE without employees. | Invalid selections return 422. Valid voluntary and direct VAT drafts persist. Rejected PAYE adds no application. | `party.TestDraftTaxSelectionsThresholdsAndSafeReasons`, `TestR7aPayeCustomsAndResidentWithoutBusiness` |
| Checker approves future VAT. Owner submits overlapping VAT before activation. | HTTP 409 leaves the original approved VAT row as the only reservation, with unchanged history and events. | `TestR7cFutureVATJourney`. `TestR7bLaterAuthorisedRequestPersistsBatchAndEnforcesExclusivity` checks a pending reservation. `TestR7dCancellationOfUnusedApprovalReleasesReservation` checks reuse after cancellation. |
| Checker approves future VAT. Service reaches the start and runs twice. | Approved until due, then one activation and none on replay. | `TestE13tVATCalendarApprovalSchedulesActivation` passes explicit days. `TestR9bRestartCatchUpAppliesMissedDueActivationOnce` advances the clock past the start and checks one stored activation after replay. |
| Maker and checker suspend active VAT alongside income tax. Owner reads membership and retries VAT. | VAT suspended with one decision and history event. Income tax remains active. Duplicate VAT returns 409 and leaves one VAT row. | `TestR7dSuspendOneOfTwoActiveTypesKeepsSiblingEligibleAndPreventsDuplication` |
| Maker and checker reactivate cured VAT, then close it. Owner reads dated history. | Stored closure has an exclusive end. Membership is active the day before and absent on the end date. A new interval can start that day. | `TestR7dCuredSuspensionReactivatedThenClosedExclusiveEndAndNonOverlappingRequest` |
| Pack classifies separate business profiles at and just below each threshold and with trade intent. | Small, Medium and Large begin at 100,000, 1,000,000 and 10,000,000. Trade sets a Small floor, sector 4690 trade a Medium floor. | `countrypack.TestSegmentationSizeBoundariesWithoutTradeIntent`, `countrypack.TestSegmentationTradeFloorsAndExplanation`, `countrypack.TestSegmentationLowTurnover4690ExporterIsMedium`. **Gap** in persisted journey checks for the full matrix. |
| Staff read separate informal Micro and high-asset individual profiles after completion. | A Micro trader with informal activity enters the Informal group. Assets of 5,000,000 take priority, producing HNWI while stored size stays Micro. | `TestR8bApprovedTurnoverChangeKeepsBothRevisionsExplainable`, `TestR8bPersistsBothOutputDimensions`, `countrypack.TestSegmentationHighAssetIndividualReceivesHNWI` |

**Future VAT journey.** `TestR7cFutureVATJourney` follows one owner’s VAT selection from draft and submission through approval and a refused overlap. It advances the service clock to the day before the start and then to the start, checking the same reservation, history, transition events and owner notices through replay. In `test/e2e`, `TestR14bCase1TwoIndependentCleanRuns` exercises same-day activation in `journeyR7`. The R7c pilot uses future PAYE.

## Controlled faults

Each row used a separate local Go build overlay. Both tests passed on the unchanged implementation before and after the experiment.

| Fault | Original | Pilot |
| --- | --- | --- |
| Select approvals one day early | Failed on day 29 | Failed on day 29 |
| Reprocess an active registration on replay and append history without reporting another activation | Failed, 2 events instead of 1 | Failed, 2 events instead of 1 |
| Return the wrong activated reference | Failed on day 30 | Failed on day 30 |
| Omit the checker independence check | Passed | Passed |

Both approval paths use independent actors. With the guard omitted, `TestR7cIndependentDecisionsAndWithdrawalPreserveHistory` failed because self-approval returned 200 instead of 403.

# Journey test index

This index covers Registry, Filing, Accounting and Payments. The tests are the evidence. Update the links when an assertion moves. All examples use synthetic data and the fictional Republic of Example pack. CivicLevy is not ready for live use.

## Levels

| Level | Meaning |
| --- | --- |
| End to end | Tests in `test/e2e` drive the production build (real routes, real database, the event dispatcher) through the checks the journey lists. A journey spread over several tests still counts, if the tests together cover what the journey says. |
| Partly | End-to-end tests cover some of the journey. The rest is proved below that level, or not at all. The row says which part. |
| Package only | Only tests under `internal/` cover it. For the ledger these run against a real database, and the tests in `internal/wiring` also go through the production dispatcher, but none goes through the HTTP routes of the production build. |
| No test names it | No test or test comment names the journey. Where related tests exist the row points to them. |

A journey's text is not the proof. Where the text and the code disagree, the code wins and the text has been corrected (see the Filing catalogue's renames paragraph and the status note in section 6 of the build pack).

## Cross-module money journeys

These tests run liability backfill and switch all four sender families to Payments before registration. They submit synthetic bank files through the production routes, drain deliveries and verify the audit chain.

| Test | Evidence |
| --- | --- |
| [TestMoneyPathJourneyFilePayDeregisterFinalReturn](../test/e2e/money_path_journey_test.go) | A 15,000.00 VAT collection on the due day clears closure. The next day's final return opens a separate liability and leaves the original settled. |
| [TestPaidVATTransfersBetweenOffices](../test/e2e/money_lifecycle_test.go) | Both offices read the dossier, account and balance across acceptance. Access changes before Accounting receives the office update. |
| [TestFiledVATPlanClearsClosure](../test/e2e/money_lifecycle_test.go) | A filed 5,000.00 VAT debt, two simulations, a replayed booking and collections of 550.00 and 4,725.00 leave a completed plan and zero balance at closure. |
| [TestMoneyPathJourneyRefundHoldReleaseReservePay](../test/e2e/money_path_journey_test.go) | A 60,000.00 filed credit goes through hold release, reservation, claim review, funding, signature and pain.002 settlement. The cash journal, payable and closure agree. |
| [TestFiledRefundBeforeEffectiveDay](../test/e2e/money_path_journey_test.go) | After hold release, the early claim still fails with 422 because refundable net credit is zero. |
| [TestSingleAccountLifecycle](../test/e2e/money_lifecycle_test.go) | One taxpayer files VAT, pays 10,000.00, completes a plan for the remaining 5,000.00, transfers to office B and deregisters there on the same account. |

[Early payment](../test/e2e/early_payment_journey_test.go) and [posted tax awaiting its due day](../test/e2e/not_yet_due_journey_test.go) use order-linked collections. The separate early-settlement guard still injects a held reservation and a pre-effective refund because Payments blocks both. [Registry refund clearance](../test/e2e/closure_refund_test.go) follows the claim through a signed bank payout and checks confirmation with a later credit on the account.

## 1. Registry

### How the numbers fit

Three numberings are in use, and they are not the same list.

1. **The build pack's journeys** are J01 to J17 and JV (`specs/registry-build-pack.md`, section 6).
2. **The capability journeys** R1 to R14 run in one suite from `test/e2e/journeys_test.go` through the runner in `test/e2e/runner.go`, and `TestR14b*` in `test/e2e/r14b_test.go` checks the suite and runner themselves.
3. **The `TestJnn` tests** run from `TestJ09` to `TestJ53`, with gaps. Their numbers are independent of the build pack. Only J09 means the same thing in both. Several other numbers overlap with a different subject: `TestJ15` is a rejection journey (closest to J05 in the pack, while pack J15 is agent authority) and `TestJ17` is duplicate resolution (closest to J04, while pack J17 is liquidation and merger). Nothing from J18 up exists in the pack. Some tests that are not named `TestJnn` cite other numbers in their doc comments (J24, J27, J46 to J49, J52). They are listed with the number the comment gives.

The subject column below comes from each test's own doc comment.

### End-to-end tests and the journey they walk

| Test | File (`test/e2e/`) | Number the test cites | What it walks | Nearest build pack journey |
| --- | --- | --- | --- | --- |
| `TestJ09PassExpiryJourney`, `TestJ09PassConversionJourney` | `pass_journey_test.go` | J09 | Pass expiry, then conversion | J09 (same journey) |
| `TestJ15RejectionJourneyThroughHTTP` | `rejection_duplicate_test.go` | J15 | Rejection, its notice, a new application, refusal to reopen | J05 (part) |
| `TestJ17DuplicateResolutionJourneyThroughHTTP` | `rejection_duplicate_test.go` | J17 | A held application, duplicate comparison, independent resolution | J04 (part) |
| `TestJ20LegalReferralJourneyThroughHTTP` | `high_risk_senior_legal_journey_test.go` | J20 | Legal referral, opinion, decision | none |
| `TestJ21SeniorEscalationJourneyThroughHTTP` | `high_risk_senior_legal_journey_test.go` | J21 | Senior escalation with two sign-offs | none |
| `TestJ22HighRiskJourneyThroughHTTP` | `high_risk_senior_legal_journey_test.go` | J22 | High risk score, alerts, site visit, supervisor approval | J11 (alert, part) |
| `TestJ26FutureDatedVATActivationJourney` | `future_vat_journey_test.go` | J26 | Future-dated VAT activation | J07 (part) |
| `TestTaxTypeOnboardingAndDecisionJourneyThroughHTTP` | `tax_types_journey_test.go` | J24, J27 | Tax choices, voluntary VAT, mandatory types active beside pending ones, reject, withdraw, cancel a future approval | J03 and J07 (part) |
| `TestJ30CloseOneTaxTypeJourney` | `tax_type_closure_journey_test.go` | J30 | Close VAT while income tax stays active, through the ledger balance gate | J07 (part) |
| `TestSuspendAndReinstateOneTaxTypeThroughProductionBuild` | `suspension_journey_test.go` | none | Suspend and reinstate one tax type | J07 (part) |
| `TestJ33ContactChangeJourneyThroughHTTP` | `maintenance_journey_test.go` | J33 | Contact change with a one-time code | J06 (part) |
| `TestJ34AddressChangeJourneyThroughHTTP` | `maintenance_journey_test.go` | J34 | Address change held for review | J06 (part) |
| `TestJ35BankChangeJourneyThroughHTTP` | `maintenance_journey_test.go` | J35 | Bank change | J06 (part) |
| `TestJ38BranchesJourneyThroughProductionRoutes` | `branch_journey_test.go` | J38 | Add, close and reopen branches | none |
| `TestJ39OwnershipJourneyThroughProductionRoutes` | `ownership_journey_test.go` | J39 | Direct and indirect ownership, parent link, BODS export | J16 (part) |
| `TestJ40IdentityAndSpouseJourneyThroughProductionRoutes` | `identity_document_journey_test.go` | J40 | Identity document replacement, spouse link | none |
| `TestJ43RepresentativesAndMandatesThroughProductionRoutes`, `TestJ43LicensedTaxPractitionerRegistersAndActsUnderMandate`, `TestJ43MandateSectionBrowserRun` | `mandates_journey_test.go` | J43 | Representatives and mandates, licensed practitioner path, browser run | J15 (part) |
| `TestJ44CertificateJourney`, `TestJ44CertificateReplacementJourneyThroughHTTP`, `TestJ44CertificateLapseReminderJourneyThroughHTTP` | `certificate_journey_test.go`, `certificate_replacement_journey_test.go`, `certificate_reminder_journey_test.go` | J44 | Certificate issue, replacement, lapse reminder | none |
| `TestReactivateSuspendedCompanyJourneyThroughProductionRoutes` | `reactivation_dormancy_journey_test.go` | J46 | Suspend, reactivate, restricted types | J08 (part) |
| `TestDormancyAndReturnJourneyThroughProductionRoutes` | `reactivation_dormancy_journey_test.go` | J47 | Activity, dormancy on day 365, reactivation | J08 (part) |
| `TestDeregistrationJourneyThroughProductionRoutes` | `deregistration_journey_test.go` | J48 | Officer deregistration through the balance gate, TIN reserved | J08 (part) |
| `TestOwnerClosureJourneyThroughProductionRoutes` | `deregistration_journey_test.go` | J49 | Owner closure, withdrawal, approval | J08 (part) |
| `TestJ50DeathJourneyThroughProductionRoutes` | `death_journey_test.go` | J50 | Recorded death, cancelled requests, read-only deceased record | J08 (part) |
| `TestJ51SuccessionJourneyThroughProductionRoutes` | `succession_journey_test.go` | J51 | Sole trader incorporates into a new company | J17 (related, not the same flow) |
| `TestTransferJourneyThroughProductionRoutes` | `transfer_journey_test.go` | J52 | Office transfer | none |
| `TestJ53PublicChecksAndLookupPageJourney` | `public_lookup_journey_test.go` | J53 | Public checks and lookup page | J14 (part) |
| `TestR14b*` and the R1 to R14 capability suite | `r14b_test.go`, `journeys_test.go`, `runner.go` | R1 to R14 | Required capabilities, restart, recovery, denials, reports | J01, J12 (part) |

### Where each build pack journey is proved

| Build pack journey | Level | Evidence |
| --- | --- | --- |
| J01 Boot twice | Partly | `TestR14bRestartTearsDownRebuildsAndPreservesState`, `TestR14bBlankDatabaseResetEmptiesSchemaAndReappliesMigrations`, the R1 and R2 capability journeys. The impossible-threshold refusal is a package test |
| J02 One resident | Partly | R3 and R4 capability journeys, `TestRegistrationKeyboardSubmitAndDownloadOneReceipt`, `TestFieldValidationRefusesBadValuesAndAcceptsValidOnesOnProductionBuild` |
| J03 One company, four choices | Partly | `TestTaxTypeOnboardingAndDecisionJourneyThroughHTTP` walks a company with a voluntary VAT profile (turnover 100,000, import intent), not the pack's 500,000 export profile, and shows two types active and two pending. Customs and single-window checks are package tests |
| J04 Duplicate attempts | Partly | `TestJ17DuplicateResolutionJourneyThroughHTTP`; the race and parallel approvals are package tests |
| J05 Reject, return and correct | Partly | `TestJ15RejectionJourneyThroughHTTP`; correction history is in the `internal/registration` package tests |
| J06 Amend without losing identity | Partly | `TestJ33...`, `TestJ34...`, `TestJ35...`, `TestE14rSupervisorSeesThreeOfSixtyFieldsWithAttachments`, `TestE14rWalkInBankReadOnlyAndForgedEditRefused` |
| J07 Boundaries and future starts | Partly | [R7c and J07 evidence map](../docs/testing/r7c-evidence-map.md), `TestJ26FutureDatedVATActivationJourney`, `TestSuspendAndReinstateOneTaxTypeThroughProductionBuild`, `TestJ30CloseOneTaxTypeJourney` |
| J08 Age, restrict and archive | Partly | `TestDormancyAndReturnJourneyThroughProductionRoutes`, `TestDeregistrationJourneyThroughProductionRoutes`, `TestOwnerClosureJourneyThroughProductionRoutes`, `TestJ50DeathJourneyThroughProductionRoutes`, `TestReactivateSuspendedCompanyJourneyThroughProductionRoutes` |
| J09 Two light paths | Partly | `TestJ09PassExpiryJourney`, `TestJ09PassConversionJourney` |
| J10 Provider failure and recovery | Package only | [R11c and R12b evidence map](../docs/testing/r11c-r12b-evidence-map.md) |
| J11 First import | Package only | [R11c and R12b evidence map](../docs/testing/r11c-r12b-evidence-map.md) (R12b), plus the alert leg of `TestJ22HighRiskJourneyThroughHTTP` |
| J12 Account for every operation | Partly | The R13 capability journey and `TestR14b*` |
| J13 Identifier editions | Package only | `internal/registration` and `internal/countrypack` tests; no `test/e2e` test names it |
| J14 Public validity | Partly | `TestJ53PublicChecksAndLookupPageJourney` walks active, VAT, individual, malformed and suspended lookups and the lookup page. The rate limit, the disabled-sharing 503 and the auditor's view are not in it |
| J15 Agent acts, then loses authority | Partly | `TestJ43RepresentativesAndMandatesThroughProductionRoutes` and the two other `TestJ43` tests |
| J16 Who controls the company | Partly | `TestJ39OwnershipJourneyThroughProductionRoutes` |
| J17 Liquidation and merger | No test names it | `TestJ51SuccessionJourneyThroughProductionRoutes` is a related flow (a sole trader into a new company), not the liquidation or the merger of company A into B |
| JV One return | Partly | `TestFilingJ02SubmitDraftThroughHTTP`, `TestFilingJ04NilReturnThroughHTTP` and `TestMoneyPathJourneyFilePayDeregisterFinalReturn` walk filing and the ledger posting. The refusals JV lists are spread over `TestFilingJ02DraftOpenSaveAndRefuseThroughHTTP`, `TestFilingJ02ValidationThroughHTTP` and `TestFilingJ07SamePeriodTwiceThroughHTTP` |

The "Partly" and "Package only" rows were assessed from names and comments, not by checking every step of the journey text against the test. Treat a "Partly" row as "some of this is end to end and no one has counted the rest".

## 2. Filing

The Filing catalogue numbers its journeys J1 to J42 and parks J43 onward. Its own index proposed test names, and many were kept. The table lists the tests that exist. A journey is shown as end to end when a test in `test/e2e` carries its number and the test's doc comment describes the journey's spine. Catalogue steps beyond what the comment describes were not checked one by one, so read "end to end" here as "the journey has its own end-to-end test", not as "every step of the catalogue is asserted".

| Journey | Test | File (`test/e2e/`) | Level |
| --- | --- | --- | --- |
| J1 What is due after VAT registration | `TestFilingJ01ObligationsFromVATRegistrationThroughHTTP`; derivation legs `TestFilingF1bRegistrationViewFromSnapshotThroughWiring`, `TestFilingF1cRepairMissingViewFromSnapshotThroughWiring`, `TestFilingF1dObligationsFromVATRegistrationThroughWiring` | `filing_obligations_journey_test.go`, `filing_registration_view_test.go`, `filing_obligation_test.go` | End to end |
| J2 Draft, validate, submit, receipt, assessment | `TestFilingJ02DraftOpenSaveAndRefuseThroughHTTP`, `TestFilingJ02ValidationThroughHTTP`, `TestFilingJ02SubmitDraftThroughHTTP`, and `TestF1wAssessmentNoticeWaitsForAcknowledgementThroughHTTP` for the notice | `filing_return_draft_journey_test.go`, `filing_return_validation_journey_test.go`, `filing_return_submission_journey_test.go`, `filing_assessment_notice_test.go` | End to end, in several tests. The catalogue's single `TestFilingJ02DraftValidateSubmitReceiptThroughHTTP` does not exist |
| J3 Deadline second by local date | `TestFilingJ03DeadlineSecondByLocalDateThroughHTTP` | `filing_return_submission_journey_test.go` | End to end |
| J4 Nil return | `TestFilingJ04NilReturnThroughHTTP` | `filing_return_journey_test.go` | End to end |
| J5 Overdue, reminders, late return | `TestFilingF2aDailyStagesThroughDueWork`, `TestFilingF2bOverdueStageThroughDueWork`, `TestFilingF2cReminderStageThroughDueWork` | `filing_daily_test.go`, `filing_overdue_test.go`, `filing_reminder_test.go` | Partly: the overdue and reminder stages. The late return after the reminders is not part of these tests |
| J6 Amend a posted return | `TestMoneyPathJourneyAmendAndCancelOnTheRealLedger` (the ledger side); package tests in `internal/filing/f2k_test.go` | `money_path_journey_test.go` | Partly. No test is named J6 |
| J7 File the same period twice | `TestFilingJ07SamePeriodTwiceThroughHTTP` | `filing_return_journey_test.go` | End to end |
| J8 Extension: request, decide, limit, too late | `TestFilingJ08ExtensionRequestThroughHTTP`, `TestFilingJ08ExtensionDecisionThroughHTTP`; the limit is in `TestFilingJ23ExtensionLimitOverrideThroughHTTP` | `filing_extension_journey_test.go` | Partly. "Too late" is proved in `internal/filing/request_test.go` only |
| J9 Agent files in bulk | `TestFilingJ09AgentBulkFilingThroughHTTP` | `filing_agent_journey_test.go` | End to end |
| J10b Registry deregisters, then reverses | `TestFilingJ10bDeregistrationAndReversalThroughHTTP` (owner closure route) | `filing_registry_effects_journey_test.go` | End to end |
| J10c Registry changes the filing frequency | `TestF3fFrequencyChangeThroughProductionWiring` | `filing_frequency_test.go` | Partly: the cancelled monthly rows and the quarterly rows. Reminders and filing the quarter are not walked |
| J10d Compulsory registration with back periods | `TestF3gDeriveBackPeriodsOpenAtOnceWithGraceDueDate`, `TestF3gBackPeriodDueStaysAtTheLaterStatutoryDate`, `TestF3gCompulsoryStartStoresBackPeriodsAndComparesAgree` | `internal/filing/f3g_test.go` | Package only. The proposed `TestFilingJ10dBackPeriodsThroughHTTP` does not exist |
| J10e Registry changes the year end | `TestFilingJ10eYearEndChangeThroughHTTP` | `filing_registry_effects_journey_test.go` | End to end |
| J18 Anyone checks a filing receipt | Steps 1 to 3 inside `TestFilingJ02SubmitDraftThroughHTTP`; the printable receipt in `filing_receipt_document_test.go`; steps 4 to 6 in `internal/filing/f2r_test.go` | `filing_return_submission_journey_test.go` | Partly. There is no `superseded` status, and no test amends a return and then checks the first receipt |
| J19 Amend while the earlier version is in flight | `TestFilingJ19AmendmentWaitsForPriorThroughHTTP` | `filing_amendment_journey_test.go` | End to end |
| J20 The registry's gates answered by real Filing | `TestFilingJ20RegistryGatesThroughHTTP`; the registry reads and the dormancy leg in `TestFilingF2oOutstandingReturnsUseRealFilingThroughHTTP`, `TestFilingF2oUnpostedReturnsUseRealFilingThroughHTTP`, `TestFilingF2oUnavailableStoreFailsClosedThroughHTTP`, `TestFilingF2pPrepareReturnsExtendsThroughRegistryThroughHTTP`, `TestFilingF2pStaleViewRefusesRegistryPrepareThroughHTTP`, `TestFilingF2qAcceptedFilingCountsAsRegistryActivityThroughHTTP` | `filing_registry_gates_journey_test.go`, `filing_registry_reads_journey_test.go`, `filing_registry_prepare_journey_test.go`, `filing_activity_journey_test.go` | End to end |
| J22 Holiday calendar changes | `TestFilingJ22HolidayCalendarChangeThroughHTTP` | `filing_obligations_journey_test.go` | End to end |
| J23 Senior override of the extension limit | `TestFilingJ23ExtensionLimitOverrideThroughHTTP` | `filing_extension_journey_test.go` | End to end |
| J28 Assessment fails a statutory check | `TestFilingJ28RejectionAndCorrectionThroughHTTP` | `filing_rejection_journey_test.go` | End to end |
| J30 Arithmetic error corrected | `TestFilingJ30ArithmeticAutoCorrectionThroughHTTP` | `filing_officer_journey_test.go` | End to end |
| J32 Group extension | `TestFilingJ32GroupExtensionThroughHTTP` | `filing_extension_journey_test.go` | End to end |
| J34 Six nil returns | `TestFilingJ34ChronicNilSignalThroughHTTP` | `filing_nonfiler_journey_test.go` | End to end |
| J37 Performance report | `TestFilingJ37PerformanceReportThroughHTTP` | `filing_report_journey_test.go` | End to end |
| J14 Paper path | `TestFilingJ14PaperPathThroughHTTP` | `filing_paper_journey_test.go` | End to end |
| J40 Allocation to the least loaded officer | `TestFilingJ40AllocationThroughHTTP` | `filing_paper_journey_test.go` | End to end |

These journeys have no test or test comment that names them: J10a, J11, J12, J13, J15, J16, J17, J21, J24, J25, J26, J27, J29, J31, J33, J35, J36, J38, J39, J41 and J42. Related end-to-end tests exist for some. `TestA1xRefusedReplacementRetriedThroughFilingAPI`, `TestA1xRestoredRefundReturnHandoffFlagThroughFilingAPI` and `TestA1xSecondRefusalThroughFilingAPI` (`filing_handoff_edges_test.go`) use the dispatcher for requests and replies, including refusal, retry and restoration of a held credit. `TestFilingJ19AmendmentWaitsForPriorThroughHTTP` covers the Accounting-unavailable case that J11 describes. `TestFilingBoundaryOnProductionBuild` and the `TestHarness*` tests check the platform, not a journey.

## 3. Ledger

Ledger tests use both JL and JP identifiers. A Payments test can prove one step of a ledger journey while setting up another step directly. Links below point to the assertions. A direct handoff seeds a ledger posting without filing a return. Simulated credits and reservations exercise delivery without proving the corresponding payment capture or claim request.

"Package evidence" names the test files where the journey's behaviour is tested, taken from the file names and the items each journey lists. A file named there is where to look, and does not show that every step of the journey is covered.

| Journey | Level | End-to-end evidence | Package evidence |
| --- | --- | --- | --- |
| JL1 Open the correct account once | Partly | `TestJL2TaxpayerAccountReads` (accounts open on activation); the money-path tests open accounts at the first posting | `internal/accounting/accounts_test.go`, `account_read_test.go`. The activation and first-posting race is package only |
| JL2 Post a debit, a credit and a nil version | Partly | `TestJL2TaxpayerAccountReads`; `TestFilingJ04NilReturnThroughHTTP` (zero handoff, one posting); `TestMoneyPathJourneyFilePayDeregisterFinalReturn`; `TestEarlyRefundJourneyNeverShowsADebit`. No single test walks all three | `posting_test.go`, `assessment_test.go` |
| JL3 Recover without paying or notifying twice | Partly | `TestA1xRefusedReplacementRetriedThroughFilingAPI`, `TestA1xSecondRefusalThroughFilingAPI`, `TestJL61AccountingCutover` (restart keeps every journal reference) | `handoff_receiver_test.go`, `handoff_intake_test.go`, `posting_identity_test.go` |
| JL4 Replace a partly paid return, cancel and restore | Partly | `TestMoneyPathJourneyAmendAndCancelOnTheRealLedger` (amend, cancel, restore). Money already paid and freed is not walked | `assessment_reversal_test.go`, `reversal_test.go` |
| JL5 Replace a deemed or provisional amount | Package only | none | `assessment_test.go`, `assessment_reversal_test.go`, `recalculation_test.go` |
| JL6 Allocate partial payments, settle, keep the excess | Partly | [JP08 leaves 800.00 open](../test/e2e/payments_jp08_test.go#L214) and [settles the order with 200.00 unspent](../test/e2e/payments_jp08_test.go#L224). The liability comes from a direct handoff. `TestMoneyPathJourneyFilePayDeregisterFinalReturn` covers full payment on the due day. | Package tests cover oldest-debt priority and original due dates. `allocation_post_test.go` (cites JL6), `internal/wiring/receipt_test.go` (cites JL6 and JL33) |
| JL7 Age and clear a suspense receipt | Partly | [JP04 holds an unmatched credit with its bank day](../test/e2e/payments_jp04_test.go#L201), [requires ledger officers to clear it](../test/e2e/payments_jp04_test.go#L294) and [checks the journal](../test/e2e/payments_jp04_test.go#L413) and [replay](../test/e2e/payments_jp04_test.go#L507). | Package tests cover ageing and the recalculation queue. `TestJL7SuspenseClearanceUsesBankDayAndQueuesRecalculation` in `suspense_clearance_test.go`, `suspense_test.go` |
| JL8 A cleared payment bounces | Partly | [JP05 checks one reversal, reopened debt and one penalty](../test/e2e/payments_jp05_test.go#L549). [JP27 compares the reversed cheque, receipt and cash journal](../test/e2e/payments_jp27_test.go#L479). Both seed liabilities by direct handoff. | Package tests cover original due dates and charge restatement. `dishonour_test.go`, `payment_reversal_test.go`, `problem_payment_test.go` |
| JL9 Keep advance credits in their year | Partly | [JP08 verifies 500.00 of unspent advance credit and both period boundaries](../test/e2e/payments_jp08_test.go#L297). | Package tests cover applying the credit to a later assessment. `advance_test.go` (cites JL9), `earmark_test.go` |
| JL10 Charge lateness once on the correct dates | Package only | none | `late_filing_test.go`, `late_payment_penalty_test.go`, `penalty_test.go` |
| JL11 Run daily interest over a rate change | Package only | none | `charges_test.go`, `charge_run_handler_test.go`, `charge_test.go` |
| JL12 Correct ninety charged days across closed months | Package only | none | `recalculation_test.go` (cites JL12) |
| JL13 Freeze one tax and still open a non-filer case | Package only | none | `relief_hold_test.go`, `hold_test.go`, `internal/wiring/accounting_relief_test.go` |
| JL14 Separate audit debt, disputed principal and a deposit | Package only | none | `dispute_test.go`, `earmark_test.go`, `internal/wiring/disputes_test.go` |
| JL15 Honour an instalment plan, then default or waive | Partly | [JP20 completes the plan with statement payments](../test/e2e/payments_jp20_test.go#L652). [JP21 defaults after grace](../test/e2e/payments_jp21_test.go#L556) and [checks accelerated debt](../test/e2e/payments_jp21_test.go#L642). Both start with filed VAT. JP21 uses [order-linked bank collections](../test/e2e/payments_jp21_test.go#L255). | Package tests cover waiver postings. `plan_activation_test.go`, `plan_allocation_test.go`, `plan_settlement_test.go`, `plan_termination_test.go`, `waiver_test.go` |
| JL16 Carry a credit and protect a held claim | Partly | `TestMoneyPathJourneyRefundHoldReleaseReservePay` checks the held credit through payout and closure. [JP14 checks the held claim](../test/e2e/payments_jp14_test.go#L587) and [release](../test/e2e/payments_jp14_test.go#L675) with simulated payment credits. | Package tests cover carry-forward accounting. `refund_hold_test.go`, `credit_reservation_test.go`, `refundable_balance_test.go` |
| JL17 Offset all arrears before a single net refund | Partly | [JP10 matches an income-tax set-off and residual payable](../test/e2e/payments_jp10_test.go#L665) after adopting a simulated reservation. [JP22 offsets the last instalments first](../test/e2e/payments_jp22_test.go#L227) and [checks three set-offs and no payable](../test/e2e/payments_jp22_test.go#L366) after [simulated reservation and adoption](../test/e2e/payments_jp22_test.go#L156). | Package tests cover full priority across all collectible debts. `set_off_test.go`, `refund_settlement_test.go` |
| JL18 Pay delay interest only for eligible days | Partly | [JP24 checks eligible intervals](../test/e2e/payments_jp24_test.go#L335), [five days of interest and replay](../test/e2e/payments_jp24_test.go#L404) and [the settled payable and journal](../test/e2e/payments_jp24_test.go#L678). It seeds credits through the simulator. [Floor, cap and rate cases](../test/e2e/payments_jp24_test.go#L760) use direct ledger instructions. | Package tests cover the refund ageing report. `refund_interest_test.go`, `refund_report_test.go` (cites JL18 and JL29), `internal/wiring/payments_test.go` |
| JL19 Report impairment without erasing legal debt | Package only | none | `impairment_test.go`, `impairment_job_test.go`, `write_off_test.go` |
| JL20 Make, reject, approve and correct a manual journal | Package only | none | `adjustment_test.go`, `request_decision_test.go`, `journal_lock_test.go` |
| JL21 Reconcile Treasury cash and trace a missing sweep | Package only | none | `TestJL21MissingBankLineRecordedOnceInApprovedRange` in `four_stream_test.go`, `bank_reconciliation_test.go` |
| JL22 Seal November, correct later, control reopening | Partly | `TestJL22AccountingPeriod`, `TestJL22CloseRefusesRunningMonthAndOpenDifference` (close refusals and the close vote). Refusing a later entry into a sealed month is package only | `period_test.go` (cites JL22), `period_close_test.go` |
| JL23 Reproduce the old statement and the corrected basis | End to end | `TestJL23InterimStatementAsOf` (before and after the recording cutoff, a past statement) | `interim_statement_test.go` |
| JL24 Explain the balance behind a clearance and verify a signed statement | End to end | `TestJL24SignedStatementVerification` (public verification, a one-byte change rejected); the registry gate answered from the journal in `TestA1sSuspensionClearanceReadsLedger` | `statement_issue_test.go` |
| JL25 Give suspension and transfer the correct balance | End to end | `TestA1sSuspensionClearanceReadsLedger`, `TestA1sOfficeTransferReadsLedger`, `TestA1sOfficeTransferIncompleteLedger`, `TestA1sBalanceFreshnessAcrossUTCMidnight`, `TestNotYetDueJourneyDeregistrationWaitsAndSuspensionAndTransferShowIt` | `internal/registration/e16h_test.go` |
| JL26 Deregister only after business confirmation | End to end | `TestA1tDeregistrationDebitOnOneOfTwoTaxTypes`, `TestA1tDeregistrationPassesExplicitZerosAndLatePosting`, `TestA1tDeregistrationDoesNotPassOnMissingAccount`, `TestA1tSuccessionReadsPredecessorAtItsCutoff`, `TestDeregistrationJourneyThroughProductionRoutes` | none needed |
| JL27 Race two writers and recover the original reply | Package only | none | `posting_identity_test.go`, `credit_reservation_test.go`, `journal_lock_test.go` |
| JL28 Translate a foreign currency receipt | Package only | none | `fx_test.go`, `internal/wiring/fx_test.go` (cites JL28, goes through the dispatcher) |
| JL29 Recompute the reported indicators | Package only | none | `refund_report_test.go` (cites JL29), `report_snapshot_test.go`, `arrears_test.go` |
| JL30 Resume after a crash and reconstruct every balance | Partly | `TestJL30ProjectionReconciliation` (clean run, altered projection, difference, incomplete balance). Resuming jobs from checkpoints is package only | `projection_reconciliation_test.go`, `chain_verification_test.go`, `job_test.go` |
| JL31 Find a posting leaf and resolve its rule | Partly | `TestJL31LedgerChart` (search and tree). One rule per kind, and a missing rule stopping a posting, are package only | `chart_search_test.go`, `chart_handler_test.go`, `posting_test.go` |
| JL32 Commit one entry to both views or to neither | Package only | none | `posting_test.go`, `voucher_test.go` |
| JL33 Issue six receipts and route uncertain cash | Partly | [JP02 verifies a signed bank receipt](../test/e2e/payments_jp02_test.go#L429). [JP04 keeps an uncertain receipt unallocated](../test/e2e/payments_jp04_test.go#L238). [JP08 checks the non-tax journal](../test/e2e/payments_jp08_test.go#L417). [JP27 checks cheque clearing](../test/e2e/payments_jp27_test.go#L315). | Package tests cover the complete six-channel receipt matrix. `receipt_test.go`, `internal/wiring/receipt_test.go` (cites JL6 and JL33) |
| JL34 Clear in four tiers and stop the next sweep | Package only | none | `credit_sweep_test.go`, `credit_reallocation_test.go`, `reallocation_test.go` |
| JL35 Calculate CE-01 to CE-05 at one cutoff | Partly | `TestJL35ConsolidatedBalanceAfterActivation` (activated account and posted balance). The live, as-of and rebuilt agreement is package only | `balance_query_test.go`, `balance_effective_test.go`, `consolidated_statement_test.go` |
| JL36 Assess four penalty kinds and remit once | Package only | none | `penalty_journal_test.go`, `waiver_test.go`, `late_filing_test.go` |
| JL37 Send a journal back and preserve a gapless series | Package only | none | `voucher_test.go`, `request_decision_test.go` |
| JL38 Write debt off the books and reinstate it | Package only | none | `write_off_test.go`, `reinstatement_test.go` |
| JL39 Grant at most two payment extensions | Partly | `TestJL39TaxpayerRequestsPaymentExtension` (a request, a grant that moves the payment date one calendar month). The limit and the penalty dates are package tests | `TestJL39MonthlyPaymentExtensionsAndLimit`, `TestJL39PendingPaymentExtensionExcludesAnother` in `payment_extension_test.go`; `TestJL39ExtensionChargeDates` and three others in `payment_extension_charges_test.go` |
| JL40 Attribute and resolve problem cheques | Partly | [JP27 verifies a dishonoured cleared cheque](../test/e2e/payments_jp27_test.go#L388), [keeps a deposit-only dishonour out of the ledger](../test/e2e/payments_jp27_test.go#L436) and [counts one penalty](../test/e2e/payments_jp27_test.go#L494). [JP05 closes a bank problem without reversal](../test/e2e/payments_jp05_test.go#L393). Both use seeded liabilities. | Package tests cover all four source classes and the authority-error fee exemption. `problem_payment_test.go`, `internal/wiring/problem_payment_test.go` and `payments_test.go` (cite JL40) |
| JL41 Reserve credit, post one child, release only the residual | Partly | [JP09 checks the reservation](../test/e2e/payments_jp09_test.go#L367). [JP12 checks the set-off, settled residual and disbursement](../test/e2e/payments_jp12_test.go#L973). [JP13 checks returned credit and lock release](../test/e2e/payments_jp13_test.go#L507) after rejection or recall, including [replay](../test/e2e/payments_jp13_test.go#L655). JP12 uses account orders and bank statements. JP13 uses simulated starting credits. | Package tests cover child posting identities and reservation races. `refund_return_test.go`, `refund_settlement_test.go` (cite JL41), `internal/wiring/payments_test.go` |
| JL42 Post activation, service and acceleration of a plan | Partly | [JP20 checks rebooking](../test/e2e/payments_jp20_test.go#L593) and [settlements against ledger balances](../test/e2e/payments_jp20_test.go#L635). [JP21 counts default events](../test/e2e/payments_jp21_test.go#L584) and [checks acceleration](../test/e2e/payments_jp21_test.go#L642) after bank collections. [JP22 checks a reduced schedule](../test/e2e/payments_jp22_test.go#L247) after adopting a simulated reservation. JP22 files VAT and annual income tax, and [compares both allocation orders](../test/e2e/payments_jp22_test.go#L514) using a bank collection. | Package tests cover interest recognition on each payment. `plan_activation_test.go`, `plan_allocation_test.go`, `plan_termination_test.go` |
| JL43 Book authorised delay interest and tourist refunds | Partly | [JP24 checks credited interest and disbursement](../test/e2e/payments_jp24_test.go#L678) on simulated starting credits. [JP29 pays by batch](../test/e2e/payments_jp29_test.go#L282), [card and cash desk](../test/e2e/payments_jp29_test.go#L338) and [operator reimbursement](../test/e2e/payments_jp29_test.go#L367), then [compares ledger amounts and replays a message](../test/e2e/payments_jp29_test.go#L471). | Package tests cover both sides of each balanced entry. `tourist_refund_test.go`, `refund_interest_test.go`, `internal/wiring/payments_test.go` (cites JL43) |
| JL44 Deliver an interim and a consolidated statement | Partly | `TestJL44ConsolidatedStatement`. Issue and delivery with a digest are package only | `interim_statement_test.go`, `consolidated_statement_test.go`, `statement_issue_test.go` |
| JL45 Post private ledger vouchers and expand cash lines | Partly | `TestJL45PrivateVoucherPostsDebitsFirst`, `TestJL45CashJournal`. Late bank references are package only | `ledger_voucher_test.go`, `cash_journal_test.go`, `cash_reference_test.go` |
| JL46 Follow twelve months from GL to source | End to end | `TestJL46LedgerInquiry` (drill-down, monthly balances, opening equals previous close) | `ledger_inquiry_test.go` |
| JL47 Ingest three ISO 20022 feeds and CSV once | Package only | none | `bank_feed_test.go`, `bank_statement_test.go` |
| JL48 Match four streams and approve the weekly reconciliation | Package only | none | `TestJL48FourStreamsAgree` in `four_stream_test.go`, `bank_match_test.go`, `bank_line_match_test.go` |
| JL49 Close the fiscal year in guarded stages | Partly | `TestJL49TrialBalanceRequiresCurrentTotalsForFinalRead`. The stages and the lock are package only | `fiscal_year_close_test.go`, `fiscal_year_lock_test.go` (cites JL49) |
| JL50 Reconstruct the three IPSAS statements | Package only | none | `financial_statement_test.go`, `financial_position_test.go`, `financial_cash_flow_test.go` (cite JL50) |
| JL51 Revise a budget with a traceable approval | Package only | none | `revenue_budget_test.go` |
| JL52 Explain a budget variance using cash evidence | Package only | none | `budget_execution_test.go` (cites JL52) |
| JL61 Cut over from the simulation with a handoff in flight | End to end | `TestJL61AccountingCutover` (restart keeps journal references, in-flight handoff answered once, rollback refused, import report) | `simulation_cutover_test.go`, `mode_regression_test.go`, `import_check_test.go` |

Of the 53 ledger journeys above, 6 reach end to end, 25 have partial coverage and 22 have package tests only. Package paths are under `internal/accounting/` unless the row specifies another directory.

## 4. Payments

The Payments suite uses JP01 to JP33. The earlier JL53 to JL60 numbers describe related steps, with no one-to-one correspondence. The links identify what the tests actually exercise.

| Ledger topic | Payments evidence and limits |
| --- | --- |
| JL53 Plan approval and completion | [JP20 down payment](../test/e2e/payments_jp20_test.go#L377) and [completion](../test/e2e/payments_jp20_test.go#L652), [JP21 reviewed variable schedules](../test/e2e/payments_jp21_test.go#L381). Filed returns supply arrears. |
| JL54 Missed instalment | [JP21 grace and reminder](../test/e2e/payments_jp21_test.go#L517), [two-officer decision](../test/e2e/payments_jp21_test.go#L687) and [accelerated balance](../test/e2e/payments_jp21_test.go#L642). Plan orders are paid by bank statement. |
| JL55 Credit floor and set-off | [JP09 refuses below-floor claims](../test/e2e/payments_jp09_test.go#L251), [JP10 checks the net payable](../test/e2e/payments_jp10_test.go#L665), [JP22 checks a fully offset claim](../test/e2e/payments_jp22_test.go#L366). [JP15 checks automatic claims and carry-forward](../test/e2e/payments_jp15_test.go#L74) for filed VAT credits. |
| JL56 Net payout | [JP12 checks the batch file](../test/e2e/payments_jp12_test.go#L533), [status replay](../test/e2e/payments_jp12_test.go#L643) and [Registry confirmation](../test/e2e/payments_jp12_test.go#L872). [JP13 checks returned credit](../test/e2e/payments_jp13_test.go#L507). JP12 uses bank collections and JP13 uses simulated credits. |
| JL57 Refund clocks | [JP14 starts the clock](../test/e2e/payments_jp14_test.go#L379), [checks elapsed time](../test/e2e/payments_jp14_test.go#L463) and [JP24 checks eligible intervals](../test/e2e/payments_jp24_test.go#L335). Simulated credits fund the examples. |
| JL58 Tourist claim intake | [JP28 exercises desk and bulk intake, replay and refusals](../test/e2e/payments_jp28_test.go#L93). No payout occurs here. |
| JL59 Inspection and payout | [JP29 covers exit validation and inspection](../test/e2e/payments_jp29_test.go#L220) and [reconciles paid claims](../test/e2e/payments_jp29_test.go#L471). The bank outcome comes from a test status file. |
| JL60 Order, matching and notification | [JP01 issues and looks up an order](../test/e2e/payments_jp01_test.go#L63), [JP02 checks the owner notice](../test/e2e/payments_jp02_test.go#L470) and [statement match](../test/e2e/payments_jp02_test.go#L719), [JP04 checks the damaged reference](../test/e2e/payments_jp04_test.go#L201). These are synthetic bank files. |

## 5. Where this leaves the registry's legacy Filing instructions

The registry still publishes its version 1 Filing instructions (pause, final period, restore) beside the facts Filing now derives obligations from (`internal/wiring/filing_instructions.go`). This lets tests compare the instructions with the derived obligations.

# CivicLevy Filing: journey catalogue

Companion to [filing-test-plan.md](filing-test-plan.md) (task `cl-filing-test-plan`, written 2026-12-24 against `mtjikuzu/civiclevy` at `246a728`, with `origin/main` at `0733b73` checked for changes to the harness).

This file is the full catalogue of Filing journeys: every connected taxpayer, agent and officer workflow the Filing PRD implies, and how each one is proved. The roadmap for building Filing is [roadmap-filing-v1.md](roadmap-filing-v1.md). This catalogue does not repeat it. Where the two meet, this file names the review's stage and slice (for example "slice 1.4") and the roadmap names the journey (for example "J7").

---

## 0. How to read this

**A journey** is one workflow that a real person or system walks from start to finish. It is proved when one test run walks the same path, in order, on one database, and checks the answers, the stored state and the published events at every step.

**Proof levels** are the registry's, unchanged:

| Level | Meaning | Score |
|---|---|---|
| P | One run walks the journey's spine over real HTTP against the production build (`wiring.Build`, `wiring.Routes`, `wiring.NewHTTPServer`), in `test/e2e` | 95 |
| K | One package test walks it through real routes and a real database, but the server is assembled by the test | 85 |
| S | The halves are proved separately and never joined in one run | 65 |
| N | Only a direct function call, or nothing | 35 |

A journey is graded on its spine. A journey that is missing a step or a validation that this catalogue names stays at K, even if a production-build test exists. Side steps proved one layer down are listed as gaps, not hidden.

**Risk** weights the confidence figure: high counts three times, medium twice, low once. High means money, a legal date, or state that crosses a module boundary.

**Each journey lists:** actors; preconditions and seed state; the steps as API calls with the field-named validations and structured refusal reasons asserted at each step; the durable state and events asserted; the time travel needed; effects across modules (registry events in, simulated Accounting and enforcement out); risk; FIL requirements covered; and the target proof level with the test name and file.

**Step notation.** `[actor] METHOD route -> status`, then what is asserted. A refusal is always asserted as: status, `application/problem+json`, the `errors[]` entry's `pointer` and `reason`, and a non-empty `detail`. That is exactly what the existing helpers check (`journeyAssertIssue` for 422 and `checkConflictProblem` for 409, `test/e2e/journey_harness_test.go:160`).

**Names are assumptions, behaviour is not.** Routes come from the review's illustrative API surface (review section 4.5). Reason codes come from the review's proposed list plus the few this catalogue has to add, all gathered in section 1.6. If the roadmap fixes a different name, the roadmap wins and one test constant changes. What must not change is the behaviour each step asserts.

**Test names** use the prefix `TestFilingJNN` because the registry already has tests named `TestJ09...` and `TestJ44...` for its own journey numbers. All Filing journey tests live in package `e2e` under `test/e2e/filing_*_test.go` so they share the existing harness.

**Names proposed, names built.** The Test and File columns of the index in section 2 are the names proposed when this catalogue was written. Many were kept, some were split or renamed, and some journeys have no test of that name. [The journey test index](journey-test-index.md) lists the tests that exist, the journey each walks and the level it reaches, and it is the place to look first. The reason names in section 1.6 and in the steps below are the names the code uses (see the renames paragraph under the 409 table); the contract of record for routes, field names and reasons is `api/openapi.yaml` and `api/asyncapi-filing.yaml`.

---

## 1. Shared ground

### 1.1 Actors

| Short name | Who | Harness token today | Notes |
|---|---|---|---|
| T | The taxpayer acting for itself | `applicant-1` | The person who registered the taxpayer |
| T2 | A second, unrelated taxpayer | `applicant-2` | Used for "not yours" refusals and for pairs |
| G | A registered agent holding a mandate from T | the representative principal already used by `test/e2e/mandates_journey_test.go` | Mandate actions come from the pack; today the only filing action is `file_vat_return` |
| M | Officer who proposes (maker) | `maker-a` | Office A |
| C | Officer who decides (checker) | `checker-a` | Office A; never the same person as the proposer |
| C2 | A second checker | `checker-a2` | For "two deciders race" cases |
| SUP | Supervisor | `checker-supervisor-a`, `supervisor-b` | Requeues dead letters today |
| AUD | Auditor | `auditor-a` | Reads deliveries |
| SVC | The service principal that runs daily work | `service` | `POST /api/v1/due-work` |
| PUB | Anyone, no token | none | Public receipt check |
| INT, CAP1, CAP2, DSUP | Counter intake officer, first and second capture officers, data entry supervisor | new, stage 7 | Added through the pack role list when the paper slices need them |
| ENF, ENFM | Enforcement officer and enforcement manager | new, stage 6 | Same |
| SNR | Senior approver (the PRD's "general manager") | new, stage 5 | Mapped onto the existing approval levels, not a parallel mechanism |

New principals are added the way the harness already adds its own (`journeyPrincipals()` on top of `wiring.DemoPrincipals()`), through the existing identity seam. No Filing data is ever created through a seam.

### 1.2 Clock and calendar

Every app in the harness starts at `2026-12-15T12:00:00Z` on a `mutableClock` (`test/e2e/harness_test.go:175`). The shipped pack is the fictional Republic of Example: time zone UTC, VAT monthly, rate 10, due day 20, weekends Saturday and Sunday, one holiday on 2026-01-01.

Weekdays below were computed, not assumed (the command is in `filing-test-plan.md`, section 12).

| Fact | Date | Weekday |
|---|---|---|
| Harness start; VAT effective date in most seeds | 2026-12-15 | Tuesday |
| December 2026 period | 2026-12-01 to 2027-01-01 (end exclusive) | |
| December period opens for filing | 2027-01-01 | Friday |
| December period statutory due date; no shift | 2027-01-20 | Wednesday |
| January 2027 period statutory due date | 2027-02-20 | Saturday |
| January period effective due date on the shipped pack | 2027-02-22 | Monday |
| January period effective due date when 2027-02-22 is a holiday (test pack) | 2027-02-23 | Tuesday |
| February 2027 period: statutory, then effective | 2027-03-20, then 2027-03-22 | Saturday, then Monday |
| March 2027 period due date; no shift | 2027-04-20 | Tuesday |
| Reminder days for the December period: 7 before, 1 before, 1 after, 30 after, 60 after | 2027-01-13, 01-19, 01-21, 02-19, 03-21 | |
| 45 days late on the December period | 2027-03-06 | Saturday |
| Day 91 overdue on the December period | 2027-04-21 | Wednesday |
| December due date plus a 30 day extension | 2027-02-19 | Friday |

The January 2027 period is the PRD's own FIL-002 example (statutory date on a Saturday, holiday on the Monday, effective date on the Tuesday), so no artificial dates are needed.

**Time travel rules.**

1. The clock moves only by `clock.Set`. No test sleeps to let time pass.
2. A jump is not a tick. After a jump across a local midnight the test runs the daily work once, through the same route the scheduler uses (`POST /api/v1/due-work`, token `service`), and asserts that a second run on the same day changes nothing.
3. A jump that skips several days must produce the same end state as stepping day by day. J5 proves this once.
4. Delivery retry delays are driven by the same clock (the dispatcher takes the injected clock), so a one minute backoff is a clock jump plus one poll, never a real wait.

### 1.3 Seed states

Every seed is built only through production routes and production wiring: the same HTTP calls a client would make, with events carried by the real dispatcher. Nothing is inserted into a Filing table by a test.

| Seed | State | Built by |
|---|---|---|
| S1 | T is an approved taxpayer with VAT active, monthly, effective 2026-12-15; Filing's view of the registration is current | Existing helpers `registerAndApproveTaxpayer` and `activateVAT` (`test/e2e/journey_harness_test.go:228`, `:283`) on an app started with event delivery; then wait until `GET /api/v1/registrations/{registration_reference}/obligations` answers 200 |
| S2 | S1, plus the December 2026 return filed on time and posted | S1; clock to `2027-01-05T09:00:00Z`; daily work; draft, submit; wait until the version reads `posted` (the simulated Accounting receiver has acknowledged) |
| S3 | S1, plus the December obligation overdue | S1; clock to `2027-01-21T02:00:00Z`; daily work |
| S4 | S1, plus agent G with an accepted mandate from T that includes `file_vat_return` | The steps of the existing mandates journey (register the representative, register the agent, offer, accept) |
| S5 | S2, plus an amendment posted as version 2 | S2; `POST /api/v1/returns/{return}/amendments`; wait for `posted` |
| S6 | Two taxpayers T and T2, each in S1 | S1 twice in one app |

A new helper `fileVATReturn(t, a, taxpayer, period, figures)` wraps the S2 calls. It uses only public routes, so every journey that starts from S2 also re-proves the filing path.

### 1.4 Standard return figures

The first release has one return type, monthly VAT, with the PRD's five example fields. Money is written the way the registry writes money on the wire, at the pack's scale of 2.

| Set | `box_01_std_sales` | `box_02_output_vat` | `box_03_input_vat` | `box_04_import_vat` | `box_05_net_tax_due` | Used for |
|---|---|---|---|---|---|---|
| F1 | 250000.00 | 25000.00 | 9000.00 | 1000.00 | 15000.00 | The ordinary case |
| F2 | 600000.00 | 60000.00 | 15000.00 | 2500.00 | 42500.00 | The PRD's FIL-040 amount |
| F3 | 250000.00 | 25000.00 | 12000.00 | 1000.00 | 12000.00 | Amendment of F1 (input VAT raised by 3000.00) |
| F0 | 0.00 | 0.00 | 0.00 | 0.00 | 0.00 | Nil |
| F4 | 100000.00 | 10000.00 | 9500.00 | 0.00 | 500.00 | Trips the input to output ratio warning |
| F5 | 100000.00 | 10000.00 | 30000.00 | 0.00 | -20000.00 | A refund claim |
| F6 | 150000.00 | 15000.00 | 9000.00 | 0.00 | 5000.00 (wrong; right answer 6000.00) | The PRD's FIL-037 arithmetic error |

Rules the figures exercise: `box_02_output_vat` is `box_01_std_sales` times the rate in force for the period (10 on the shipped pack), rounded half up at the pack scale; `box_05_net_tax_due` is `box_02_output_vat` minus `box_03_input_vat` minus `box_04_import_vat`.

### 1.5 What every step asserts

1. **The answer.** Status, media type, and the body fields the step names.
2. **A refusal changes nothing.** Each journey keeps one comparable snapshot struct (the pattern in `test/e2e/certificate_replacement_journey_test.go`): counts of obligations by state, returns, versions by state, the standing version, handoffs by state, simulated Accounting postings and reversals, notices by family, Filing outbox events by type, and history rows. After a refused step the snapshot must equal the snapshot before it.
3. **Exactly once.** After an accepted step, the counts move by exactly the stated amount. "At least one" is never an assertion.
4. **History.** Every accepted command and every refusal leaves the history row the architecture rules require, with actor and time from the injected clock.
5. **Read back through the API.** State is read through Filing's own routes first. SQL is used only for things no route exposes: the simulated neighbours' received rows, the outbox, and delivery rows (as the existing journeys do with `event_delivery`).

### 1.6 Names this catalogue assumes

**Routes** are the review's (section 4.5). The ones used most:

| Purpose | Route |
|---|---|
| What is due for one registration, or for a taxpayer across registrations | `GET /api/v1/registrations/{registration_reference}/obligations`, `GET /api/v1/taxpayers/{tin}/obligations` |
| One obligation | `GET /api/v1/obligations/{obligation}` |
| The form in force on a date | `GET /api/v1/return-definitions/{return_type}?date=` |
| Start a return; save the draft | `POST /api/v1/obligations/{obligation}/returns`, `PUT /api/v1/returns/{return}/draft` |
| Check without filing | `POST /api/v1/returns/{return}/validation` |
| File | `POST /api/v1/returns/{return}/submission` |
| Read | `GET /api/v1/returns/{return}`, `/versions`, `/versions/{n}`, `/versions/{n}/assessment`, `/versions/{n}/comparison?with=` |
| Amend | `POST /api/v1/returns/{return}/amendments` |
| Extensions | `POST /api/v1/obligations/{obligation}/extension-requests`, `POST /api/v1/extension-requests/{request}/decision` |
| Receipt check | `GET /api/v1/filing-receipts/{reference}/verification` |
| Daily work | `POST /api/v1/due-work` (exists today) |
| Deliveries and dead letters | `GET /api/v1/deliveries?subject=&destination=`, `POST /api/v1/deliveries/dead-letters/{id}/requeue` (exist today, `internal/delivery/handler.go:25-26`) |

**Conflict reasons (409).** From the review: `obligation_not_open`, `return_already_filed`, `version_in_flight`, `extension_limit_reached`, `extension_too_late`, `mandate_scope_missing`, `electronic_filing_required`, `registration_not_eligible`, `registration_view_not_ready`. Already published by the registry and reused: `stale_revision`, `idempotency_key_conflict`, `idempotency_in_progress`, `unposted_return`, `overdue_unfiled_period`. Added by this catalogue because a journey needs to tell the case apart:

| Reason | When | Pointer |
|---|---|---|
| `return_already_exists` | A return is started for an obligation that already has a draft | `/obligation` |
| `extension_already_pending` | A second extension request while one is undecided | `/obligation` |
| `invalid_state` | A decision on a request that is no longer `proposed` (the registry's reason, reused) | `/request` |
| `definition_not_found` | No form is in force for the period (a missing rule fails loudly). A 422 field issue, not a 409 | `/return_type` |
| `version_in_flight` | An officer action that needs the version settled first (cancellation approval, revision) | `/version` |
| `obligation_cancelled` | Filing against a period removed by a registry change | `/obligation` |
| `authority_initiated_not_cancellable` | Cancellation asked for an authority-initiated assessment | `/return` |
| `count_mismatch` | Paper: physical count differs from system count | `/physical_count` |
| `capture_pass_taken` | Paper: the capture pass is already held by another officer | `/pass` |
| `deemed_not_eligible` | Deemed assessment on an obligation that is not overdue, has an active return, or is of an ineligible tax type | `/obligation` |
| `already_issued` | Paper: a pre-populated return already exists for the obligation (J42). A second print of a fact-of-filing receipt is not refused: the print route records a reprint and marks the copy | `/obligation` |

**Field reasons (422).** Reused from the registry: `required`, `missing`, `invalid_format`, `invalid_date`, `invalid_money`, `unknown_code`, `too_long`, `mismatch`, `not_allowed`, `invalid_tin`, `future_date`. Added:

| Reason | Meaning |
|---|---|
| `unknown_field` | A field the form in force does not define |
| `negative_not_allowed` | A money field that may not be below zero |
| `total_mismatch` | A total that does not equal its parts (`/fields/box_05_net_tax_due`) |
| `nil_not_allowed` | The form in force has no nil template, so a nil return cannot be filed for it (`/nil`). A nil return is built from the form's nil template, so it cannot carry a non-zero field |
| `warning_not_acknowledged` | A typed warning was raised and its code was not sent back |
| `no_change` | An amendment or revision identical to the standing version |
| `schedule_row_limit`, `schedule_total_mismatch`, `row_arithmetic` | Schedule rules (payroll) |

**Renames.** The review and the first version of this catalogue proposed some names the code does not use. The code's names are in the tables above and in the steps. Proposed name, then the name in the code: `prior_version_in_flight` and `version_not_posted` are both `version_in_flight`; `draft_already_open` is `return_already_exists`; `extension_request_pending` is `extension_already_pending`; `request_already_decided` is `invalid_state`; `return_definition_missing` is `definition_not_found`; `return_not_cancellable` is `authority_initiated_not_cancellable`; `batch_count_mismatch` is `count_mismatch`; `too_many_rows` is `schedule_row_limit`; `receipt_already_issued` is not a refusal, because a second print is the reprint route; `nil_requires_zero` has no counterpart (see J4). Fields and causes were renamed too. A version's `submitted_by` and `on_behalf_of` replace `filed_by`, `filed_on` replaces `filing_local_date`, a handoff carries its lateness as `lateness.days_late`, a clipped final period is read as `final_period: true` with `original_period_end`, and an obligation cancelled by a registry change records the cause `frequency`, `year_end` or `cessation` in its history, where this catalogue wrote `frequency_changed`, `year_end_changed` and `deregistered`. The shorthand `on_time` and `late_days` in the steps is not a field name: the lateness facts are `lateness.days_late` on the handoff and the assessment's `days_late`, counted from the effective due date.

**Field pointers.** Return fields are `/fields/<field id>`, for example `/fields/box_02_output_vat`. Schedule cells are `/schedules/<schedule>/rows/<n>/<column>`, with `n` counting from 1 as a person reading the upload would. Other inputs use their own name: `/reason`, `/revision`, `/acknowledged_warnings`, `/requested_days`.

**Separation of duties** is always 403, never 409 (the registry's rule, `internal/auth/auth.go:122`). "Not yours" is the registry's existing answer for a record the caller may not see.

---

## 2. Index

J1 to J15 keep the review's numbers. J10 is split into five legs because each registry event is its own slice in stage 3 and each must be gradable alone. J16 onward are additions.

**First release (stages 1 to 3): 22 journeys.**

| ID | Journey | Slice | Risk | Target | Test | File (`test/e2e/`) |
|---|---|---|---|---|---|---|
| J1 | Register for VAT, then see what is due | 1.2 | High | P | `TestFilingJ01ObligationsFromVATRegistrationThroughHTTP` | `filing_obligations_journey_test.go` |
| J2 | Draft, validate with errors, fix, submit, read receipt and assessment | 1.3 to 1.6 | High | P | `TestFilingJ02DraftValidateSubmitReceiptThroughHTTP` | `filing_return_journey_test.go` |
| J3 | The deadline second: on time and late by statutory local date | 1.4 (needs 0.4) | High | P | `TestFilingJ03DeadlineSecondByLocalDateThroughHTTP` | `filing_deadline_journey_test.go` |
| J4 | Nil return | 1.7 | Medium | P | `TestFilingJ04NilReturnThroughHTTP` | `filing_return_journey_test.go` |
| J5 | Nobody files: overdue, reminders, then the late return | 2.1, 2.2 | High | P | `TestFilingJ05OverdueRemindersLateReturnThroughHTTP` | `filing_overdue_journey_test.go` |
| J6 | Amend a posted return | 2.4 | High | P | `TestFilingJ06AmendPostedReturnThroughHTTP` | `filing_amendment_journey_test.go` |
| J7 | File the same period twice | 1.4 | High | P | `TestFilingJ07SamePeriodTwiceThroughHTTP` | `filing_return_journey_test.go` |
| J8 | Extension: request, decide, limit, too late | 2.3 | Medium | P | `TestFilingJ08ExtensionThroughHTTP` | `filing_extension_journey_test.go` |
| J10a | Registry suspends and resumes the tax type | 3 | Medium | P | `TestFilingJ10aSuspensionResumptionThroughHTTP` | `filing_registry_effects_journey_test.go` |
| J10b | Registry deregisters, then reverses the deregistration | 3 | High | P | `TestFilingJ10bDeregistrationAndReversalThroughHTTP` | same |
| J10c | Registry changes the filing frequency | 3 | Medium | P | `TestFilingJ10cFrequencyChangeThroughHTTP` | same |
| J10d | Compulsory registration with back periods | 3 | Medium | P | `TestFilingJ10dBackPeriodsThroughHTTP` | same |
| J10e | Registry changes the year end; stub period | 3 | Medium | P | `TestFilingJ10eYearEndChangeThroughHTTP` | same |
| J11 | Accounting is unavailable | 1.6 | High | P | `TestFilingJ11AccountingUnavailableThroughHTTP` | `filing_handoff_journey_test.go` |
| J15 | Filing's registration view is not ready | 1.1 | High | P | `TestFilingJ15RegistrationViewNotReadyThroughHTTP` | `filing_view_journey_test.go` |
| J16 | A typed warning must be acknowledged | 1.3, 1.4 | Medium | P | `TestFilingJ16WarningAcknowledgementThroughHTTP` | `filing_return_journey_test.go` |
| J17 | Two form versions by effective date; a missing form refuses | 1.3 | Medium | P | `TestFilingJ17DefinitionEffectiveDatingThroughHTTP` | `filing_definition_journey_test.go` |
| J18 | Anyone checks a filing receipt | 2.6 | Medium | P | `TestFilingJ18PublicReceiptCheckThroughHTTP` | `filing_receipt_journey_test.go` |
| J19 | Amend while the earlier version is still in flight | 2.4 | High | P | `TestFilingJ19AmendmentWaitsForPriorThroughHTTP` | `filing_amendment_journey_test.go` |
| J20 | The registry's gates are answered by the real Filing | 2.5 | High | P | `TestFilingJ20RegistryGatesThroughHTTP` | `filing_registry_gates_journey_test.go` |
| J22 | The holiday calendar changes after obligations exist | 1.2 (needs 0.4) | Medium | P | `TestFilingJ22HolidayCalendarChangeThroughHTTP` | `filing_obligations_journey_test.go` |
| J24 | A draft is kept, resumed, refused when stale, and withdrawn | 1.3 | Low | P | `TestFilingJ24DraftLifecycleThroughHTTP` | `filing_return_journey_test.go` |

**Later stages: 24 journeys.**

| ID | Journey | Stage | Risk | Target | File (`test/e2e/`) |
|---|---|---|---|---|---|
| J9 | Agent files for clients in bulk; two lack a mandate | 4 | High | P | `filing_agent_journey_test.go` |
| J21 | What is due across tax types and branches, for the taxpayer and for an agent | 4 | Medium | P | `filing_agent_journey_test.go` |
| J25 | Monthly payroll return with an employee schedule upload | 4 | High | P | `filing_payroll_journey_test.go` |
| J26 | Annual income tax return | 4 | Medium | P | `filing_income_tax_journey_test.go` |
| J27 | The same figures through two channels give the same assessment | 4 | Medium | P | `filing_channel_journey_test.go` |
| J12 | Cancel the latest version; the previous one stands again | 5 | High | P | `filing_officer_journey_test.go` |
| J23 | Senior override of the extension limit | 5 | Low | P | `filing_extension_journey_test.go` |
| J28 | Assessment fails a statutory check: rejection or correction | 5 | High | P | `filing_officer_journey_test.go` |
| J29 | Officer revision approved on the differences only | 5 | High | P | `filing_officer_journey_test.go` |
| J30 | Arithmetic error corrected automatically, with its appendix | 5 | Medium | P | `filing_officer_journey_test.go` |
| J31 | Return filed to the wrong period is moved to the right one | 5 | High | P | `filing_officer_journey_test.go` |
| J32 | Group extension for many taxpayers | 5 | Medium | P | `filing_extension_journey_test.go` |
| J33 | Refund claim above the threshold is posted with a hold flag | 5 | Medium | P | `filing_handoff_journey_test.go` |
| J13 | Deemed assessment, then the real return; Day 91 under a relief hold | 6 | High | P | `filing_nonfiler_journey_test.go` |
| J34 | Six nil returns in a row raise a signal | 6 | Low | P | `filing_nonfiler_journey_test.go` |
| J35 | Deemed assessment: send back, reject, and the taxpayer files first | 6 | High | P | `filing_nonfiler_journey_test.go` |
| J36 | Day 91 when the relief view is not ready; a rerun opens no second case | 6 | High | P | `filing_nonfiler_journey_test.go` |
| J37 | Filing performance report | 6 | Low | P | `filing_report_journey_test.go` |
| J14 | Paper: counter receipt, batch, two blind captures, discrepancy, assessment | 7 | High | P | `filing_paper_journey_test.go` |
| J38 | Counter intake rules: missing attachment, e-filing required, capture mode | 7 | Medium | P | `filing_paper_journey_test.go` |
| J39 | Batch custody: size split, count mismatch, a missing document | 7 | Medium | P | `filing_paper_journey_test.go` |
| J40 | Allocation to the least loaded officer; a rejecting officer is excluded | 7 | Low | P | `filing_paper_journey_test.go` |
| J41 | Fact-of-filing corrected before capture | 7 | Medium | P | `filing_paper_journey_test.go` |
| J42 | Pre-populated form issued, reprinted, and blocked once filed | 7 | Low | P | `filing_paper_journey_test.go` |

**Parked journeys** (J43 onward) are in section 5. That makes 46 active journeys and 9 parked.

Each later-stage test is named `TestFilingJNN<Subject>ThroughHTTP` in the same pattern.

---

## 3. First release journeys (stages 1 to 3)

### J1. Register for VAT, then see what is due

- **Actors:** M and C (activate VAT), T, T2, SVC.
- **Preconditions and seed:** an app with event delivery and a test pack that adds one holiday on 2027-02-22 (`startAppWithPack`). T is an approved taxpayer with no tax types.
- **Risk:** High. Everything else stands on these rows.
- **FIL covered:** FIL-001, FIL-002, FIL-003 (one tax type; the rest in J21).
- **Proof target:** P. `TestFilingJ01ObligationsFromVATRegistrationThroughHTTP` in `test/e2e/filing_obligations_journey_test.go`. Review slice 1.2.

| # | Step | Expect |
|---|---|---|
| 1 | [M, C] activate VAT for T, monthly, effective 2026-12-15 (existing helper `activateVAT`) | 200. The registry's outbox holds the registration start event. Its delivery row for the Filing destination reaches acknowledged |
| 2 | [T] `GET /api/v1/registrations/{registration_reference}/obligations` | 200. Twelve obligations, periods 2026-12 through 2027-11 (the pack horizon of twelve months), sorted by effective due date, all `scheduled`. The first carries `liable_from: 2026-12-15`. Each has `period_start`, `period_end` (exclusive), `statutory_due_date`, `effective_due_date`, `state`, `extended: false`, `days_remaining` |
| 3 | Same response, due dates | 2026-12: 2027-01-20 and 2027-01-20. 2027-01: 2027-02-20 and **2027-02-23** (Saturday, then the Monday holiday, then Tuesday). 2027-02: 2027-03-20 and 2027-03-22 (Saturday, then Monday). 2027-03: 2027-04-20 and 2027-04-20 |
| 4 | [T] `POST /api/v1/obligations/{dec}/returns` | 409, pointer `/obligation`, reason `obligation_not_open`. Snapshot unchanged |
| 5 | [T2] `GET /api/v1/registrations/{T's reference}/obligations` | Refused as not T2's record, in the registry's existing form. Nothing about T leaks in the body |
| 6 | Clock to `2027-01-01T01:30:00Z`. [SVC] `POST /api/v1/due-work` | 200. December is `open` with `days_remaining: 19`. The horizon moved: 2027-12 now exists, thirteen rows in all |
| 7 | [SVC] `POST /api/v1/due-work` again | 200. Snapshot unchanged |
| 8 | Stop the app and start it again on the same database (the pattern of `TestR14bRestartTearsDownRebuildsAndPreservesState`, `test/e2e/r14b_test.go:256`) | The same thirteen obligations with the same references. Start-up catch-up created nothing |

- **Durable state and events:** obligation rows unique on registration reference, return type and period start; one Filing outbox event per obligation opened; one history row per derivation; no return, handoff or notice rows.
- **Time travel:** one jump across a local midnight, then the daily work.
- **Across modules:** in, the registry's registration start (today the `start` kind on the `filing.instructions` channel; later a fact event). Out, nothing yet.
- **One layer down (package tests):** the calendar table for every frequency the pack allows, month ends, leap years, a due day that does not exist in a short month; the shift table (weekend only, holiday only, a chain of both, "preceding business day" if a pack sets it); a missing due-date rule refuses loudly; the start event delivered twice creates nothing new.

### J2. Draft, validate with errors, fix, submit, read receipt and assessment

- **Actors:** T, T2.
- **Preconditions and seed:** S1. Clock to `2027-01-05T09:00:00Z`, then daily work, so December is `open`.
- **Risk:** High. This is the main road.
- **FIL covered:** FIL-006 (the form comes from the pack), FIL-007 (API channel), FIL-010 (blocking tier), FIL-011, FIL-040 (the straight path), FIL-050 (receipt, first form; the verifiable form is J18).
- **Proof target:** P. `TestFilingJ02DraftValidateSubmitReceiptThroughHTTP` in `test/e2e/filing_return_journey_test.go`. Review slices 1.3, 1.4, 1.5, and 1.6 for the last two steps.

| # | Step | Expect |
|---|---|---|
| 1 | [T] `GET /api/v1/return-definitions/vat_return?date=2026-12-01` | 200. Five fields with their ids, types and required flags (`box_04_import_vat` optional), the definition version, the allowed channels |
| 2 | [T] `POST /api/v1/obligations/{dec}/returns` | 201. A return reference, `state: draft`, `revision: 1`, the pinned definition version |
| 3 | [T] `PUT /api/v1/returns/{return}/draft` with `box_02_output_vat: "25,000"` | 422, `/fields/box_02_output_vat`, `invalid_money`. Revision still 1. A draft may be incomplete but never malformed |
| 4 | [T] `PUT .../draft` with `box_01_std_sales: "-250000.00"`, no `box_03_input_vat`, and an extra field `box_99` | 422, `/fields/box_99`, `unknown_field`. Then the same body without `box_99`: 200, `revision: 2` |
| 5 | [T] `POST /api/v1/returns/{return}/validation` | 200 with every issue at once, in field order: `/fields/box_01_std_sales` `negative_not_allowed`; `/fields/box_03_input_vat` `required`. No version exists |
| 6 | [T] `POST /api/v1/returns/{return}/submission` with an `Idempotency-Key` while the draft is invalid | 422 with the same two entries. Obligation still `open`. Snapshot unchanged |
| 7 | [T] `PUT .../draft` with F1 and `revision: 2` | 200, `revision: 3` |
| 8 | [T] `PUT .../draft` with `revision: 2` again | 409, `/revision`, `stale_revision` |
| 9 | [T] `PUT .../draft` with F1 but `box_05_net_tax_due: "14000.00"`, then validate | Validation lists `/fields/box_05_net_tax_due` `total_mismatch`. Save F1 again |
| 10 | [T] `POST .../validation` | 200, no errors, no warnings, computed `net_tax_due: 15000.00` |
| 11 | [T] `POST .../submission` with no `Idempotency-Key` | Refused with a field issue that names the header. No version |
| 12 | [T] `POST .../submission` with key K1 | 201. Receipt: reference, `version: 1`, `filed_at: 2027-01-05T09:00:00Z`, `filed_on: 2027-01-05`, `channel: api`, `submitted_by` T, `digest` |
| 13 | [T] the same call with K1 and the same body | The same receipt, same reference. Still one version |
| 14 | [T] `GET /api/v1/obligations/{dec}` | `filed`. The duty is met when the return is accepted, not when it posts |
| 15 | [T] `PUT .../draft` | 409, `return_already_filed`. The accepted version cannot be changed |
| 16 | [T] `GET /api/v1/returns/{return}/versions/1` | The content exactly as sent, the same digest as the receipt, on every read |
| 17 | Wait. [T] `GET .../versions/1/assessment` | 200. `tax_due: 15000.00`, `late_days: 0`, and the pinned inputs: definition version, pack edition `EXAMPLE-1`, pack checksum, the rate row used (10 and its effective date), engine version |
| 18 | Wait. [T] `GET /api/v1/returns/{return}` | Version 1 is `posted`, it is the standing version, the handoff is `acknowledged` and carries Accounting's reference |
| 19 | SQL on the simulated Accounting receiver | Exactly one posting for this return and version: amount 15000.00, due date 2027-01-20, filing instant as in step 12 |
| 20 | Notices | Exactly one assessment notice for T, created after the acknowledgement |
| 21 | [T2] `GET /api/v1/returns/{return}` | Refused as not T2's record |

- **Durable state and events:** one return, one version, one receipt, one handoff, one notice. Filing outbox: return accepted, liability handoff (post), return posted, one each. History rows for every accepted and refused command.
- **Time travel:** one jump to open the period.
- **Across modules:** out, the liability handoff to Accounting. In, its acknowledgement.
- **One layer down:** the digest is stable under key order, spacing and money formatting; the assessment replays to the same result from its pinned inputs after a later rate row is added; every state move goes through the transition table; the full bad-values table (report section 4).

### J3. The deadline second: on time and late by statutory local date

- **Actors:** T, T2.
- **Preconditions and seed:** a test pack whose time zone is two hours ahead of UTC (a neutral fixed-offset zone such as `Etc/GMT-2`), which needs slice 0.4. S6. Clock to `2027-01-05T09:00:00Z`, daily work, and both taxpayers save a complete F1 draft, so only the submission call sits on the deadline.
- **Risk:** High. The legal date of filing.
- **FIL covered:** FIL-011, FIL-019 (the lateness fact).
- **Proof target:** P. `TestFilingJ03DeadlineSecondByLocalDateThroughHTTP` in `test/e2e/filing_deadline_journey_test.go`. Review slice 1.4.

| # | Step | Expect |
|---|---|---|
| 1 | Clock to `2027-01-20T21:59:58Z` (23:59:58 local on the due date). [T] submit | 201. `filed_at: 2027-01-20T21:59:58Z`, `filing_local_date: 2027-01-20`, `on_time: true` |
| 2 | Clock to `2027-01-20T22:00:01Z` (00:00:01 local on the next day). [T2] submit | 201. `filed_at: 2027-01-20T22:00:01Z`, `filing_local_date: 2027-01-21`, `on_time: false`, `late_days: 1`. The UTC date is still the due date, so a comparison on UTC dates fails this step |
| 3 | [T2] `GET /api/v1/obligations/{dec}` | `filed`. It was never `overdue`, because the daily work had not run. Lateness is a fact on the return and does not depend on the sweep |
| 4 | [SVC] `POST /api/v1/due-work` | Both obligations stay `filed`. No reminder for either |
| 5 | Wait. SQL on the simulated Accounting receiver | T's posting carries `late_days: 0`. T2's carries `late_days: 1`, `effective_due_date: 2027-01-20`, `filing_local_date: 2027-01-21`. Neither carries a penalty amount: Filing sends facts only |

- **Durable state and events:** each version stores the UTC instant and the local date. Two postings with their lateness facts.
- **Time travel:** two jumps to exact seconds either side of local midnight.
- **Across modules:** out, lateness facts on the handoff.
- **One layer down:** a table over zones (UTC, ahead, behind, one with daylight saving), both sides of midnight, a shifted due date and an extended due date.
- **Dependency to watch:** without pack time zones this journey cannot reach P, and the first release would carry an unproved legal date.

### J4. Nil return

- **Actors:** T.
- **Preconditions and seed:** S1. Clock to `2027-01-05T09:00:00Z`, daily work.
- **Risk:** Medium.
- **FIL covered:** FIL-005 (nil filing; the streak signal is J34).
- **Proof target:** P. `TestFilingJ04NilReturnThroughHTTP` in `test/e2e/filing_return_journey_test.go`. Review slice 1.7.

| # | Step | Expect |
|---|---|---|
| 1 | [T] `POST /api/v1/obligations/{dec}/nil-return` with no `Idempotency-Key` | 400, `/idempotency_key`, `idempotency_key_required`. Nothing changes |
| 2 | [T] the same call with a key | 201. One call files the return: a version marked `nil`, built from the form's nil template with every money box `0.00`. A value cannot be sent, so there is no refusal for a nil return that carries an amount. A form with no nil template refuses with 422, `/nil`, `nil_not_allowed` (package level only) |
| 3 | [T] the same call with the same key and body | The same version and receipt. Still one version |
| 4 | Wait. Assessment | `tax_due: 0.00` with the same pinned inputs as any other return |
| 5 | Wait. Return and simulated Accounting | The handoff was sent with amount 0.00 and acknowledged. Version 1 is `posted`. Exactly one received row |
| 6 | Notices | One assessment notice. No payment request, because nothing is owed |
| 7 | [T] `GET /api/v1/obligations/{dec}` | `filed` |

- **Durable state and events:** as J2, with a zero amount.
- **Time travel:** one jump.
- **Across modules:** out, a zero-amount handoff. What the ledger does with zero is Accounting's decision; Filing's return still completes.
- **One layer down:** a handoff the receiver refuses leaves the version short of `posted` with the refusal reason readable, and never blocks the receipt.

### J5. Nobody files: overdue, reminders, then the late return

- **Actors:** T, SVC.
- **Preconditions and seed:** S1 on the shipped pack. Reminder steps from the pack: 7 days before, 1 day before, 1 day after, 30 days after, 60 days after.
- **Risk:** High.
- **FIL covered:** FIL-017, FIL-019.
- **Proof target:** P. `TestFilingJ05OverdueRemindersLateReturnThroughHTTP` in `test/e2e/filing_overdue_journey_test.go`. Review slices 2.1 and 2.2.

Each row sets the clock to 02:00 UTC on the date and runs the daily work once, unless it says otherwise.

| # | Date | Expect |
|---|---|---|
| 1 | 2027-01-01 | December `open`. No reminder |
| 2 | 2027-01-13 | One reminder for December, step `before_7`. Still `open` |
| 3 | 2027-01-13, daily work again | Nothing new |
| 4 | 2027-01-19 | One more, step `before_1` |
| 5 | 2027-01-20 (the due date) | No change. The obligation is still `open` for the whole local due date |
| 6 | 2027-01-21 | December is `overdue`. One reminder, step `after_1`. One "obligation overdue" event |
| 7 | Jump straight to 2027-02-19 | December: one reminder, step `after_30`, and nothing repeated. January (effective due 2027-02-22) is `open` and gets exactly one reminder, its latest step that applies (`before_7`, whose day was 2027-02-15). A run that covers missed days sends at most one reminder per obligation |
| 8 | Clock to `2027-03-06T10:00:00Z`, no daily work. [T] start, save F1, submit December | 201. `on_time: false`, `late_days: 45`. December is `filed` |
| 9 | Wait. Simulated Accounting | One posting with `late_days: 45`, `effective_due_date: 2027-01-20`, `filing_local_date: 2027-03-06`, and no penalty amount |
| 10 | 2027-03-21 | No `after_60` reminder for December; it stays at four reminders. January is `overdue` with exactly one new reminder (`after_1`); its `before_1` step is recorded as skipped, not sent late |

- **Durable state and events:** reminders unique on obligation and step; one overdue event per obligation; skipped steps recorded; lateness facts on the handoff.
- **Time travel:** ten clock positions; one multi-week jump that must give the same end state as stepping.
- **Across modules:** reminders go out through the registry's notice mechanism and its local SMS and email adapters. Out, lateness facts to Accounting.
- **One layer down:** the daily work is a claimed job with a heartbeat (a run that dies half way is finished by the next run without a duplicate); two runs at once; stepping day by day equals jumping; an extension moves the reminder anchor.

### J6. Amend a posted return

- **Actors:** T, T2.
- **Preconditions and seed:** S2 (version 1 with F1, posted, 15000.00). Clock to `2027-02-10T09:00:00Z`, after the due date.
- **Risk:** High.
- **FIL covered:** FIL-020, FIL-021 (the confirmed second filing), FIL-041 (reversal of the superseded version).
- **Proof target:** P. `TestFilingJ06AmendPostedReturnThroughHTTP` in `test/e2e/filing_amendment_journey_test.go`. Review slice 2.4.

| # | Step | Expect |
|---|---|---|
| 1 | [T] `POST /api/v1/returns/{return}/amendments` with F3 and no reason | 422, `/reason`, `required` |
| 2 | [T] the same with a reason and F1 (identical to version 1) | 422, `/fields`, `no_change` |
| 3 | [T] with a reason and `box_03_input_vat: "-1.00"` | 422, `/fields/box_03_input_vat`, `negative_not_allowed` |
| 4 | [T2] with a reason and F3 | Refused as not T2's record |
| 5 | [T] with a reason, F3 and key K2 | 201. `version: 2`, `prior_version: 1`, a new receipt reference |
| 6 | Wait. [T] `GET /api/v1/returns/{return}` | Standing version 2, `posted`. Version 1 reads `standing: false`, `superseded_by: 2`; its content and digest are byte for byte what they were in the seed |
| 7 | SQL on the simulated Accounting receiver, in arrival order | Post version 1 for 15000.00 (from the seed); reverse version 1, linked to that posting; post version 2 for 12000.00. Exactly three rows, and at no point two unreversed postings for the return |
| 8 | [T] `GET .../versions/2/comparison?with=1` | Exactly two changed fields: `box_03_input_vat` 9000.00 to 12000.00 and `box_05_net_tax_due` 15000.00 to 12000.00, with `tax_due_change: -3000.00`. Unchanged fields are not listed |
| 9 | Version 2's handoff | `late_days: 0`. Lateness is judged on the earliest standing filing instant (2027-01-05), not on the amendment date |
| 10 | [T] `GET /api/v1/obligations/{dec}` | Still `filed`. It never became `overdue` |
| 11 | Notices | One amended assessment notice, after version 2 was acknowledged |

- **Durable state and events:** two versions, pointer at 2, three Accounting rows. Filing outbox: accepted twice, handoff for the reversal and the new posting, posted twice.
- **Time travel:** one jump past the due date before amending.
- **Across modules:** out, reversal and new posting. In, acknowledgements.
- **One layer down:** version numbers stay dense and unique under two amendments at once; comparison across two form versions; the pack rule that sends an amendment to review instead of straight through.

### J7. File the same period twice

- **Actors:** T, G.
- **Preconditions and seed:** S2 and S4 together (December filed and posted; G holds a mandate with `file_vat_return`). Clock to `2027-02-02T09:00:00Z`, daily work, so January is `open`.
- **Risk:** High.
- **FIL covered:** FIL-021.
- **Proof target:** P. `TestFilingJ07SamePeriodTwiceThroughHTTP` in `test/e2e/filing_return_journey_test.go`. Review slice 1.4.

| # | Step | Expect |
|---|---|---|
| 1 | [T] `POST /api/v1/obligations/{dec}/returns` | 409, `/obligation`, `return_already_filed`. The problem names the existing return so a client can link to it |
| 2 | [T] `POST /api/v1/returns/{return}/submission` with a new key | 409, `return_already_filed` |
| 3 | [T] the same call with the original key K1 and the original body | The original receipt again. A retry is not a duplicate |
| 4 | [T] with K1 and a different body | 409, `idempotency_key_conflict` |
| 5 | [G] `POST /api/v1/obligations/{dec}/returns` | 409, `return_already_filed`. The guard is on the obligation, whoever files |
| 6 | Snapshot | One return, one version, one receipt, one posting, exactly as in the seed |
| 7 | [T] `POST /api/v1/obligations/{jan}/returns`, then the same again | 201, then 409 `/obligation` `return_already_exists`, naming the open draft |
| 8 | [T] `POST /api/v1/returns/{return}/amendments` for December with a reason and F3 | 201, version 2. The reason is the explicit confirmation the PRD asks for |

- **Durable state and events:** no new row from any refused step.
- **Time travel:** one jump.
- **Across modules:** none beyond the seed.
- **One layer down:** the database rules that back the guard (one return per obligation, unique version number per return, one standing version) refuse a direct second insert; the races in report section 6.

### J8. Extension: request, decide, limit, too late

- **Actors:** T, M, C, C2, SVC.
- **Preconditions and seed:** a test pack with a maximum of one extension (the PRD's FIL-004 example), 30 extension days and 5 days of minimum notice. S1. Clock to `2027-01-05T09:00:00Z`, daily work.
- **Risk:** Medium.
- **FIL covered:** FIL-004 (the senior override is J23).
- **Proof target:** P. `TestFilingJ08ExtensionThroughHTTP` in `test/e2e/filing_extension_journey_test.go`. Review slice 2.3.

| # | Step | Expect |
|---|---|---|
| 1 | [T] `POST /api/v1/obligations/{dec}/extension-requests` with no reason | 422, `/reason`, `required` |
| 2 | [T] with a reason | 201. `state: proposed`, `current_due_date: 2027-01-20`, `proposed_due_date: 2027-02-19`. The obligation's due date has not moved |
| 3 | [T] again | 409, `/obligation`, `extension_already_pending` |
| 4 | [T] `POST /api/v1/extension-requests/{request}/decision` | 403. A taxpayer does not decide |
| 5 | [C] decision `approve` | 200, `approved`. The obligation reads `effective_due_date: 2027-02-19`, `statutory_due_date: 2027-01-20`, `extended: true`, `extensions_used: 1`, `state: open` |
| 6 | [C2] decision on the same request | 409, `/request`, `invalid_state` |
| 7 | Events and notices | One "due date changed" event. One extension decision notice to T |
| 8 | Clock to 2027-01-21, daily work | December is not `overdue`. No `after_1` reminder |
| 9 | [T] a second request for December | 409, `/obligation`, `extension_limit_reached` |
| 10 | Clock to 2027-02-05, daily work. [M] records a request for January on T's behalf | 201, `proposed` |
| 11 | [M] decides it | 403. The decider is never the person who made the request |
| 12 | [C] decision `reject` with a reason | 200, `rejected`. January's due date is unchanged (2027-02-22). One rejection notice |
| 13 | Clock to 2027-02-18 (four days before 2027-02-22). [T] requests for January | 409, `/obligation`, `extension_too_late` |
| 14 | Clock to 2027-02-20, daily work | December is `overdue` now that the extended date has passed |
| 15 | Clock to `2027-02-21T09:00:00Z`. [T] files December | 201, `on_time: false`, `late_days: 2`, counted from the extended date |

- **Durable state and events:** request rows with their states; one extension fact per approval; history; notices.
- **Time travel:** five clock positions.
- **Across modules:** out, the due date change as a fact.
- **One layer down:** the notice boundary (exactly five days is accepted, four is not); an extended date that lands on a weekend shifts; two deciders at once (report section 6).

### J10. Registry lifecycle effects (five legs)

All five legs share one rule and one file. The rule: the registry step is done with the same calls the registry's own production journey uses, the event travels through the real dispatcher, and the assertion is on Filing's obligations read through Filing's API. During the move from computed instructions to fact events (ADR 0001), each leg also asserts that Filing's own derivation equals what the registry's instruction said, so the switch of contract cannot change behaviour unnoticed.

Shared file: `test/e2e/filing_registry_effects_journey_test.go`. Review stage 3, one slice per leg.

#### J10a. The registry suspends and resumes the tax type

- **Actors:** M, C (registry suspension and reinstatement), T, SVC.
- **Preconditions and seed:** S2 (December filed and posted, so the registry's own gate on outstanding returns passes). Clock to 2027-02-02, daily work: January `open`.
- **Risk:** Medium. **FIL covered:** FIL-001 (re-derivation on a registry event), FIL-003 (status shown).
- **Proof target:** P. `TestFilingJ10aSuspensionResumptionThroughHTTP`.

| # | Step | Expect |
|---|---|---|
| 1 | [M, C] suspend VAT effective 2027-02-01, with the calls of `TestSuspendAndReinstateOneTaxTypeThroughProductionBuild` (`test/e2e/suspension_journey_test.go:767`) | Registry accepts. The pause is delivered to Filing |
| 2 | [T] obligations | January (ended before the suspension) is still `open` and still due 2027-02-22. February onward are `cancelled` with cause `suspended`. Nothing was deleted |
| 3 | [T] `POST /api/v1/obligations/{feb}/returns` | 409, `/obligation`, `obligation_cancelled` |
| 4 | Clock to 2027-03-23, daily work | February is not `overdue` and has no reminder |
| 5 | [M, C] reinstate effective 2027-04-01 | Delivered to Filing |
| 6 | [T] obligations | April onward exist again as `scheduled` under the same keys. February and March stay `cancelled`: no duty arose while suspended |
| 7 | [T] files January late | Accepted. A suspension never blocks a period that ended before it |

- **Durable state and events:** obligation states and causes; one "obligations changed" event per registry event; history.
- **Time travel:** three positions. **Across modules:** in, pause and resume.
- **One layer down:** pause delivered twice; resume before pause (out of order) leaves the view not ready and then settles to the same state.

#### J10b. The registry deregisters, then reverses the deregistration

- **Actors:** M, C, T, SVC.
- **Preconditions and seed:** S2. Clock to 2027-02-02, daily work.
- **Risk:** High. A final return and its restoration carry money and a legal date.
- **FIL covered:** FIL-001, FIL-021 (the restored period is still one obligation).
- **Proof target:** P. `TestFilingJ10bDeregistrationAndReversalThroughHTTP`.

| # | Step | Expect |
|---|---|---|
| 1 | [M, C] deregister VAT with cessation date 2027-02-10, with the calls of `TestDeregistrationJourneyThroughProductionRoutes` (`test/e2e/deregistration_journey_test.go:302`) | Registry accepts. The truncation reaches Filing |
| 2 | [T] obligations | January unchanged. February is the final period: same key (period start 2027-02-01), `period_end: 2027-02-10` with `original_period_end: 2027-03-01`, marked `final_period: true`, with the due date the registry's rule gives. March onward `cancelled` |
| 3 | Filing's derived final period and due date | Equal to the registry's instruction for the same event (`FinalPeriodStart`, `FinalPeriodEnd`, `DueDate`) |
| 4 | [T] files the final February return with F1 | Accepted and posted. The posting carries the clipped period |
| 5 | [M, C] reverse the deregistration | The restoration reaches Filing |
| 6 | [T] obligations | February is a full period again (`original_period_end` cleared, `final_period: false`) and still `filed`: the return already accepted stands. March onward are restored under their original keys, `scheduled` or `open` by the clock |
| 7 | [T] `POST /api/v1/obligations/{feb}/returns` | 409, `return_already_filed`. Restoration did not open a second return for the period; a change to cover the rest of February is an amendment |
| 8 | Simulated Accounting | One posting for February. Restoration alone caused no reversal |

- **Durable state and events:** the original period end survives truncation so restoration is exact; events for truncation and restoration once each.
- **Time travel:** one position. **Across modules:** in, truncate and restore.
- **One layer down:** restore delivered before truncate; truncate twice; deregistration while a draft is open (the draft is kept and can still be filed for the final period); deregistration dated before a period already filed.

#### J10c. The registry changes the filing frequency

- **Actors:** M, C, T, SVC.
- **Preconditions and seed:** S2. Clock to 2027-02-02, daily work.
- **Risk:** Medium. **FIL covered:** FIL-001.
- **Proof target:** P. `TestFilingJ10cFrequencyChangeThroughHTTP`.

| # | Step | Expect |
|---|---|---|
| 1 | [M, C] change VAT from monthly to quarterly effective 2027-04-01, through the registry's frequency change calls | Delivered to Filing |
| 2 | [T] obligations | January, February and March remain monthly. From 2027-04-01 the monthly rows are `cancelled` with cause `frequency`, and quarterly rows exist: 2027-04-01 to 2027-07-01, statutory due 2027-07-20 (a Tuesday) |
| 3 | Count check | No date from 2027-01-01 onward is covered by two live obligations or by none |
| 4 | Clock to 2027-05-21, daily work | The cancelled April monthly row is not `overdue` and has no reminder |
| 5 | Clock to 2027-07-02, daily work. [T] files the quarter | Accepted against the quarterly row |

- **Time travel:** three positions. **Across modules:** in, the frequency change.
- **One layer down:** a change effective in mid period; a change dated before a period already filed (that period keeps its return, nothing is re-keyed); the change delivered twice.

#### J10d. Compulsory registration with back periods

- **Actors:** M, C, T, SVC.
- **Preconditions and seed:** T approved with no tax types. Clock at `2027-03-10T09:00:00Z`.
- **Risk:** Medium. **FIL covered:** FIL-001, FIL-017 (a back period opens at once with a grace due date and becomes overdue only when that date passes), FIL-019.
- **Proof target and level reached:** the proposed `TestFilingJ10dBackPeriodsThroughHTTP` does not exist. The derivation is proved at package level, on a real database but without HTTP, by `TestF3gDeriveBackPeriodsOpenAtOnceWithGraceDueDate`, `TestF3gBackPeriodDueStaysAtTheLaterStatutoryDate` and `TestF3gCompulsoryStartStoresBackPeriodsAndComparesAgree` in `internal/filing/f3g_test.go`. Steps 3 and 4 are not walked by any test; they are stated from the code and should be read as such.

| # | Step | Expect |
|---|---|---|
| 1 | [M, C] register T for VAT compulsorily, effective 2026-12-15, through the registry's compulsory registration calls | Delivered to Filing |
| 2 | [T] obligations, before any daily work | December, January and February exist and are `open` straight away, because each window had opened by the day Filing learned of the registration. None is `overdue`. Each has the grace due date: the later of its normal effective due date and the learning day plus the pack's `backPeriodGraceDays` (30 in the shipped pack, so 2027-04-09 here). Its `statutory_due_date` stays as the calendar gives it (2027-01-20, 2027-02-22 and 2027-03-22). March and later periods are `scheduled`. State comes from the clock at derivation, not from a later sweep. A back period becomes `overdue` only when daily work runs after its grace date |
| 3 | Daily work | The plan expected no `before_7` or `before_1` reminders for the back periods and one reminder each, the latest step that applies. Not walked by any test |
| 4 | [T] files December with F1 | Accepted. Lateness is counted from the effective due date, which for a back period is the grace date, so a filing inside the grace window has `lateness.days_late: 0` (the plan expected 49, counted from the statutory date; the handoff does carry `statutory_due_date` beside `due_date`). The handoff carries the facts and no penalty amount. Not walked by any test |

- **Time travel:** none after the start. **Across modules:** in, the back periods fact.
- **One layer down:** an effective date before the pack's first edition refuses loudly rather than deriving periods with no rule.

#### J10e. The registry changes the year end; stub period

- **Actors:** M, C, T, SVC.
- **Preconditions and seed:** T is a company registered for income tax (annual) with year end 12-31, plus VAT. Needs annual obligations to be derived for income tax, which needs a due-date rule for that return type in the pack (slice 0.4).
- **Risk:** Medium. **FIL covered:** FIL-027, as settled by Q5: the registry refuses a change that would exceed 18 months; Filing derives the transitional period for an accepted change.
- **Proof target:** P. `TestFilingJ10eYearEndChangeThroughHTTP`.

| # | Step | Expect |
|---|---|---|
| 1 | [T] obligations | One income tax obligation for the year to 2026-12-31 and the next year scheduled. VAT months as in J1 |
| 2 | [M, C] change the year end to 06-30 through the registry's profile change calls | Accepted. The year end change reaches Filing |
| 3 | [T] obligations | Income tax: a stub obligation 2027-01-01 to 2027-07-01 (six months), then full years from 2027-07-01. The old calendar-year row for 2027 is `cancelled` with cause `year_end`. No day is covered twice or left uncovered |
| 4 | Filing's derived stub | Equal to the registry's `stub_period` instruction for the same event |
| 5 | VAT obligations | Unchanged. A year end change does not touch monthly periods |
| 6 | [M] propose a year end change that would make a transitional period longer than 18 months | Refused by the registry: 422, the financial year end field, `year_end_period_too_long` (`internal/registration/year_end.go:63`). No event reaches Filing and no obligation changes |

- **Time travel:** none. **Across modules:** in, year end change and stub.
- **One layer down:** the PRD's own example (a 21 month span) is refused, not split; a same-month stub; a leap-day year end.
- **Dependency to watch:** if the roadmap derives only VAT obligations in the first release, this leg cannot run on the production build until stage 4, and it counts as N until then (see the projection in the report).

### J11. Accounting is unavailable

- **Actors:** T, SUP, AUD.
- **Preconditions and seed:** S1. Clock to `2027-01-05T09:00:00Z`, daily work. The simulated Accounting receiver is set to unavailable through its fixture directory (report section 8.1) before the return is filed.
- **Risk:** High.
- **FIL covered:** FIL-040.
- **Proof target:** P. `TestFilingJ11AccountingUnavailableThroughHTTP` in `test/e2e/filing_handoff_journey_test.go`. Review slice 1.6.

| # | Step | Expect |
|---|---|---|
| 1 | [T] starts, saves F2, submits | 201 with a full receipt. Acceptance does not depend on Accounting |
| 2 | [T] `GET /api/v1/obligations/{dec}` | `filed` |
| 3 | Wait for the first delivery attempt to fail. [T] `GET /api/v1/returns/{return}` | Version 1 is assessed with `tax_due: 42500.00` and is not `posted`. Handoff `requested` |
| 4 | Notices and payment requests | None. Zero assessment notices, zero payment requests |
| 5 | Clock forward one minute, wait for a poll; then two more minutes, wait | Second and third attempts fail. The delivery is a dead letter (default three attempts, `internal/delivery/config.go:23`) |
| 6 | [AUD] `GET /api/v1/deliveries?subject=...&destination=...` | The delivery with three attempts and its last error. Still no notice. The return still reads as in step 3 |
| 7 | Make Accounting available (remove the fixture). [T] `POST .../dead-letters/{id}/requeue` | 403. Only a supervisor may |
| 8 | [SUP] requeue | 200. The delivery is delivered and acknowledged |
| 9 | Wait. [T] `GET /api/v1/returns/{return}` | Version 1 `posted`, handoff `acknowledged` with Accounting's reference |
| 10 | SQL on the simulated receiver | Exactly one posting for 42500.00, despite four deliveries |
| 11 | Notices | Exactly one assessment notice, created after the acknowledgement |
| 12 | [SUP] requeue the same dead letter again | Refused in the delivery module's existing form. Still one posting and one notice |

- **Durable state and events:** one handoff event, four delivery attempts, one posting, one acknowledgement event, one notice.
- **Time travel:** two small jumps that drive the retry backoff.
- **Across modules:** out, the handoff. In, the acknowledgement. This is the journey that proves "posted" comes from Accounting's answer and nothing else.
- **One layer down:** the receiver commits and then fails to answer, so the same event arrives again (one posting); Accounting refuses with a reason (handoff `refused`, readable, no notice); the acknowledgement arrives twice.

### J15. Filing's registration view is not ready

- **Actors:** M, C, T, SVC.
- **Preconditions and seed:** an app started **without** the delivery loop, so registry events sit in the outbox. T approved.
- **Risk:** High. A wrong guess here creates or hides a legal duty.
- **FIL covered:** FIL-001 (its precondition), and review coupling C1.
- **Proof target:** P on the spine below. `TestFilingJ15RegistrationViewNotReadyThroughHTTP` in `test/e2e/filing_view_journey_test.go`. Review slice 1.1.

| # | Step | Expect |
|---|---|---|
| 1 | [M, C] activate VAT effective 2026-12-15 | Registry accepts. Nothing has been delivered |
| 2 | [T] `GET /api/v1/registrations/{registration_reference}/obligations` | 409, `/registration_reference`, `registration_view_not_ready`. Not an empty list: "unknown" is never shown as "nothing due" |
| 3 | [T] `POST /api/v1/obligations/...` for any guessed reference | Refused. No obligation row exists |
| 4 | [SVC] ask Filing to repair its view of this registration from the registry's published snapshot (the snapshot read exists today: `GET /api/v1/registrations/{registration_reference}/snapshot`) | 200. The view is at the snapshot's version |
| 5 | [T] obligations | 200, the same twelve rows as J1 step 2 |
| 6 | Stop the app and start it on the same database with the delivery loop | The old events are now delivered. Each is at or below the view's version and is acknowledged without effect |
| 7 | [T] obligations | Identical to step 5: same references, same count. No duplicate, no extra event |
| 8 | [M, C] change the registration (for example the frequency, as J10c) | Delivered in order; the view advances by one version and the obligations follow |

- **Durable state and events:** the view's version per registration; obligations created once whether the fact arrived by snapshot or by event.
- **Time travel:** none.
- **Across modules:** in, the snapshot query for bootstrap and repair, then events. This is also the real case of Filing being switched on over registrations that already exist.
- **Gap named honestly:** a true hole in the middle of the stream (version 3 arrives before version 2) cannot be produced through production wiring, because the dispatcher keeps order per key. That step is proved one layer down, by calling the receiver out of order, following the registry's own fail-closed subscriber (`internal/registration/registration_subscriber.go`). The journey is graded on the spine: not ready, refusal, repair, no duplicates.

### J16. A typed warning must be acknowledged

- **Actors:** T.
- **Preconditions and seed:** S1. Clock to 2027-01-05, daily work. The pack's VAT form carries one warning rule: input VAT above a set share of output VAT, code `input_output_ratio_high`.
- **Risk:** Medium. **FIL covered:** FIL-010.
- **Proof target:** P. `TestFilingJ16WarningAcknowledgementThroughHTTP` in `test/e2e/filing_return_journey_test.go`. Review slices 1.3 and 1.4.

| # | Step | Expect |
|---|---|---|
| 1 | [T] starts a return and saves F4 (input 9500.00 against output 10000.00) | 200 |
| 2 | [T] `POST .../validation` | 200. No errors. One warning: `code: input_output_ratio_high`, `pointer: /fields/box_03_input_vat`, a safe sentence |
| 3 | [T] `POST .../submission` with a key and no acknowledgement | 422, `/acknowledged_warnings`, `warning_not_acknowledged`, and the entry names the code. No version |
| 4 | [T] submission acknowledging a different code | 422, the same refusal. An unknown code is also refused: `/acknowledged_warnings/0`, `unknown_code` |
| 5 | [T] saves a draft that is both warned and invalid (F4 without `box_01_std_sales`), then submits with the acknowledgement | 422, `/fields/box_01_std_sales`, `required`. A blocking error is never waived by acknowledging a warning |
| 6 | [T] saves F4 again and submits with `acknowledged_warnings: ["input_output_ratio_high"]` | 201. The version records which warnings were acknowledged, by whom and when |
| 7 | Wait | Assessed and posted as usual, `tax_due: 500.00` |

- **Time travel:** one jump. **Across modules:** as J2.
- **One layer down:** warnings are matched by code, never by sentence; a draft changed after acknowledgement must be acknowledged again if the warning still fires.

### J17. Two form versions by effective date; a missing form refuses

- **Actors:** T, SVC.
- **Preconditions and seed:** a test pack with two VAT form versions: the first effective 2026-01-01, the second effective 2027-01-01 with a rate of 12 and one extra optional field; and no form at all for periods from 2027-03-01. S1.
- **Risk:** Medium. **FIL covered:** FIL-006.
- **Proof target:** P. `TestFilingJ17DefinitionEffectiveDatingThroughHTTP` in `test/e2e/filing_definition_journey_test.go`. Review slice 1.3.

| # | Step | Expect |
|---|---|---|
| 1 | [T] `GET /api/v1/return-definitions/vat_return?date=2026-12-01`, then `?date=2027-01-01` | Two different versions with their own field lists |
| 2 | Clock to 2027-02-02, daily work. [T] files December with F1 | Accepted. The assessment pins the first version and the rate 10: `tax_due: 15000.00` |
| 3 | [T] files January with sales 250000.00 and output VAT 25000.00 | Validation raises the output rate rule against 12, on `/fields/box_02_output_vat` |
| 4 | [T] files January with sales 250000.00, output 30000.00, input 9000.00, import 1000.00, net 20000.00 | Accepted. The assessment pins the second version and the rate 12 |
| 5 | [T] reads December's assessment again | Unchanged. A period filed after the new version took effect is still judged by the rules of its own period |
| 6 | Clock to 2027-04-02, daily work. [T] `POST /api/v1/obligations/{mar}/returns` | 422, `/return_type`, `definition_not_found`. Nothing is defaulted and nothing is zero |

- **Time travel:** two jumps. **Across modules:** as J2.
- **One layer down:** a rate row missing for a date refuses loudly; replay of an old assessment after the pack gains a new version.

### J18. Anyone checks a filing receipt

- **Actors:** T, PUB.
- **Preconditions and seed:** S5 (version 1 superseded by version 2, both with receipts).
- **Risk:** Medium. **FIL covered:** FIL-011, FIL-050 (receipts; the other notice families follow as each is built).
- **Proof target and level reached:** the proposed `TestFilingJ18PublicReceiptCheckThroughHTTP` and its file do not exist. The journey is proved in parts. Steps 1 to 3 are walked end to end inside `TestFilingJ02SubmitDraftThroughHTTP` (`test/e2e/filing_return_submission_journey_test.go`): the public check and the signed credential, verified against the published key with `credential.VerifyReceipt`. The printable receipt is walked in `test/e2e/filing_receipt_document_test.go`. Steps 4 to 6 are proved at package level in `internal/filing/f2r_test.go`. No test amends a return and then checks the first version's receipt. Review slice 2.6.
- **Status words.** Public verification returns `valid` or `revoked`, nothing else (`ReceiptStatusValid`, `ReceiptStatusRevoked` in `internal/filing/receipt_verification.go`). There is no `superseded` status. A receipt reads `revoked` when its version is rejected, withdrawn or cancelled, or when the receipt row records a revocation.

| # | Step | Expect |
|---|---|---|
| 1 | [PUB] `GET /api/v1/filing-receipts/{version 2 receipt}/verification` | 200. Valid. Shows the TIN, tax type, period, version, filing instant and digest, and nothing else about the taxpayer |
| 2 | [T] downloads the receipt in its credential form; the test checks the signature against the published key, with no database read | The signature verifies, and the signed fields equal step 1 |
| 3 | The test changes one character of the credential and checks again | The signature fails |
| 4 | [PUB] verification of the version 1 receipt | 200, `valid`, with `version: 1` and the digest of version 1. The response carries no marker that version 2 replaced it, and a superseded receipt is not reported as forged. (Not walked by a test.) |
| 5 | [PUB] verification of a reference that does not exist | The registry's existing not found problem. No hint about which references exist |
| 6 | [PUB] the same check many times | The existing public rate limit applies, as it does to the registry's public lookup |

- **Time travel:** none. **Across modules:** reuses the registry's credential and status list machinery.
- **One layer down:** `revoked` for a rejected, withdrawn or cancelled version and for a revoked receipt, with append-only receipt rows (`TestF2rRevokedReceiptStatusFollowsVersionAndReceiptRevocation`); key rotation.

### J19. Amend while the earlier version is still in flight

- **Actors:** T, SUP.
- **Preconditions and seed:** S1. Clock to 2027-01-05, daily work. Accounting unavailable, as in J11.
- **Risk:** High. Two versions competing for one ledger position is how double postings happen.
- **FIL covered:** FIL-038, FIL-041.
- **Proof target:** P. `TestFilingJ19AmendmentWaitsForPriorThroughHTTP` in `test/e2e/filing_amendment_journey_test.go`. Review slice 2.4.

| # | Step | Expect |
|---|---|---|
| 1 | [T] files F1 | Accepted. Version 1 is in flight: handoff `requested`, not `posted` |
| 2 | [T] `POST /api/v1/returns/{return}/amendments` with a reason and F3 | 201. Version 2 is accepted with its own receipt and reads `awaiting_prior`. It has no assessment handoff yet |
| 3 | [T] a third version while two are in flight | 409, `/return`, `version_in_flight` |
| 4 | Simulated Accounting | Nothing received |
| 5 | Make Accounting available. [SUP] requeues the dead letter (or the retry succeeds) | Version 1 is acknowledged and `posted` |
| 6 | Wait | Version 2 leaves `awaiting_prior` by itself, is assessed, handed over, acknowledged and `posted`. Standing version 2 |
| 7 | SQL on the simulated receiver, in order | Post version 1 for 15000.00; reverse version 1; post version 2 for 12000.00. Exactly three |
| 8 | Notices | One for each posted version, each after its own acknowledgement |

- **Time travel:** the retry jumps of J11.
- **Across modules:** out, three handoffs in strict order. In, acknowledgements.
- **One layer down:** the prior version ends in refusal instead (version 2 is released and posts as the first posting); every waiting state has a named exit, asserted against the transition table.

### J20. The registry's gates are answered by the real Filing

- **Actors:** T, M, C, SVC.
- **Preconditions and seed:** S1. Clock to 2027-02-02, daily work: December is `overdue`, January `open`.
- **Risk:** High. Today these gates are answered by an in-memory stand-in inside the registry package.
- **FIL covered:** the reverse contract the review asks for (coupling C3); supports FIL-017.
- **Proof target:** P. `TestFilingJ20RegistryGatesThroughHTTP` in `test/e2e/filing_registry_gates_journey_test.go`. Review slice 2.5.

| # | Step | Expect |
|---|---|---|
| 1 | [M] proposes to deregister VAT for T | The registry refuses with its published reason `overdue_unfiled_period`, naming December. The answer came from Filing's facts, not from a seeded stand-in |
| 2 | [T] starts a December draft and leaves it. [M] proposes again | Still refused; the open draft is reported as the registry's draft gate reports it |
| 3 | Accounting unavailable. [T] submits December. [M] proposes again | Refused with `unposted_return`: accepted, not yet posted |
| 4 | Accounting available; wait for `posted`. [M] proposes again; [C] approves | Accepted. The gate is clear |
| 5 | A second taxpayer T2 with VAT and no filing for the whole dormancy window; a third who files. Clock forward by the pack's dormancy days, daily work | The registry's dormancy check treats the accepted filing as activity: only T2 is flagged (the registry journey is `TestDormancyAndReturnJourneyThroughProductionRoutes`, `test/e2e/reactivation_dormancy_journey_test.go:1067`) |

- **Durable state and events:** Filing publishes "return accepted" and "return posted" facts; the registry reads them through the existing ports (`internal/registration/filing.go:38`) by way of an adapter in the wiring package, or its own small copy.
- **Time travel:** one long jump for the dormancy leg.
- **Across modules:** out, Filing facts to the registry. Neither module imports the other.
- **One layer down:** the gate when Filing's facts are not ready answers "unknown" and the registry refuses, never "none outstanding".

### J22. The holiday calendar changes after obligations exist

- **Actors:** T, SVC.
- **Preconditions and seed:** S1 on the shipped pack. Clock to 2027-01-05. December is filed on time.
- **Risk:** Medium. **FIL covered:** FIL-002 ("when holiday calendars update"), as narrowed by review gap G23.
- **Proof target:** P. `TestFilingJ22HolidayCalendarChangeThroughHTTP` in `test/e2e/filing_obligations_journey_test.go`. Review slice 1.2.

| # | Step | Expect |
|---|---|---|
| 1 | [T] obligations | January effective due 2027-02-22 |
| 2 | Stop the app. Start it on the same database with a pack that adds holidays on 2027-02-22 and on 2027-01-20 | Start-up and the next daily work recompute future due dates |
| 3 | [T] obligations | January effective due **2027-02-23**. One "due date changed" event for January |
| 4 | December | Still `filed`, still `on_time: true`, its effective due date unchanged in the record. A calendar change never makes an accepted return late or changes a past date |
| 5 | Simulated Accounting | No reversal, no new posting, nothing sent for December. Filing publishes the new January date as a fact and never edits a ledger date |
| 6 | Daily work again | Snapshot unchanged |

- **Time travel:** none beyond the seed. **Across modules:** out, the due date change.
- **One layer down:** a holiday removed (the date moves earlier only if still in the future); an obligation already `overdue` is not un-marked by a later calendar change.

### J24. A draft is kept, resumed, refused when stale, and withdrawn

- **Actors:** T, T2.
- **Preconditions and seed:** S1. Clock to 2027-01-05, daily work.
- **Risk:** Low. **FIL covered:** FIL-007 (saved drafts).
- **Proof target:** P. `TestFilingJ24DraftLifecycleThroughHTTP` in `test/e2e/filing_return_journey_test.go`. Review slice 1.3.

| # | Step | Expect |
|---|---|---|
| 1 | [T] starts a return and saves two fields | `revision: 2`, `state: draft` |
| 2 | Stop and start the app on the same database. [T] `GET /api/v1/returns/{return}` | The draft exactly as saved |
| 3 | [T] saves with `revision: 1` (a second browser tab) | 409, `/revision`, `stale_revision`. The stored draft is unchanged |
| 4 | [T2] reads or saves T's draft | Refused as not T2's record |
| 5 | [T] withdraws the draft | 200, `withdrawn`. The obligation is still `open` |
| 6 | [T] saves the withdrawn draft | 409. A withdrawn draft has no way back |
| 7 | [T] starts a new return for the same obligation | 201. A withdrawn draft does not trip `return_already_exists` |
| 8 | Clock to 2027-01-21, daily work, draft still unsubmitted | The obligation is `overdue`. A draft does not meet the duty |

- **Time travel:** one jump. **Across modules:** none.
- **One layer down:** two saves at once (one wins, one `stale_revision`).

---

## 4. Later journeys (stages 4 to 7)

These are written in the same shape but more briefly. Each must be expanded to the detail of section 3 by the roadmap item that builds it, before code starts, because the routes and reasons of those stages are less settled.

### 4.1 Stage 4: agents and more forms

#### J9. Agent files for clients in bulk; two lack a mandate

- **Actors:** G, clients T1 to T5, SVC. **Seed:** five taxpayers in S1; G holds an accepted mandate with `file_vat_return` from T1, T2 and T3; T4's mandate covers reading only; T5 revoked theirs. December `open`.
- **Risk:** High. **FIL:** FIL-008, FIL-003 (agent view). **Target:** P, `TestFilingJ09AgentBulkFilingThroughHTTP`, `filing_agent_journey_test.go`.
- **Steps:**
  1. [G] files one return for T1 through the single-return routes: accepted, `submitted_by` G, `on_behalf_of` T1, with the mandate reference in history.
  2. [G] the same for T4: 409, `mandate_scope_missing`. For T5: the same reason. Nothing is created.
  3. [G] `POST /api/v1/return-submission-batches` with no `Idempotency-Key`: refused. With a key and five items (T2, T3, T4, T5, and T1 again): 202 with a batch reference and a status link.
  4. [G] `GET /api/v1/return-submission-batches/{batch}` until finished: one outcome per item, in the order sent. T2 and T3 accepted with receipts. T4 and T5 refused with `mandate_scope_missing` and the item's index. T1 refused with `return_already_filed`. Totals: 2 accepted, 3 refused.
  5. The same batch call with the same key: the same batch reference; nothing filed twice.
  6. A batch above the pack's item limit: 422, `/items`, `schedule_row_limit`. A batch with one malformed item: that item fails with its field pointer prefixed by its index; the others proceed.
  7. T5's mandate is revoked while a batch is running (package level for the exact timing): the item is judged against the mandate view at the moment the item is accepted.
  8. Wait: T2 and T3 `posted`; exactly two new postings.
- **State and events:** one batch row, five item rows, two versions; mandate facts arrive as registry events into Filing's own mandate view.
- **Time travel:** none. **Across modules:** in, mandate granted and revoked. Out, two handoffs.
- **One layer down:** the PRD's sizes (50 items, 2 failing) as a package test; the mandate view not ready refuses with `registration_view_not_ready`, never "no mandate".

#### J21. What is due across tax types and branches, for the taxpayer and for an agent

- **Actors:** T, G, T2. **Seed:** T registered for VAT, payroll tax and income tax, with one branch holding its own VAT registration; one period filed, one extended, one overdue; G with a VAT-only mandate.
- **Risk:** Medium. **FIL:** FIL-003. **Target:** P, `TestFilingJ21WhatIsDueAcrossTaxTypesThroughHTTP`, `filing_agent_journey_test.go`.
- **Steps:** [T] `GET /api/v1/taxpayers/{tin}/obligations`: every obligation across the three tax types and the branch, sorted by effective due date, each with live state, the extension flag and days remaining. Filters by state and tax type return exact subsets. [G] the same route: only the VAT rows the mandate covers. [T2]: refused. Paging is stable under a concurrent insert.
- **Time travel:** positions that produce each state. **Across modules:** in, branch and tax type facts.

#### J25. Monthly payroll return with an employee schedule upload

- **Actors:** T (an employer), SVC. **Seed:** T registered for payroll tax; three known employee TINs in the registry's published lookup.
- **Risk:** High. **FIL:** FIL-039. **Target:** P, `TestFilingJ25PayrollScheduleThroughHTTP`, `filing_payroll_journey_test.go`.
- **Steps:**
  1. [T] uploads a schedule with a malformed TIN in row 2, withholding above gross in row 3, and a header total that differs from the column sum: 202, then a result that names every problem at once: `/schedules/paye_emp_list/rows/2/employee_tin` `invalid_tin`; `/schedules/paye_emp_list/rows/3/paye_withheld` `row_arithmetic`; `/fields/total_paye_declared` `schedule_total_mismatch`.
  2. Submission while the schedule is invalid, or with no schedule: 422 (`required` on the schedule).
  3. [T] uploads a corrected file; validation is clean; submits; receipt; assessed from declared totals; posted.
  4. The same file uploaded again: recognised by digest, not stored twice.
  5. A schedule above the row limit: 422, `schedule_row_limit`.
  6. A well-formed TIN that the registry does not know: accepted, with a post-filing finding recorded for officers. TIN format is a pack rule; existence is checked afterwards against the published lookup (review coupling C6).
- **Time travel:** one jump. **Across modules:** in, the registry's TIN lookup. Out, one handoff.
- **One layer down:** the row limit and upload time as a measured budget, not a journey; CSV and JSON forms of the same schedule give the same digest.

#### J26. Annual income tax return

- **Actors:** T. **Seed:** T registered for income tax, year end 12-31; the 2026 year `open` after 2027-01-01.
- **Risk:** Medium. **FIL:** FIL-001 (annual cadence), FIL-006, FIL-010 (required attachment), FIL-029 (attachment checklist, digital side).
- **Target:** P, `TestFilingJ26AnnualIncomeTaxThroughHTTP`, `filing_income_tax_journey_test.go`.
- **Steps:** read the form; draft; submit without the required attachment: 422 naming the attachment; attach; submit; receipt; assessment computed by typed formula kinds with pinned bands; posted. A return that computes a tax goes through the computing path, not the declared-totals path that VAT and payroll use.

#### J27. The same figures through two channels give the same assessment

- **Actors:** T, T2. **Seed:** S6.
- **Risk:** Medium. **FIL:** FIL-007. **Target:** P, `TestFilingJ27ChannelParityThroughHTTP`, `filing_channel_journey_test.go`.
- **Steps:** T files F1 as JSON through the API; T2 files F1 as a structured file upload. Both versions have the same canonical content digest (apart from identity fields) and the same assessment. A nil return through the text menu channel (the registry's micro channel exists today) gives the same result as a nil return through the API. A form whose definition does not allow a channel refuses it: 409, `/channel`, `not_allowed`. Parity means the same assessment for the same content, per review gap G29.

### 4.2 Stage 5: officer lifecycle

#### J12. Cancel the latest version; the previous one stands again

- **Actors:** T, M, C, SUP. **Seed:** S5 (version 1 superseded by version 2, both acknowledged).
- **Risk:** High. **FIL:** FIL-042, FIL-045. **Target:** P, `TestFilingJ12CancelLatestVersionThroughHTTP`, `filing_officer_journey_test.go`.
- **Steps:**
  1. [M] `POST /api/v1/returns/{return}/cancellation-requests` with no reason: 422. With a reason: 201, `proposed`.
  2. [M] decides own request: 403.
  3. On a separate return whose only version is still in flight (Accounting unavailable), [C] approves a cancellation request: 409, `/version`, `version_in_flight` (the PRD's FIL-045 example). The request stays `proposed` and can be approved once the version posts.
  4. Back on the main return, [C] approves: version 2 is cancelled; standing version 1.
  5. Simulated Accounting, in order: post v1, reverse v1, post v2 (seed); then reverse v2, then post v1 again **under a new reference**. Five rows. No earlier row was edited.
  6. [T] reads: version 2 `cancelled`, version 1 standing, both readable; a cancellation notice once.
  7. A return with only one version is cancelled: no version stands, and the obligation goes to whatever the clock says (`overdue` here, since the due date has passed), never blindly to open.
  8. [M] asks to cancel a deemed assessment through this route: 409, `authority_initiated_not_cancellable`.
- **Time travel:** past the due date for step 7. **Across modules:** out, reversal and re-posting. In, acknowledgements.
- **One layer down:** cancellation racing an amendment; the order "cancel the payment request before reversing the liability".

#### J23. Senior override of the extension limit

- **Actors:** T, C, SNR. **Seed:** the end of J8 step 9 (limit reached).
- **Risk:** Low. **FIL:** FIL-004 (the override clause). **Target:** P, `TestFilingJ23ExtensionLimitOverrideThroughHTTP`, `filing_extension_journey_test.go`.
- **Steps:** [C] tries to approve beyond the limit: 409, `extension_limit_reached`. [SNR] records an override with a reason and approves: the due date moves; history shows the override, the actor and the reason. [SNR] cannot both request and approve: 403.

#### J28. Assessment fails a statutory check: rejection or correction

- **Actors:** T, M, C, DSUP. **Seed:** a return that passes entry checks and fails a statutory cross-check at assessment (a pack rule built for the test).
- **Risk:** High. **FIL:** FIL-036. **Target:** P, `TestFilingJ28RejectionAndCorrectionThroughHTTP`, `filing_officer_journey_test.go`.
- **Steps:** the version reads `awaiting_approval` with the failing rule named; nothing is handed to Accounting. Branch one: the supervisor confirms rejection: version `rejected`, a rejection notice once, and the obligation returns to `open` or `overdue` by the clock. Branch two (second return): the supervisor sends it back with comments; the filer corrects and resubmits; assessed and posted. The same officer cannot propose and confirm: 403. An authority-initiated version is rejected without a taxpayer notice.

#### J29. Officer revision approved on the differences only

- **Actors:** M, C, T. **Seed:** S2.
- **Risk:** High. **FIL:** FIL-043, FIL-020. **Target:** P, `TestFilingJ29OfficerRevisionThroughHTTP`, `filing_officer_journey_test.go`.
- **Steps:** [M] `POST /api/v1/returns/{return}/revision-requests` changing two fields with a reason: `proposed`, version `awaiting_approval`. [C] reads the request: only the two changed fields with original, revised and difference, and the change in tax due. [M] decides: 403. [C] approves: reversal of version 1 and posting of version 2 at Accounting; taxpayer notified. A second revision marked as a silent clerical fix posts without a taxpayer notice and with full history. A revision with no change: 422, `no_change`.

#### J30. Arithmetic error corrected automatically, with its appendix

- **Actors:** T. **Seed:** S1, December `open`; the pack's auto-correction tolerance set for the test.
- **Risk:** Medium. **FIL:** FIL-037. **Target:** P, `TestFilingJ30ArithmeticAutoCorrectionThroughHTTP`, `filing_officer_journey_test.go`.
- **Steps:** [T] files F6 (net declared 5000.00, correct 6000.00). The filed version is kept exactly as filed. A new auto-corrected version stands, with an appendix row: field `box_05_net_tax_due`, original 5000.00, corrected 6000.00, difference -1000.00. One posting for 6000.00, no posting for 5000.00. The correction is always a new version (review gap G17). The corrected version keeps the filer's own filing date for lateness. An error outside the tolerance is a blocking `total_mismatch` as in J2. Tolerances are whole minor units.

#### J31. Return filed to the wrong period is moved to the right one

- **Actors:** M, C, T. **Seed:** a paper-origin or officer-captured return posted to January that belongs to February, same taxpayer.
- **Risk:** High. **FIL:** FIL-046, limited to one taxpayer per review gap G28. **Target:** P, `TestFilingJ31ReattributionThroughHTTP`, `filing_officer_journey_test.go`.
- **Steps:** [M] `POST /api/v1/returns/{return}/reattribution-requests` to the February obligation with a reason; [C] approves. January's version is cancelled and reversed and its obligation follows the clock; February receives a copied version (kind `copy`), is `filed`, assessed and posted. Target already filed: the copy becomes an amendment needing its reason. Target of another taxpayer: 409, `not_allowed`. Target tax type not held in Filing's registration view: 409, `registration_not_eligible`.

#### J32. Group extension for many taxpayers

- **Actors:** M, SNR, T1 to T4. **Seed:** four taxpayers with an open obligation of the same kind; T3 already at the extension limit; T4 already filed.
- **Risk:** Medium. **FIL:** FIL-044. **Target:** P, `TestFilingJ32GroupExtensionThroughHTTP`, `filing_extension_journey_test.go`.
- **Steps:** [M] `POST /api/v1/group-extension-requests` with the four TINs and a reason; [SNR] approves once. T1 and T2 move together, in one transaction, each with its own notice. T3 and T4 are listed as not eligible with a reason each (review gap G26). An unknown TIN in the list: 422 with its index. The PRD's 450 members is a package test of one transaction.

#### J33. Refund claim above the threshold is posted with a hold flag

- **Actors:** T. **Seed:** S1, December `open`; pack threshold for automatic release set below 20000.00.
- **Risk:** Medium. **FIL:** FIL-022 (the threshold part; scoring models are parked). **Target:** P, `TestFilingJ33RefundHoldFlagThroughHTTP`, `filing_handoff_journey_test.go`.
- **Steps:** [T] files F5 (net -20000.00): receipt at once, not delayed. The handoff carries a negative amount and `refund_verification_hold: true`. A claim below the threshold carries `false`. Filing sends the signed amount; debit or credit is Accounting's classification.

### 4.3 Stage 6: non-filers

#### J13. Deemed assessment, then the real return; Day 91 under a relief hold

- **Actors:** T, ENF, ENFM, SVC. **Seed:** S2 for December (so there is a prior period to base an estimate on), January never filed. A relief hold event for T and VAT delivered into Filing's relief view.
- **Risk:** High. **FIL:** FIL-018, FIL-041, FIL-048, FIL-049. **Target:** P, `TestFilingJ13DeemedThenActualAndDay91ThroughHTTP`, `filing_nonfiler_journey_test.go`.
- **Steps:**
  1. Clock to day 91 after January's effective due date, daily work: January is `escalated`; exactly one non-filer case request reaches the simulated enforcement receiver, carrying `collection_actions_blocked: true`. The case opens despite the hold.
  2. Daily work again, and on the next day: still one case request.
  3. [ENF] `POST /api/v1/deemed-assessments` for January: the prior period's return is shown as the baseline; the proposal needs an amount and a basis; no estimate comes from code.
  4. [ENF] decides: 403. [ENFM] approves: deemed version handed over and posted; a deemed assessment notice once.
  5. [T] files the actual January return for a different amount: accepted. In one handoff sequence, the deemed posting is reversed and the actual posted; the deemed reads `replaced`. The actual return is late by its own filing date.
  6. Simulated Accounting: post deemed, reverse deemed, post actual. Three rows.
- **Time travel:** one long jump. **Across modules:** in, relief hold events. Out, enforcement case request and three handoffs.

#### J34. Six nil returns in a row raise a signal

- **Actors:** T, SVC. **Seed:** S1; pack streak threshold six.
- **Risk:** Low. **FIL:** FIL-005 (the streak). **Target:** P, `TestFilingJ34ChronicNilSignalThroughHTTP`, `filing_nonfiler_journey_test.go`.
- **Steps:** file six monthly nil returns across six clock positions. After the sixth posts: exactly one risk signal event, and the sixth return still has a valid receipt. A seventh nil does not raise a second signal for the same streak. A non-nil return resets the count.

#### J35. Deemed assessment: send back, reject, and the taxpayer files first

- **Actors:** ENF, ENFM, T. **Seed:** as J13 step 2, on three obligations.
- **Risk:** High. **FIL:** FIL-048. **Target:** P, `TestFilingJ35DeemedDecisionBranchesThroughHTTP`, `filing_nonfiler_journey_test.go`.
- **Steps:** proposal on an obligation that is not overdue, or that has an active return, or of an ineligible tax type: 409, `deemed_not_eligible`. A second proposal while one is open: refused. Send back: the proposal returns to the officer and can be resubmitted. Reject: closed, nothing handed over. The taxpayer files while a proposal awaits approval (the PRD's 14:05 example): the proposal reads `auto_rejected`, the manager's later approval is refused with `invalid_state`, and the actual return goes on to assessment. Nothing deemed ever reaches Accounting in that branch.

#### J36. Day 91 when the relief view is not ready; a rerun opens no second case

- **Actors:** SVC, AUD. **Seed:** two overdue taxpayers at day 91; Filing's relief view is ready for one and not ready for the other.
- **Risk:** High. **FIL:** FIL-049. **Target:** P, `TestFilingJ36Day91ReliefUnknownThroughHTTP`, `filing_nonfiler_journey_test.go`.
- **Steps:** daily work: the first taxpayer gets a case request with `collection_actions_blocked: false`. The second is skipped, counted in the run's skipped figure, and not guessed either way. The relief view becomes ready; the next daily work opens the second case once. A crash in the middle of the run (package level) and a rerun produce no second case: one case per key is a database rule.

#### J37. Filing performance report

- **Actors:** AUD or a reporting role. **Seed:** a closed quarter with a known mix: on-time, late, unfiled, paper and electronic, across two tax types.
- **Risk:** Low. **FIL:** FIL-024. **Target:** P, `TestFilingJ37PerformanceReportThroughHTTP`, `filing_report_journey_test.go`.
- **Steps:** `GET /api/v1/reports/filing-performance` for the quarter: exact numerators and denominators for the on-time rate and the electronic share, by tax type and segment, matching the seeded counts. An open quarter is marked provisional. A taxpayer token is refused.

### 4.4 Stage 7: paper

#### J14. Paper: counter receipt, batch, two blind captures, discrepancy, assessment

- **Actors:** INT, a dispatch and a receiving officer, CAP1, CAP2, DSUP, T. **Seed:** S1, December `open`; VAT set to double capture in the pack.
- **Risk:** High. **FIL:** FIL-009, FIL-029, FIL-030, FIL-031, FIL-033, FIL-034. **Target:** P, `TestFilingJ14PaperPathThroughHTTP`, `filing_paper_journey_test.go`.
- **Steps:**
  1. [INT] `POST /api/v1/paper-receipts` with stamp date 2027-01-19: a fact-of-filing receipt, issued once; the obligation is `filed` on the stamp date.
  2. Batch assembled; dispatch with a physical count different from the system count: 409, `count_mismatch`. With the right count: sent; received with the right count.
  3. [CAP1] first capture. [CAP1] opens the second pass: 403. [CAP2] opens it: every field blank, nothing of the first pass visible in the response.
  4. [CAP2] keys one field differently: the document awaits verification. [DSUP] reads the discrepancy: only that field, both values. [DSUP] resolves.
  5. The captured document becomes a submitted version with channel paper and legal filing date 2027-01-19, although capture happened weeks later: `on_time: true`.
  6. Assessed and posted through the same pipeline as J2: the same figures give the same assessment as the digital return.
- **Time travel:** counter day, then capture after the due date. **Across modules:** out, one handoff.
- **One layer down:** the database rule that the two capture officers differ; matching passes go straight to captured.

#### J38. Counter intake rules: missing attachment, e-filing required, capture mode

- **Risk:** Medium. **FIL:** FIL-009, FIL-029, FIL-030. **Target:** P, `TestFilingJ38CounterIntakeRulesThroughHTTP`, `filing_paper_journey_test.go`.
- **Steps:** a return type with a required attachment presented without it: refused, naming the attachment (or logged incomplete if the pack says so). A taxpayer in a segment the pack requires to file electronically: 409, `electronic_filing_required`, until a supervisor waiver is recorded. A front-capture return type opens data entry at once; a double-capture type queues for a batch. The receipt printed a second time: the print route records who and when and marks the copy as a reprint (it is not refused). The same barcode scanned twice: refused.

#### J39. Batch custody: size split, count mismatch, a missing document

- **Risk:** Medium. **FIL:** FIL-031, FIL-035. **Target:** P, `TestFilingJ39BatchCustodyThroughHTTP`, `filing_paper_journey_test.go`.
- **Steps:** with a test pack batch size of 3, four received returns at one office give a batch of 3 and a batch of 1 (the PRD's 25 into 20 and 5 is a package test). A batch received with one form short: split; the present documents go on; the missing one is `missing` and the taxpayer is told once; its obligation returns to the clock's state. Discard of the missing document is refused while no other effective version exists for the period, and allowed once the taxpayer has refiled.

#### J40. Allocation to the least loaded officer; a rejecting officer is excluded

- **Risk:** Low. **FIL:** FIL-032. **Target:** P, `TestFilingJ40AllocationThroughHTTP`, `filing_paper_journey_test.go`.
- **Steps:** officer A has more open documents than officer B; the batch goes to B. A tie is broken by a fixed, documented rule so the test is deterministic. B rejects the batch with a reason; it is allocated again and never to B, even when B is again the least loaded.

#### J41. Fact-of-filing corrected before capture

- **Risk:** Medium. **FIL:** FIL-047. **Target:** P, `TestFilingJ41PreCaptureCorrectionThroughHTTP`, `filing_paper_journey_test.go`.
- **Steps:** a counter receipt logged to the wrong period, still uncaptured: a correction is proposed and approved by a second person; the original obligation follows the clock, the right period is `filed` on the original stamp date, and a revised receipt is issued while the first is marked replaced. An attachment-only correction issues no new receipt. A correction asked after capture has begun is refused and pointed to re-attribution (J31).

#### J42. Pre-populated form issued, reprinted, and blocked once filed

- **Risk:** Low. **FIL:** FIL-026. **Target:** P, `TestFilingJ42PrepopulatedIssuanceThroughHTTP`, `filing_paper_journey_test.go`.
- **Steps:** a form is issued for an open obligation; a reprint raises the print count and records who and when without changing any state; issuance for an obligation that is already `filed` is refused with `return_already_filed`.

---

## 5. Parked journeys

These belong to requirements the review parks. They get numbers now so later work does not collide, and they count toward no confidence figure until their requirement is taken up.

| ID | Journey | FIL | Waits for |
|---|---|---|---|
| J43 | A draft opens pre-filled from third-party data, with the source shown and an override recorded | FIL-013 | Third-party data feeds |
| J44 | Auto-assessment issued and final after the objection window | FIL-014 | Pre-fill data; one definition of "provisional" (review gap G30) |
| J45 | VAT boxes filled from an e-invoice feed | FIL-015 | An e-invoice feed |
| J46 | Payday payroll events add up to the monthly payroll return | FIL-016 | A payroll event feed |
| J47 | Benign differences shown to the taxpayer; sensitive ones to officers only | FIL-023 | Third-party data and the risk module |
| J48 | Non-resident simplified VAT in two currencies | FIL-012 | Multi-currency money in the pack |
| J49 | Ad hoc duty return matched against a payment at intake | FIL-028 | A payments contract (review coupling C9) |
| J50 | A form schedule computed by a sandboxed module | FIL-025 | Decided against for now (Q2) |
| J51 | Nil return through the text menu channel alone | FIL-005, FIL-007 | Covered inside J27 once that channel carries filing; a separate journey only if the channel grows |

---

## 6. Where journeys and roadmap meet

The roadmap's items claim journeys by these IDs. The rule this catalogue asks the roadmap to adopt: **an item that finishes a journey's last step is not done until that journey's test exists at its target level and its row in the report's matrix is updated.** A journey that is half built stays at N in the figure.

| Review slice | Journeys it completes | Journeys it only starts |
|---|---|---|
| 0.2 schema and role | Boundary tests (report section 9) | |
| 0.4 pack calendar and time zone | | J1, J3, J22 |
| 1.1 registration view | J15 | J1 |
| 1.2 obligations | J1, J22 | |
| 1.3 definition, draft, validation | J17, J24 | J2, J16 |
| 1.4 submission, guard, receipt | J3, J7, J16 | J2 |
| 1.5 assessment | | J2 |
| 1.6 handoff | J2, J11 | |
| 1.7 nil | J4 | |
| 2.1 and 2.2 overdue and lateness | J5 | |
| 2.3 extensions | J8 | |
| 2.4 amendments | J6, J19 | |
| 2.5 registry ports answered | J20 | |
| 2.6 verifiable receipt | J18 | |
| Stage 3, one slice per event | J10a to J10e | |
| Stage 4 | J9, J21, J25, J26, J27 | |
| Stage 5 | J12, J23, J28 to J33 | |
| Stage 6 | J13, J34 to J37 | |
| Stage 7 | J14, J38 to J42 | |

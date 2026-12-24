# CivicLevy Filing: test, journey and proof plan

Task `cl-filing-test-plan`. Written 2026-12-24. Repository `mtjikuzu/civiclevy`, read at `246a728`; `origin/main` had moved to `0733b73` by the end and was checked for changes to the harness. Nothing in the repository was changed. The full journey catalogue is the companion file [filing-journeys.md](filing-journeys.md).

---

## 1. Summary

1. **The catalogue has 46 active Filing journeys and 9 parked ones.** The review's J1 to J15 keep their numbers. J10 is split into five legs (one per registry event), and 27 journeys are added for workflows the PRD implies but the review did not number: warning acknowledgement, form versions by date, the public receipt check, an amendment while the earlier version is in flight, the registry's gates answered by the real Filing, a holiday calendar change, the draft lifecycle, and the agent, officer, non-filer and paper workflows. Every journey states its actors, seed, API steps, the field and reason asserted at each refusal, stored state and events, time travel, cross-module effects, risk, FIL requirements, target level, test name and file.

2. **The first release (stages 1 to 3) is 22 journeys, all targeted at the production build.** If all 22 land as planned the Filing figure is **95.0%** plain and risk-weighted, against the 90% bar. The plan has real slack: up to ten journeys could land one level down and the figure would still be 90.5%. It has little slack for a journey that is missing altogether: one missing journey costs 2.7 points, and two take the figure below 90%.

3. **Two first-release journeys depend on groundwork that could slip, and I name them so they are not discovered late.** J3 (the deadline second) cannot be proved without pack time zones, which the pack validator refuses today. J10e (year end change) needs annual obligations to exist. If both were missing the figure would be 89.5%. The roadmap should treat pack time zones as a hard prerequisite of slice 1.4, not as optional groundwork.

4. **The test infrastructure Filing needs is small and all of it goes through production wiring.** A simulated Accounting receiver and a simulated enforcement receiver as shipped local adapters behind the real event contract, controlled by a fixture directory in the style the registry already uses for its other local adapters; a filing clock helper; a stepped delivery mode; and seeding only through public routes. Two existing gaps should be closed first: the harness runs the dispatcher without the after-poll hooks the binary registers, and the harness counts tables only in the `public` schema.

5. **CI fits, but with less room than "7.7 minutes" suggests.** Over the last 14 successful main runs the job took between 5.7 and 8.4 minutes, median 7.1, with about 80 seconds of noise on similar code. I estimate the first release adds 40 to 70 seconds. That keeps the median near 8 minutes but puts the worst runs at 9 to 9.6 minutes. So the plan sets a budget per journey (2 seconds local, about 4 on CI), a budget per package, two trip wires, and one saving to take **before** Filing's migrations land: cloning end-to-end test databases from the migrated template, as package tests already do. When the budget is exhausted the honest options are listed in section 10. Sharding and skipping are not among them.

6. **The duplicate-certificate bug has a general lesson, and the plan applies it everywhere.** That bug came from two correct paths that could each create the same artefact. For Filing, section 6 lists every artefact that more than one path can create (obligation, receipt, posting, reversal, notice, reminder, case request) and requires a test that fires all paths together, in either order, each repeated, and finds exactly one. Each is backed by a database uniqueness rule on the business key.

7. **Open product points were decided, not escalated.** Thirteen decisions are listed in section 13, each on the recommendation that best fits the settled answers Q1 to Q10. None needs the captain.

---

## 2. What I did

- Read the Filing PRD review in full (written against the PRD now at [prd/filing-prd-v1.2.pdf](prd/filing-prd-v1.2.pdf)), the Filing PRD's 50 requirements with their acceptance examples, the registry journey map and its re-audit, and the settled decisions in the brief.
- Read the registry's end-to-end harness and journey tests so the plan fits what exists: `test/e2e/harness_test.go`, `journey_harness_test.go`, `field_validation_test.go`, `runner.go`, the certificate replacement and pass journeys, and the mandates journey.
- Read how events and background work really run: `internal/delivery` (dispatcher, receiver, recovery, config), `internal/jobs/lease.go`, `internal/wiring`, `cmd/civiclevy/main.go` and `scheduler.go`, the simulated Filing in `internal/registration/filing.go`, the fail-closed subscriber, and the AsyncAPI `filing` channel.
- Measured: CI timings for 14 recent main runs and per-package times, and a local timed run of the whole `test/e2e` package against a private PostgreSQL 18 container (started and stopped by me).
- Verified by computation every calendar date the journeys rely on, and the confidence arithmetic.
- Did not write the roadmap. The parallel roadmap scout had not published item IDs when I finished, so this plan references the review's stage and slice numbers, and [filing-journeys.md](filing-journeys.md) section 6 maps each slice to the journeys it completes.

---

## 3. Method

The method is the registry's, unchanged, so the two modules can be read on one scale.

- **Three layers.** Production build (`test/e2e`, built by `wiring.Build`, `wiring.Routes`, `wiring.NewHTTPServer`, real HTTP on loopback, real PostgreSQL, a database per test). Package server (real routes and database, server assembled by the test). Direct call.
- **Four levels.** P 95, K 85, S 65, N 35, defined in `filing-journeys.md` section 0. A journey is graded on its spine; a missing named step keeps it at K.
- **Risk weights.** High 3, medium 2, low 1.
- **The figure.** The mean of journey scores, plain and risk-weighted. The registry stands at 91.8% plain and 92.7% weighted over 57 journeys (re-audit at `246a728`; two more production journeys have merged since and were not re-audited here).
- **Journey style.** A table of named steps, each with an action and the expected durable snapshot, asserted after every step (the pattern in `test/e2e/certificate_replacement_journey_test.go`).

Three additions for Filing:

1. **Every refusal is asserted twice:** the problem (status, pointer, reason, non-empty detail) and the unchanged snapshot. The registry's field-validation test already does this ("no rows written"); Filing does it on every refused step of every journey.
2. **Counts are exact.** "At least one notice" is never an assertion. Most Filing defects worth catching are a second copy of something.
3. **A slice is not done until its journey is at target level.** The roadmap's done criteria should carry this (`filing-journeys.md` section 6).

---

## 4. Bad-values tables per return type

Style: the registry's `fieldValidationCase` table (`test/e2e/field_validation_test.go:125`). For every case: send the bad value, expect 422 naming the pointer and reason with a non-empty detail, confirm nothing was written, then send the valid value and confirm it is accepted and stored.

One change from the registry's test, for time: the registry gives every case its own app and database (about 0.6 seconds each). Filing runs **one app per table** and walks the cases in sequence against one draft, checking the snapshot after each. That is sound because a refused command leaves no state, and the table itself proves that.

Each table runs against two routes: saving the draft (`PUT /api/v1/returns/{return}/draft`) where the fault is one of form, and validation plus submission where the fault is one of content. File: `test/e2e/filing_field_validation_test.go`, test `TestFilingFieldValidationRefusesBadValuesOnProductionBuild`, one subtest per return type.

### 4.1 Monthly VAT (first release)

Valid baseline: set F1 (`filing-journeys.md` section 1.4).

| Field | Bad value | Pointer | Reason | Refused at |
|---|---|---|---|---|
| `box_01_std_sales` | absent | `/fields/box_01_std_sales` | `required` | validation, submission |
| | `"abc"` | same | `invalid_money` | draft save |
| | `"250000.005"` (more decimals than the pack scale) | same | `invalid_money` | draft save |
| | `"250,000.00"` (grouping) | same | `invalid_money` | draft save |
| | `250000` (a JSON number, not the wire form) | same | `invalid_format` | draft save |
| | `"-1.00"` | same | `negative_not_allowed` | validation |
| | a value above the largest amount the type holds | same | `invalid_money` | draft save |
| `box_02_output_vat` | absent | `/fields/box_02_output_vat` | `required` | validation |
| | `"-1.00"` | same | `negative_not_allowed` | validation |
| | far from rate times sales | same | warning `output_vat_rate_deviation`, not an error | validation (warning) |
| `box_03_input_vat` | absent | `/fields/box_03_input_vat` | `required` | validation |
| | `"-1.00"` | same | `negative_not_allowed` | validation |
| | above the pack share of output VAT | same | warning `input_output_ratio_high` | validation (warning) |
| `box_04_import_vat` | absent | none | accepted; the field is optional and reads as 0.00 | |
| | `"x"` | `/fields/box_04_import_vat` | `invalid_money` | draft save |
| | `"-1.00"` | same | `negative_not_allowed` | validation |
| `box_05_net_tax_due` | absent | `/fields/box_05_net_tax_due` | `required` | validation |
| | not equal to box 2 minus box 3 minus box 4 | same | `total_mismatch` | validation |
| | negative and consistent (a refund claim) | none | accepted | |
| any | a field id the form does not define | `/fields/<id>` | `unknown_field` | draft save |
| `revision` | absent | `/revision` | `required` | draft save |
| | older than stored | `/revision` | `stale_revision` (409) | draft save |
| `acknowledged_warnings` | a code that is not raised | `/acknowledged_warnings/0` | `unknown_code` | submission |
| | a raised warning not listed | `/acknowledged_warnings` | `warning_not_acknowledged` | submission |
| `Idempotency-Key` header | absent | the header | `required` | submission |
| body | not JSON, or an array | the registry's existing malformed-body problem | | every route |

### 4.2 Nil return (first release)

| Field | Bad value | Pointer | Reason |
|---|---|---|---|
| `nil` | `"yes"` | `/nil` | `invalid_format` |
| any money field with `nil: true` | non-zero | `/fields/<id>` | `nil_requires_zero` |
| `nil: true` on a return type whose form does not allow nil | | `/nil` | `not_allowed` |

### 4.3 Amendment (first release)

| Field | Bad value | Pointer | Reason |
|---|---|---|---|
| `reason` | absent or blank | `/reason` | `required` |
| | longer than the limit | `/reason` | `too_long` |
| content | identical to the standing version | `/fields` | `no_change` |
| content | every row of table 4.1 | as 4.1 | as 4.1 |

### 4.4 Extension request and decision (first release)

| Field | Bad value | Pointer | Reason |
|---|---|---|---|
| `reason` | absent | `/reason` | `required` |
| | too long | `/reason` | `too_long` |
| `decision` | not `approve`, `reject` or `send_back` | `/decision` | `unknown_code` |
| `reason` on a rejection | absent | `/reason` | `required` |
| `revision` | stale | `/revision` | `stale_revision` (409) |

### 4.5 Monthly payroll return and its schedule (stage 4)

| Field | Bad value | Pointer | Reason |
|---|---|---|---|
| `total_paye_declared` | absent, malformed, negative | `/fields/total_paye_declared` | `required`, `invalid_money`, `negative_not_allowed` |
| | differs from the sum of the schedule column | same | `schedule_total_mismatch` |
| schedule | absent | `/schedules/paye_emp_list` | `required` |
| | more rows than the pack limit | same | `too_many_rows` |
| | a file that is not one of the allowed formats | same | `invalid_format` |
| | a missing or renamed column | `/schedules/paye_emp_list/columns/<name>` | `missing` |
| row `employee_tin` | absent | `/schedules/paye_emp_list/rows/<n>/employee_tin` | `required` |
| | wrong format or check digit | same | `invalid_tin` |
| | the same TIN on two rows | same, on the second row | `mismatch` |
| row `gross_remuneration`, `pension_deduction`, `paye_withheld` | malformed or negative | the cell | `invalid_money`, `negative_not_allowed` |
| row `paye_withheld` | above `gross_remuneration` | the cell | `row_arithmetic` |

The schedule table adds one assertion of its own: **every bad row is reported in one answer, with its row number**, never only the first.

### 4.6 Annual income tax (stage 4)

The same generic rows (required, malformed, negative, unknown field, total mismatch) over that form's fields, plus: required attachment absent (`/attachments/<code>`, `required`); attachment of a type that is not allowed (`not_allowed`); a year that is not the obligation's (`/period`, `mismatch`).

### 4.7 Officer and paper inputs (stages 5 to 7)

| Input | Bad value | Pointer | Reason |
|---|---|---|---|
| Revision, cancellation, re-attribution request | no reason; no change; target obligation unknown | `/reason`; `/fields`; `/target_obligation` | `required`; `no_change`; `unknown_code` |
| Group extension | empty list; unknown TIN; duplicate TIN | `/members`; `/members/<i>/tin`; same | `required`; `invalid_tin`; `mismatch` |
| Deemed assessment proposal | no amount; negative amount; no basis | `/amount`; `/amount`; `/basis` | `required`; `negative_not_allowed`; `required` |
| Counter receipt | stamp date in the future; stamp date absent; TIN malformed; attachment missing from the checklist | `/stamp_date`; `/stamp_date`; `/tin`; `/attachments/<code>` | `future_date`; `required`; `invalid_tin`; `required` |
| Batch dispatch or receipt | count absent or negative | `/physical_count` | `required`, `invalid_format` |
| Capture attempt | every row of the return type's own table | as that table | as that table |

One rule for all tables: **a new field or rule cannot merge without its row.** A small test compares the field ids in the pack's form definition with the field ids covered by the table and fails on any that is missing, so the table cannot fall behind the form.

---

## 5. Duplicates and idempotency

| # | Case | Expected | Level |
|---|---|---|---|
| D1 | Submission repeated with the same key and body | The same receipt; one version | P (J2, J7) |
| D2 | Same key, different body | 409 `idempotency_key_conflict` | P (J7) |
| D3 | Submission or bulk submission with no key | Refused, naming the header | P (J2, J9) |
| D4 | Same key while the first call is still running | 409 `idempotency_in_progress` with `Retry-After: 1`; afterwards the stored answer | K (race test) |
| D5 | A different key with the same content for the same obligation | 409 `return_already_filed`. The business key is the guard, not the idempotency key | P (J7) |
| D6 | A return started twice for one obligation | 409 `draft_already_open`, naming the draft | P (J7) |
| D7 | A bulk batch repeated with the same key | The same batch reference; nothing filed twice | P (J9) |
| D8 | The same client and period twice inside one batch, or across two batches | One accepted; the other item refused with `return_already_filed` | P (J9), K |
| D9 | A second extension request while one is undecided | 409 `extension_request_pending` | P (J8) |
| D10 | The daily work run twice on one day | The second run changes nothing | P (J1, J5) |
| D11 | A reminder step for an obligation | At most one per obligation and step | P (J5) |
| D12 | The liability handoff | One posting per return, version and kind, however many deliveries | P (J11) |
| D13 | The receipt read many times | The same reference and digest; no reissue | P (J2) |
| D14 | A decision on a request already decided | 409 `request_already_decided` | P (J8) |
| D15 | A second deemed proposal for one obligation | Refused | P (J35) |
| D16 | The Day 91 run repeated | One case request per key | P (J13, J36) |
| D17 | A counter receipt printed twice; a barcode scanned twice | Reprint only through its own logged route; a second scan refused | P (J38) |
| D18 | The same schedule file uploaded twice | Recognised by digest; stored once | P (J25) |

Every row has a database rule behind it, and one package test per rule attempts the forbidden second insert directly and expects the constraint to refuse. The API guard and the database guard are both proved; neither is trusted alone.

---

## 6. Concurrency and races

**The lesson from the duplicate certificate** (PR https://github.com/mtjikuzu/civiclevy/pull/298; regression `TestE9bAmendmentCompletionAndReplacementDeliverRepeatedInEitherOrder`, `internal/registration/credential_replacement_test.go:53`). Amendment completion and replacement were each correct alone. Together they produced two valid certificates. No single-path test could have caught it. The fix was proved by a table over both delivery orders, each event repeated, asserting exactly one valid credential.

Applied to Filing: for every artefact, list every path that can create it, then test the paths together.

| Artefact | Paths that can create it | The test asserts exactly one |
|---|---|---|
| Obligation for a period | The start event; snapshot repair; the daily horizon extension; restoration after a reversed deregistration; a frequency or year end change | Obligation per registration, return type and period start |
| Standing version | Submission; amendment; officer revision; auto-correction; cancellation moving the pointer back; deemed replacement | Standing version per return |
| Posting at Accounting | First delivery; retry; requeue of a dead letter; redelivery after a lost answer | Posting per return, version and kind |
| Reversal | Amendment; cancellation; deemed replacement; re-attribution | Reversal per posting |
| Assessment notice | Acknowledgement; a repeated acknowledgement; requeue | Notice per version |
| Reminder | The daily run; catch-up at start-up; a manual run of the due work | Reminder per obligation and step |
| Overdue mark and its event | The daily run; derivation of a back period; a due date moved by extension or calendar | Overdue event per obligation and due date |
| Non-filer case request | The Day 91 run; its rerun; a manual escalation | Case request per taxpayer, tax type and period |
| Receipt | Submission; an idempotent retry; a receipt read | Receipt per version |

Each row is one package test in the "both triggers, either order, each repeated" form, plus the journey named in the catalogue.

**Race tests.** The pattern is the registry's: a start channel and a `sync.WaitGroup` release N requests at once; exactly one wins; each loser gets a structured refusal and leaves no state (`e2aRaceSubmissions`, `internal/registration/e2a_test.go:109`; eight concurrent verdicts applied once in `TestR11cConcurrentVerdictsApplyOnce`).

| # | Race | Expected | Level |
|---|---|---|---|
| R1 | Two submissions of the same draft at once | One 201; one 409 (`stale_revision` or `return_already_filed`); one version, one receipt, one handoff | P and K |
| R2 | Taxpayer and agent each start a return for the same obligation | One return; the other 409 naming it | K |
| R3 | The same idempotency key twice at once | One runs; the other gets `idempotency_in_progress`, then the stored answer | K |
| R4 | Two daily runs at once, and the scheduler with a manual run | The job claim lets one do the work; one overdue mark and one reminder per obligation and step | K |
| R5 | The overdue sweep against a submission at the deadline | Either (filed on time, never overdue, no reminder) or (overdue, then filed late). Never a reminder for a filed obligation, and never an on-time return left overdue | K, with J3 at P for the fixed order |
| R6 | Two checkers decide one extension request (approve against reject) | One applies; the other 409; the due date moves at most once | K |
| R7 | Two amendments at once | One new version; version numbers dense and unique | K |
| R8 | An acknowledgement arriving while an amendment is submitted | The amendment either waits (`awaiting_prior`) or goes straight through; never two standing versions | K, with J19 at P |
| R9 | The same acknowledgement processed twice at once | One move to `posted`, one notice | K |
| R10 | Two registry events for one registration handled at once | The result equals handling them in order | K |
| R11 | Two Day 91 runs at once | One case request per key | K |
| R12 | A deemed approval against the taxpayer's actual return | Either auto-rejected, or approved and then replaced. Never a posted deemed and a posted actual both standing | K, with J35 at P for one order |
| R13 | Two capture officers open the second pass at once | One holds it; the other 409 `capture_pass_taken` | K |
| R14 | Two draft saves at once | One wins; the other `stale_revision` | K |
| R15 | Many taxpayers file at once | Receipt and notice numbers unique and from a sequence | K |

**One race on the production build.** The end-to-end package has no race test today. R1 should exist there too (`TestFilingRaceConcurrentSubmissionOnProductionBuild`, `test/e2e/filing_race_test.go`), because submission is the one place where the production wiring's own pieces (the idempotency middleware, the pool size, the transaction boundary) decide the outcome, and a package server assembles those differently. Eight concurrent submissions of one draft; one receipt. It costs under a second.

Race tests run under `go test -race` if CI adds the flag. It does not have it today (`.github/workflows/ci.yml:87`), and adding it to the whole suite would roughly double test time, so I do not propose it for the job. I list it as an option for the Filing package alone if the budget allows (section 10).

---

## 7. Event redelivery and out of order

The dispatcher delivers at least once and keeps order per key (`internal/delivery/dispatcher.go`). Receivers remove duplicates by receiver and event id (`internal/delivery/receiver.go:118`). So duplicates are normal and must be harmless, and order can only break across keys or on repair. The plan tests what can really happen, and proves the impossible-by-wiring cases one layer down by calling the receiver directly.

**The standard table, applied to every consumer:** (a) the event delivered twice; (b) delivered twice with other events in between; (c) delivered before its predecessor; (d) delivered after a newer snapshot; (e) an unknown version of the event; (f) an event for a subject Filing has never seen. Expected: (a) and (b) change nothing the second time; (c) leaves the view not ready and refuses commands with `registration_view_not_ready` until the missing event or a repair arrives, then settles to the same state as in-order delivery; (d) is acknowledged without effect; (e) is refused and dead-lettered, as receivers do today (`internal/domain/payload.go:14`), and does not corrupt later events; (f) is held or refused, never guessed.

| Consumer | Events | Extra cases |
|---|---|---|
| Filing's registration view (from the registry) | Start; pause; resume; truncate; restore; frequency change; year end change; stub; back periods; later, the fact events that replace these instructions | Each instruction kind against Filing's own derivation, equal; the pairs that can cross: pause and truncate, truncate and restore, frequency change and year end change |
| Filing's mandate view (stage 4) | Mandate granted, changed, revoked | Revoked before granted; an item accepted at the instant of revocation |
| Filing's handoff (from Accounting) | Acknowledged; refused | Twice; for an unknown business reference (dead letter, no crash); after the version was cancelled; the acknowledgement of a reversal before that of its posting |
| Filing's relief view (stage 6) | Hold placed; hold lifted | Lifted before placed; view not ready means skip and count, never guess |
| Simulated Accounting (from Filing) | Post; reverse | The same event twice; a different event with the same business reference (the reference is the idempotency key); a reversal before its posting is refused with a reason |
| Simulated enforcement (from Filing) | Non-filer case request | Twice; one case |
| The registry (from Filing) | Return accepted; return posted; draft opened and withdrawn | Twice; the gate answers "unknown" when the facts are not ready |

Where they live: package tests in `internal/filing` for Filing's consumers and in the simulators' own packages for theirs, each as one table test named `Test<Consumer>DeliveredRepeatedlyInEitherOrder`. On the production build, redelivery is proved in J11 (four deliveries, one posting) and late delivery after repair in J15 (old events arrive after the snapshot and change nothing).

**Contract tests.** Every Filing event is in `api/asyncapi.yaml` with a schema id and version; a test fails if the code publishes a type that the file does not list or the file lists one the code never publishes, in the way `TestDocumentMatchesRunningService` does for routes (`api/openapi_drift_test.go:28`). Every 409 reason a Filing route returns must be in the published list in `api/guide.md`; a test walks the reasons declared in code against that list.

---

## 8. Test infrastructure plan

### 8.1 What Filing needs added

| # | Addition | How | Why this way |
|---|---|---|---|
| H1 | **Simulated Accounting receiver** | A shipped local adapter, registered as a delivery destination behind the real event contract. It stores what it receives in its own schema under its own role and answers with an acknowledgement or refusal **event**, which Filing consumes. Behaviour is set by files in a directory named by an environment variable (`CIVICLEVY_ACCOUNTING_DIR`): a file that says "unavailable", a file that says "refuse this business reference with this reason" | The registry's local adapters already work this way (`CIVICLEVY_EID_DIR`, `CIVICLEVY_SMS_DIR`, `CIVICLEVY_CIVIL_DEATH_DIR`, `internal/wiring/wiring.go:73-97`), and the harness already passes environment values (`startAppWithEnvironment`). It is production wiring with a local neighbour, not a test seam. "Posted" can only come from the acknowledgement |
| H2 | **Simulated enforcement receiver** | The same shape, for non-filer case requests (stage 6). One case per key enforced in its own table | Same reasons |
| H3 | **Relief hold input** (stage 6) | Relief events published by a small simulated source through the same outbox and dispatcher, started from a fixture file | Filing consumes events into a local view (review coupling C8); no synchronous call to imitate |
| H4 | **Filing clock helper** | `filingClock` on top of `mutableClock`: `atLocal(date, "23:59:58")` converts through the pack zone; `toDay(date)` sets 02:00 local and runs the daily work once; `assertRunIsQuiet()` runs it again and compares snapshots | Keeps the time rules of `filing-journeys.md` section 1.2 in one place |
| H5 | **Stepped delivery** | The harness can either run the dispatcher loop (as today) or run one dispatch pass on demand, using the production dispatcher and the production after-poll hooks | "Nothing has been delivered yet" (J15) and "exactly the third attempt failed" (J11) become deterministic instead of timing-dependent |
| H6 | **One shared hook list** | Move the list of after-poll hooks out of `cmd/civiclevy/main.go:143-145` into `wiring`, so the binary and the harness run the same list | Today the harness runs `services.Dispatcher.Run` with no hooks. A Filing hook wired only in `main.go` would work in production and never be exercised by a journey, or the reverse. This is an existing gap, not a Filing one |
| H7 | **Seed helpers from public routes only** | `fileVATReturn`, `waitPosted`, `openPeriod`, built on the existing `registerAndApproveTaxpayer` and `activateVAT` | Every seed re-proves the path it uses. No helper inserts into a Filing table |
| H8 | **Restart on the same database** | Reuse the pattern of `TestR14bRestartTearsDownRebuildsAndPreservesState` (`test/e2e/r14b_test.go:256`), with an optional changed pack | J1, J15, J22 and J24 need it |
| H9 | **Filing principals** | Added to `journeyPrincipals()` when stage 5 to 7 roles arrive in the pack | Identity only |
| H10 | **Snapshot helper** | One function that returns the comparable Filing snapshot struct, read through Filing's routes plus the few SQL counts on neighbours | Makes "a refusal changes nothing" one line per step |

### 8.2 What must change in the existing harness

| # | Change | Evidence |
|---|---|---|
| X1 | `tableCount` counts tables only where `schemaname = 'public'`. Once the registry and Filing have their own schemas it will count the wrong thing, and the blank-database reset test built on it will pass for the wrong reason | `test/e2e/harness_test.go:142`; `TestR14bBlankDatabaseResetEmptiesSchemaAndReappliesMigrations`, `test/e2e/r14b_test.go:184` |
| X2 | Database roles are cluster-wide while test databases are per test and created in parallel. A migration that creates the Filing role must be safe when 30 tests run it at once on one cluster, and grants are per database, so a template database must carry them | Package tests clone from a migrated template guarded by an advisory lock (`internal/store/storetest`); the end-to-end harness creates an empty database and applies every migration per test. PR https://github.com/mtjikuzu/civiclevy/pull/302 ("Move registry storage into its own schema and roles") is open now and will set the pattern Filing should follow |
| X3 | The end-to-end harness should clone from the migrated template too | Section 10 |
| X4 | The existing registry journeys assert the simulated Filing by SQL on registry-side tables (`filing_instruction`, `deregistration_filing_instruction`). When the simulated Filing moves out of the registry package (slice 0.5), those assertions must move with it, in the same PR, without weakening | `internal/wiring/delivery.go:69-70` |

### 8.3 Rules

1. **No backdoor.** A journey may read anything. It may write only through a public route or by placing a fixture file for a shipped local adapter.
2. **No sleeping.** Waiting is `journeyWait` polling for a stated condition (500 tries at 10 ms, as today), never a fixed pause. Time passes only by `clock.Set`.
3. **No skipping.** The harness already fails loudly when the test database is absent rather than skipping (`newTestDatabase`), and the capability runner treats a skipped required capability as a failure (`test/e2e/runner.go`). Filing keeps both.
4. **No new browser runs in the first release.** The six browser tests cost 7 to 27 seconds each locally and account for about 77 of the package's 115 test-seconds. Filing is API first; its journeys are API journeys.
5. **One app per journey.** A journey that needs two apps (a restart, or a changed pack) says so and is counted against the budget twice.

---

## 9. Boundary tests

ADR 0001 gives each module its own schema and role. The review's slice 0.2 asks for "a test that the Filing role cannot read a registry table". Proving a negative needs care, so the test is specified here.

**`TestFilingRoleCannotReadRegistryTables`** (package level, beside the Filing migrations):

1. **Positive control first.** Connect as the Filing role. Assert `current_user` is the Filing role and that it is not a superuser and does not own the registry schema. Assert it **can** read one of its own tables. Without this, a broken connection or a superuser connection would make the test pass for the wrong reason.
2. **Enumerate, do not list.** Using the admin connection, read every table, view and sequence in the registry schema from the catalogue. A table added next month is covered without touching the test.
3. **For each one,** as the Filing role: `SELECT`, `INSERT`, `UPDATE`, `DELETE` each fail with SQLSTATE 42501 (insufficient privilege). And `has_table_privilege` is false for each, so the test reports every offender in one run.
4. **Schema level.** `has_schema_privilege(filing role, registry schema, 'USAGE')` is false.
5. **No way round.** The Filing role is not a member of the registry role (`pg_has_role` false). No function owned by another role and marked security definer is executable by the Filing role. `PUBLIC` holds no privilege on any registry object.
6. **The reverse.** The registry role cannot read a Filing table. The same checks, mirrored.
7. **No foreign key crosses a schema.** One catalogue query for constraints whose two tables are in different module schemas returns no rows. This would have caught the existing link from the year end instruction table into the registry's outbox (`internal/store/migrations/00042_year_end_filing_instruction.sql:7`).

**`TestFilingBoundaryOnProductionBuild`** (`test/e2e/filing_boundary_test.go`): the same probe, but through the credentials the production wiring actually gives the Filing module. Roles that exist but are not used prove nothing; this test proves the running app connects Filing code as the Filing role. It also asserts that one full J2 run succeeds with these grants, so the boundary is not achieved by breaking the feature.

**Code boundary.** `TestFilingImportsStayInsideTheModule`: parse the import lines of every file under `internal/filing` and fail on any import of `internal/registration`, `internal/taxpayer` or `internal/party`; and the mirror for those packages importing `internal/filing`. Under a tenth of a second, and it does not depend on the linter's deny-lists being kept up to date (the review notes those lists name packages one by one, so a new package is unprotected until added). The linter rules are still added; this test is the proof.

**The review's own test of independence** ("could Filing move to its own process and database by changing only the wiring package?") is approximated by one more check: `TestFilingStartsWithOnlyItsOwnSchema` builds the Filing module against a database that contains only the Filing schema and the shared delivery tables, and runs its package tests' smoke path. If Filing quietly depends on a registry table, this fails.

---

## 10. CI runtime budget

### 10.1 Where the time goes today

Latest main run measured (run 51473111389): job 465 seconds. Containers 29, `go vet` 13, lint 54, build 2, **tests 242**, SonarQube scan 107, the rest about 18.

Inside the test step, packages run in parallel on a four-core runner. Package times: `internal/registration` **182.5**, `test/e2e` 70.7, `internal/store` 16.0, `internal/party` 10.4, others under 10. The sum is about 377 seconds inside a 242 second step. The step is therefore roughly compile time (about 55 seconds) plus the longest package. **`internal/registration` is the long pole**, and every other package runs in its shadow.

Last 14 successful main runs, job seconds and test-step seconds: 465/242, 436/237, 370/201, 352/161, 418/222, 399/223, 428/227, 427/217, 343/182, 491/290, 504/287, 433/222, 347/182, 476/273. **Range 5.7 to 8.4 minutes, median 7.1.** Similar code varies by about 80 seconds from run to run.

Local run of `test/e2e` alone (four cores, private PostgreSQL 18): passed in 32.8 seconds wall; 52 tests; test-seconds 115; median test 0.90 seconds. API journeys cost 0.64 to 1.3 seconds each, and 0.64 is the cost of an empty test (create a database, apply all migrations, start the server). Six browser tests cost 77 of the 115. The same package takes 70.7 seconds on CI, a factor of about 2.15, part slower hardware and part contention with the other packages.

### 10.2 Budgets

| Item | Budget | Basis |
|---|---|---|
| One API journey | 2.0 seconds of test time locally at four cores; about 4.3 on CI | Existing API journeys are 0.64 to 1.3; 2.0 leaves room for delivery waits |
| A journey that restarts or uses two apps | 3.0 seconds locally | Two set-ups |
| A bad-values table | 1.5 seconds locally per return type | One app, cases in sequence |
| The production-build race test | 1.0 second | |
| `test/e2e` package on CI | 120 seconds (today 70.7) | Must stay well under the long pole |
| `internal/filing` package on CI, each | 90 seconds | Half the long pole; if it grows past this, split by lifecycle into sub-packages, which is a design the code wants anyway |
| Browser runs added by Filing | None in the first release | Section 8.3 |

**First release estimate.** 22 journeys at about 1.2 seconds, plus tables, the race and the boundary test: about 32 test-seconds locally, about 9 seconds of wall time at the package's present parallelism, about 20 seconds on CI. So `test/e2e` goes from about 71 to about 90 seconds on CI. The new `internal/filing` package adds up to 90. Neither is longer than the long pole, so in principle the job does not grow. In practice the cores are shared and the database is shared, so some of that work slows the long pole. **I estimate 40 to 70 seconds added to the job**: a quarter to a half of the added package seconds. That is an estimate from the contention factor above, not a measurement, and the first Filing PRs should replace it with real numbers.

That puts the median near 7.8 to 8.3 minutes and the worst runs near 9.0 to 9.6 minutes. The limit is 10. The first release fits; it does not fit comfortably.

**Whole catalogue estimate.** 46 journeys add about 60 test-seconds locally, about 35 to 40 seconds to `test/e2e` on CI, taking it to roughly 110 seconds. The package budget of 120 is reached at about the end of stage 6.

### 10.3 Trip wires

Every Filing PR that adds tests records three numbers from its CI run in the PR description: job total, test step, and the longest package.

- **Amber:** the median of the last ten main runs is 8:00 or more, or any main run is 9:00 or more. The next PR must be a time recovery from the list below. No new journeys merge ahead of it.
- **Red:** any main run is 9:30 or more, or a job times out. The same, and the captain is told.

### 10.4 When the budget forces a change, and the honest options

Three things will force it: `test/e2e` reaching 120 seconds on CI; a Filing package approaching the long pole; and Filing's migrations making every end-to-end test slower, because each one applies every migration from scratch (145 files today, growing).

In order of preference:

1. **Clone end-to-end test databases from the migrated template.** Package tests already do (`internal/store/storetest`: `TemplateName`, `ensureTemplate`, guarded by an advisory lock). The end-to-end harness passes an empty template and applies everything per test. This removes a fixed cost from every one of 52 tests today and 98 later, and stops that cost growing with each Filing migration. It needs the role and grant care of X2. **Take this first, before Filing's migrations land.** Saving not measured; the 0.64 second empty test is the upper bound per test.
2. **Stop proving the same spine twice.** Once a journey is P, its package twin can shrink to the side steps it alone covers. Assurance is unchanged, because the method already grades on the highest layer that walks the spine.
3. **Shorten the long pole.** `internal/registration` is 155 to 213 seconds and sets the job time. A second saved there is a second off the job; a second saved anywhere else is not. Profile its slowest tests; share fixtures where tests rebuild the same taxpayer; split the package along its existing areas so the areas run side by side. This is the only option that buys minutes rather than seconds.
4. **Check that the caches work.** Lint is 54 seconds and compile about 55. If either is running cold on every job, fixing the cache is free time with the same checks.
5. **A larger runner.** Eight cores would roughly halve the contention. It costs money, and it is a captain decision.
6. **Raise the limit.** Also the captain's. It should be asked for plainly with the numbers, not approached by stealth.

**Never:** splitting the suite across jobs or runners; a short mode; moving journeys to a nightly run; retrying a failed job until it passes; removing a check; lowering a coverage gate. A scale rehearsal against the PRD's performance figures is already a separate later exercise by decision Q10 and is not a journey.

---

## 11. Journey to requirement to proof level, and the projection

### 11.1 Requirement matrix

"First release" is the level each requirement has once stages 1 to 3 land as planned. "In full" is the level once its last journey lands. A dash means not yet proved at any level by design.

| FIL | Requirement, short | Journeys | First release | In full |
|---|---|---|---|---|
| 001 | Obligation derivation | J1, J10a to J10e, J15, J26 | P | P |
| 002 | Weekend and holiday shift | J1, J22 | P | P |
| 003 | What is due | J1, J21 | P for one tax type | P (stage 4) |
| 004 | Single extensions | J8, J23 | P; the override at stage 5 | P |
| 005 | Nil returns; streak signal | J4, J34 | P for nil; streak not yet | P (stage 6) |
| 006 | Versioned return definitions | J2, J17 | P | P |
| 007 | Channels | J2, J24, J27 | P for the API channel | P (stage 4) |
| 008 | Agent bulk filing | J9 | Not yet | P (stage 4) |
| 009 | Paper channel and e-filing gate | J14, J38 | Not yet | P (stage 7) |
| 010 | Tiered validation | J2, J16; post-filing tier in J25 | P for blocking and warning | P (stage 4) |
| 011 | Legal time of filing and receipt | J2, J3, J18 | P | P |
| 012 | Non-resident VAT | J48 | Parked | Parked |
| 013 | Pre-filled returns | J43 | Parked | Parked |
| 014 | Auto-assessment | J44 | Parked | Parked |
| 015 | E-invoice feed | J45 | Parked | Parked |
| 016 | Payday payroll | J46 | Parked | Parked |
| 017 | Overdue detection and reminders | J5, J10d | P | P |
| 018 | Escalation to deemed and enforcement | J13 | Not yet | P (stage 6) |
| 019 | Lateness facts | J3, J5, J8, J10d | P | P |
| 020 | Immutable amendments | J6, J29 | P | P |
| 021 | Duplicate guard | J7, J10b | P | P |
| 022 | Refund hold flag | J33 | Not yet | P (stage 5); scoring parked |
| 023 | Mismatch views | J47 | Parked | Parked |
| 024 | Performance report | J37 | Not yet | P (stage 6) |
| 025 | Sandboxed modules | J50 | Parked (Q2) | Parked |
| 026 | Pre-populated issuance | J42 | Not yet | P (stage 7) |
| 027 | Year end change | J10e | P, if annual obligations are in the first release | P |
| 028 | Ad hoc duty returns | J49 | Parked | Parked |
| 029 | Counter intake and attachments | J38, J26 | Not yet | P (stage 7) |
| 030 | Capture mode routing | J14, J38 | Not yet | P (stage 7) |
| 031 | Batch assembly and custody | J14, J39 | Not yet | P (stage 7) |
| 032 | Allocation and exclusion | J40 | Not yet | P (stage 7) |
| 033 | Double-blind capture | J14 | Not yet | P (stage 7) |
| 034 | Discrepancy resolution | J14 | Not yet | P (stage 7) |
| 035 | Split and missing documents | J39 | Not yet | P (stage 7) |
| 036 | Rejection and correction | J28 | Not yet | P (stage 5) |
| 037 | Arithmetic auto-correction | J30 | Not yet; a mismatch is a blocking error until then | P (stage 5) |
| 038 | Version serialization | J6, J19 | P | P |
| 039 | Payroll schedule | J25 | Not yet | P (stage 4) |
| 040 | Posting after acknowledgement | J2, J4, J11 | P | P |
| 041 | Superseding reversals | J6, J19, J13 | P for versions; deemed at stage 6 | P |
| 042 | Cancellation and restoration | J12 | Not yet | P (stage 5) |
| 043 | Revision with delta approval | J29 | Not yet | P (stage 5) |
| 044 | Group extensions | J32 | Not yet | P (stage 5) |
| 045 | Controlled cancellation | J12 | Not yet | P (stage 5) |
| 046 | Re-attribution | J31 | Not yet | P (stage 5), one taxpayer only |
| 047 | Pre-capture correction | J41 | Not yet | P (stage 7) |
| 048 | Deemed assessment | J13, J35 | Not yet | P (stage 6) |
| 049 | Enforcement handoff and relief hold | J13, J36 | Not yet | P (stage 6) |
| 050 | Verifiable receipts and notices | J2, J18; each notice family in the journey that issues it | P for receipts and assessment notices | P as families arrive |

Coverage in the first release: 18 requirements are proved, 12 of them completely (001, 002, 006, 011, 017, 019, 020, 021, 027, 038, 040, and 010 for its first two tiers) and 6 in the part the first release builds (003, 004, 005, 007, 041, 050). In full: 42 of 50, with 8 parked by the review (012, 013, 014, 015, 016, 023, 025, 028).

### 11.2 Journey matrix for the first release

| Journey | Risk | Weight | FIL | Target |
|---|---|---|---|---|
| J1 | High | 3 | 001, 002, 003 | P |
| J2 | High | 3 | 006, 007, 010, 011, 040, 050 | P |
| J3 | High | 3 | 011, 019 | P |
| J4 | Medium | 2 | 005 | P |
| J5 | High | 3 | 017, 019 | P |
| J6 | High | 3 | 020, 021, 041 | P |
| J7 | High | 3 | 021 | P |
| J8 | Medium | 2 | 004 | P |
| J10a | Medium | 2 | 001, 003 | P |
| J10b | High | 3 | 001, 021 | P |
| J10c | Medium | 2 | 001 | P |
| J10d | Medium | 2 | 001, 017, 019 | P |
| J10e | Medium | 2 | 027 | P |
| J11 | High | 3 | 040 | P |
| J15 | High | 3 | 001 | P |
| J16 | Medium | 2 | 010 | P |
| J17 | Medium | 2 | 006 | P |
| J18 | Medium | 2 | 011, 050 | P |
| J19 | High | 3 | 038, 041 | P |
| J20 | High | 3 | reverse contract | P |
| J22 | Medium | 2 | 002 | P |
| J24 | Low | 1 | 007 | P |

Eleven high, ten medium, one low. Total weight 54.

### 11.3 Projected confidence for the first release

| Case | Plain | Risk-weighted | Against 90% |
|---|---|---|---|
| **As planned: all 22 at P** | **95.0%** | **95.0%** | Clear |
| Three medium journeys land at K | 93.6% | 93.9% | Clear |
| Ten journeys land at K | 90.5% | depends on which | Just clear |
| One high-risk journey missing (for example J3, if pack time zones slip) | 92.3% | 91.7% | Clear, with a legal date unproved |
| J10e missing (annual obligations deferred) | 92.3% | 92.8% | Clear |
| J3 and J10e both missing | 89.5% | 89.4% | **Below** |

What each slip costs: a journey one level down costs 0.45 of a point plain; a missing journey costs 2.7. On the weighted figure a missing high-risk journey costs 3.3.

**The product as a whole** after the first release, registry and Filing together (79 journeys): 92.7% plain if Filing lands as planned, 92.3% if three land at K.

**How honest is 95%?** It says every first-release journey is walked once, in order, over real HTTP on the production build. It does not say every side step is. The side steps proved one layer down are named in each journey ("One layer down"), and the largest is J15's mid-stream gap. The figure also says nothing about load, which Q10 defers. And it holds only if the simulated Accounting receiver stays behind the real contract; if a journey ever asserts "posted" without an acknowledgement event, that journey is K at best.

---

## 12. Evidence

**Repository state.** `git rev-parse HEAD` gave `246a7282eda90a134ba85be5b0aea8d3b56122ac`, clean. `git log --oneline 246a728..origin/main` gave four commits (PR 300 and PR 301, both adding production-build registry journeys); `git diff --stat` over `test/e2e`, `internal/wiring` and `.github` showed two journey files and three lines in `wiring.go`. No harness change. PR https://github.com/mtjikuzu/civiclevy/pull/302 is open.

**CI.** `.github/workflows/ci.yml:19` sets `timeout-minutes: 10`; line 87 runs `go test -count=1 -coverprofile=coverage.out -covermode=atomic ./...`. Step and package times were read from `gh run view <id> --log` for run 51473111389 and from the job lists of the 14 runs quoted in section 10.1.

**Local timing.** `flock /tmp/civiclevy-fullsuite.lock env GOMAXPROCS=4 CIVICLEVY_TEST_DATABASE_URL=<private container> CIVICLEVY_REQUIRE_DB=1 go test -count=1 -json ./test/e2e/` exited 0: package pass in 32.819 seconds, 52 top-level tests, 33 subtests, none failed or skipped. Slowest: `TestRegistrationKeyboardResumeIncompleteBusinessInErrorOrder` 26.92, `TestJ43MandateSectionBrowserRun` 14.86, `TestE14rSupervisorSeesThreeOfSixtyFieldsWithAttachments` 9.91, `TestJ53PublicChecksAndLookupPageJourney` 9.47. The container (`cl-filing-test-plan-pg`) was mine and has been stopped.

**Calendar.** A short Python check printed the weekday of every date used: 2026-12-15 Tue; 2027-01-20 Wed; 2027-02-20 Sat; 2027-02-22 Mon; 2027-02-23 Tue; 2027-03-20 Sat; 2027-03-22 Mon; 2027-04-20 Tue; 2027-07-20 Tue; due minus 7 is 2027-01-13; plus 1 is 2027-01-21; plus 30 is 2027-02-19 (Fri); plus 45 is 2027-03-06; plus 60 is 2027-03-21; plus 91 is 2027-04-21.

**Arithmetic.** Registry: (41 x 95 + 15 x 85 + 65) / 57 = 91.84. Filing as planned: 95. Three medium at K: (19 x 95 + 3 x 85) / 22 = 93.64; weighted (54 x 95 - 60) / 54 = 93.89. One high missing: (21 x 95 + 35) / 22 = 92.27; weighted (54 x 95 - 180) / 54 = 91.67. Combined: (5235 + 2090) / 79 = 92.72.

**Code references used.**

| Fact | Where |
|---|---|
| Mutable clock; table count on `public` | `test/e2e/harness_test.go:175`, `:142` |
| Conflict and field assertion helpers; seed helpers | `test/e2e/journey_harness_test.go:160`, `:228`, `:283` |
| Field-validation table style | `test/e2e/field_validation_test.go:125` |
| Restart and reset tests | `test/e2e/r14b_test.go:184`, `:256` |
| Registry journeys reused for registry-side steps | `suspension_journey_test.go:767`, `deregistration_journey_test.go:302`, `reactivation_dormancy_journey_test.go:1067`, `mandates_journey_test.go:660` |
| Delivery routes; retry defaults; duplicate removal | `internal/delivery/handler.go:25-26`, `config.go:21-23`, `receiver.go:118` |
| Job claim | `internal/jobs/lease.go:38` |
| After-poll hooks only in the binary | `cmd/civiclevy/main.go:143-145` |
| Local adapters by environment directory | `internal/wiring/wiring.go:73-97` |
| Simulated Filing and its wiring | `internal/registration/filing.go`, `internal/wiring/delivery.go:69-70` |
| Final period and stub computed by the registry today | `internal/registration/deregistration_filing_model.go:129`, `year_end.go:18` |
| Year end refusal is a field issue | `internal/registration/year_end.go:63` |
| Pack facts | `internal/countrypack/packs/republic-of-example.json:45` (zone), `:592-595` (rate, due day), `:666` (holidays), `:827` (mandate actions) |
| Race test pattern | `internal/registration/e2a_test.go:109` |
| Duplicate-certificate regression | `internal/registration/credential_replacement_test.go:53`; `test/e2e/certificate_replacement_journey_test.go:178` |
| Route drift test | `api/openapi_drift_test.go:28` |

Nothing from the private analysis under `cl-opentax-harvest` appears in either file. The lessons used are the generic ones already stated in the review's section 8.

---

## 13. Decisions taken

Each is an open point I settled on the recommendation that best fits Q1 to Q10, so work is not held up. The roadmap may fix a different detail; then one constant in a journey changes.

| # | Point | Decision | Fits |
|---|---|---|---|
| 1 | What the first period of a mid-month registration is | The standard period that contains the effective date, keyed on the standard period start, carrying `liable_from` equal to the effective date. A final period is clipped the same way with `liable_to`. Keys never move | Q4; the registry clips the same way today |
| 2 | How far ahead obligations exist | Twelve months of periods from the current one, a pack value, extended by the daily work. Not "twelve rows at year rollover" | Review gap G22 |
| 3 | When an obligation opens | When its period has ended on the local date. Before that it is `scheduled` and a return cannot be started | Review lifecycle |
| 4 | A draft with a bad value | A draft may be incomplete but never malformed: a value of the wrong form is refused at save; a missing value is reported by validation | Field-named errors as the frontend standard |
| 5 | A wrong total before auto-correction exists | A blocking `total_mismatch`. Stage 5 relaxes it within a pack tolerance in whole minor units | Q2, review gaps G1 and G17 |
| 6 | Where the idempotency key is mandatory | Return submission and bulk submission only | Q1, review gap G5 |
| 7 | Whether a taxpayer's amendment needs an officer | No. It posts straight through unless a pack rule sends it to review. Officer revisions always need a second person | Review gap G20 |
| 8 | Which date judges lateness after an amendment | The earliest standing filing instant | Review section 4.4 |
| 9 | Reminders after missed days | A run that covers missed days sends at most one reminder per obligation, the latest step that applies, and records the others as skipped | The scheduler catches up at start-up today; a burst of stale messages helps nobody |
| 10 | A restored period that was filed while clipped | The accepted return stands; covering the rest of the period is an amendment | Q4; one return per obligation |
| 11 | The year end example in the PRD | Refused by the registry, never split by Filing; Filing derives the stub for an accepted change | Q5 |
| 12 | The zero case | Filing sends a zero handoff so Accounting holds the fact; the contract requires Accounting to acknowledge it; no payment request for zero | Q6, Q7, review gap G24 |
| 13 | How the simulated neighbours are controlled | Fixture files for shipped local adapters, not routes and not a test seam | Q6; the registry's existing adapters |

Also decided for the tests themselves: test names carry the prefix `TestFilingJNN`; one app per bad-values table; no browser runs for Filing in the first release; unknown real-country names from the PRD are replaced by the fictional pack's names throughout (Q9).

No question is left for the captain.

---

## 14. Recommendations

**Test infrastructure work, in the order it should land.** Each is one small PR and belongs in the roadmap's stage 0 or beside the slice named.

| # | Work | With |
|---|---|---|
| T1 | End-to-end harness clones its database from the migrated template; role creation safe under parallel tests; `tableCount` counts every module schema (X1, X2, X3) | Stage 0, straight after PR 302 merges |
| T2 | After-poll hook list moved into `wiring`; harness and binary share it; stepped delivery mode (H5, H6) | Stage 0 |
| T3 | Boundary tests: role, schema, foreign keys, imports (section 9) | Slice 0.2 |
| T4 | Simulated Filing's assertions move with it (X4) | Slice 0.5 |
| T5 | Filing clock helper, snapshot helper, restart helper (H4, H8, H10) | Slice 1.1 |
| T6 | Simulated Accounting receiver with its fixture directory and its own duplicate tests (H1) | Slice 1.6, before J2 can reach P |
| T7 | Bad-values table for VAT and the test that ties it to the pack's field list | Slice 1.3 |
| T8 | Production-build race test and the "every path, either order, repeated" tables | Slice 1.4 onward |
| T9 | Simulated enforcement receiver and relief source (H2, H3) | Stage 6 |

**For the roadmap.**

1. Make pack time zones a prerequisite of slice 1.4. Without them J3 cannot be proved and the legal date of filing ships on trust.
2. Decide in the roadmap whether annual obligations are derived in the first release. If not, move J10e to stage 4 openly and accept 92.3%.
3. Put "the journey is at its target level" in every item's done criteria, and name the journey by the IDs in `filing-journeys.md`.
4. Publish each new conflict reason and field reason in `api/guide.md` in the same PR that first returns it; the tests check the list.
5. Record three CI numbers in every Filing PR and act on the trip wires in section 10.3.

**For the captain, for information only.** The CI limit is closer than the headline number suggests: the worst recent run was 8.4 minutes before any Filing test exists. The plan keeps within it and says what it would do if it could not. A larger runner or a higher limit would each be a decision for you, and neither is needed yet.

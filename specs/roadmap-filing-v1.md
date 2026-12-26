# Roadmap: Filing and Returns PRD v1.2 onto the build

The product reference is the [Filing and Returns PRD v1.2](prd/filing-prd-v1.2.pdf) with its [adoption note](prd/filing-prd-v1.2.md), adopted by F0a; it defines FIL-001 to FIL-050.
The build contract is [ARCHITECTURE.md](../ARCHITECTURE.md), [ADR 0001 to 0005](../docs/adr/README.md) and the Filing model recorded by F0b as ADR 0006.
This file maps one onto the other and defines the Filing backlog (F0 to F7). It sits beside [the registry roadmap](roadmap-v1.2.md) and uses the same item shape.

Item ids start with F so they never clash with the registry's R and E items.
The testing and journeys plan is [filing-test-plan.md](filing-test-plan.md) with [filing-journeys.md](filing-journeys.md). It owns the steps, fixtures and target levels for J1 to J15 from the PRD review, J10 split into J10a to J10e, and J16 to J42 for the workflows the review did not number. Section 9 maps the roadmap's earlier JR requests to the testing plan's journey ids; the Proves lines name the testing plan's ids.

## Precedence

1. ARCHITECTURE.md, the ADRs and the registry's API conventions win on how things are built. The PRD wins on what Filing must do.
2. Each F item names the FIL ids it implements. Every Given, When, Then case under an item becomes at least one automated test.
3. Where the PRD names a mechanism the build does not use (two-decimal money columns, CEL arithmetic, WASM, YAML packs, `/v1` paths, action verbs in paths, synchronous calls to other modules, in-place status rewrites), implement the behaviour on the design below and record the difference in the item's pull request.
4. The transition tables in section 3 are the only moves that exist. A state or move that an item needs and section 3 lacks is added to section 3 in the same pull request.

## Decisions

### Settled by the captain

| # | Question | Decision |
| --- | --- | --- |
| Q1 | PRD against registry decisions | The registry's ADRs, roadmap decisions and API conventions win on how. The PRD wins on what. |
| Q2 | Rule engine | Typed pack tables plus a small set of Go formula kinds. CEL for yes or no guards only. No WASM. |
| Q3 | Boundary groundwork | Filing starts in its own schema and role from its first migration. The simulated Filing moves out of the registry package first. |
| Q4 | Who works out periods | Filing derives them from registry facts, one event kind at a time, comparing the old and new answers before switching. |
| Q5 | Year-end change above the cap | Keep the registry's refusal (`year_end_period_too_long`). A pack policy that splits instead comes later. |
| Q6 | No ledger yet | A simulated Accounting receiver behind the real contract. "Posted" comes from its acknowledgement. |
| Q7 | Late-filing penalties | Filing supplies lateness facts only. One penalty owner calculates amounts later. |
| Q8 | First usable release | Epics F1 to F3: monthly VAT through the API from obligation to posted liability, then amendments, extensions and registry lifecycle effects. Paper comes after the digital officer lifecycle. |
| Q9 | PRD in the repository | Under `specs/prd/` with the country comparison labelled illustrative and fictional names in examples. |
| Q10 | Performance figures | A later rehearsal target under ADR 0005. Each slice is measured as it lands. |

### Taken in this roadmap

Each is a recommendation followed without stopping. Any of them can be reopened without changing the item structure.

- **D1. Packages.** One module rooted at `internal/filing`. Pure leaf packages hold arithmetic with no I/O: `internal/filing/calendar` (periods and due dates), `internal/filing/formula` (typed formulas and validations), `internal/filing/canon` (canonical content and digest). `internal/filing` holds obligations, returns, assessment, handoff, requests and non-filer work. `internal/filing/paper` holds counter, batch and capture work and may import `internal/filing`, never the reverse. Simulated neighbours live under `internal/simulated/` and are wired only by `internal/wiring`.
- **D2. Schema and role.** Schema `filing`, a runtime role `civiclevy_filing_runtime`, its own embedded migration set and version table. No foreign key leaves the schema. The mechanism is the one the registry's schema pull request (#302, open) uses: an owner role owns the objects, the service pool switches to a runtime role with a fixed `search_path`, and `PUBLIC` has nothing. The proof is behavioural: the Filing role cannot read a registry table and the registry role cannot read a Filing table.
- **D3. Shared core tables move to a `core` schema.** Audit and history (already hash chained, migration `00161`), idempotency records, job runs and the pack archive (`pack_archive`, migration `00186`) are shared mechanisms under ADR 0003. Pull request #302 places them in `registry` and classifies no table as cross-module. F0d moves them to a `core` schema that both runtime roles may use with the same append-only limits. Filing builds no audit mechanism of its own, and never gets a grant on `registry`.
- **D4. Filing owns its outbox and event catalogue.** Source `urn:civiclevy:filing`, table `filing.outbox`, catalogue `api/asyncapi-filing.yaml`. The registry's dispatcher is first made to read a named outbox source, then Filing's is added as a second source. One delivery mechanism, two owners of data.
- **D5. Filing owns its HTTP contract document.** `api/openapi-filing.yaml` and `api/guide-filing.md`, held to the same drift tests as the registry's. The problem and error schemas are copied and a test proves the copies are identical. This also keeps parallel lanes from colliding in one 14,500 line file.
- **D6. Return definitions are separate pack files.** Each version of each form is one JSON file inside the pack edition and inside its checksum. Forms are long. One file per form version keeps reviews readable and lanes apart.
- **D7. Obligation state follows the clock through one function.** The stored state changes only through the transition table. Moves caused by time (opening, becoming overdue, escalating) are computed by one pure function. Reads apply pending time moves in memory and never write. Commands persist them first, then act. The daily job persists them for everyone and publishes the events.
- **D8. A draft is not a version.** A draft is a mutable row with a revision. A version is created at submission, is immutable, and starts at `submitted`.
- **D9. Which version stands is a pointer.** The return holds the number of the standing version. The pointer moves in the same transaction that writes the handoff to Accounting. `posted` is Accounting's acknowledgement. No old row is ever rewritten to "reversed" or back to "posted".
- **D10. A reversal and its replacement travel together.** One handoff message carries an ordered list of entries (reverse the old, post the new), so the receiver never sees a moment with no liability or two.
- **D11. A definition version is chosen by the period start.** Versions of one form cover dates without gaps or overlaps (the pack's dated table rule).
- **D12. Money on the wire is a decimal string at the pack scale.** It is stored as integer minor units. Excess precision is refused. Rates keep their own precision.
- **D13. The digest covers a canonical form.** RFC 8785 for the value space Filing uses (strings, booleans, integers, no floating point), written with the standard library and checked against the RFC's own vectors.
- **D14. Time zone.** Filing reads the statutory local day through one shared pack helper and is correct for any zone from its first item. The reference pack stays on UTC. Converting the registry's 55 UTC day computations and lifting the pack's UTC-only check are F0p and F0q. They do not block the first release. They do block a real non-UTC country pack.
- **D15. Taxpayer amendments post straight through** unless a pack rule sends them to review. Officer revisions always need a second person.
- **D16. A 403 carries a reason.** `separation_of_duties`, `mandate_scope_missing`, `office_scope` or `role_missing`, in the same `errors` shape as 409 and 422. 403 means this person may not act. 409 means the state does not allow it.
- **D17. The idempotency key is mandatory only where a retry could create a second money-bearing fact:** submission, nil return, bulk batch and counter receipt. Elsewhere it stays optional as in the registry.
- **D18. Suspension keeps whole periods.** A period is due if the registration was active on any day in it. Activation and cessation clip the first and final period, as the registry already does. Suspension and resumption create no short periods.
- **D19. Compulsory back periods get a grace due date.** The later of the statutory due date and the day Filing learned of the registration plus a pack number of days.
- **D20. One mandate action, `file_return`, scoped by the mandate's tax types.** `file_vat_return` stays as an alias for VAT. Mandates already carry tax types.
- **D21. Re-attribution stays inside one taxpayer.** A filing under the wrong taxpayer is cancelled and captured again under the right one.
- **D22. A deemed assessment is a request that, once approved, produces a version of kind `deemed`.** The duty to file remains. An actual return replaces it.
- **D23. Lateness facts include the count of late filings in a pack lookback,** so the penalty owner can decide first-time relief without asking Filing.
- **D24. No payment order document yet.** It needs a Payments contract. The assessment notice states the amount due.
- **D25. Risk.** Filing applies two pack thresholds (refund above a limit, a run of nil returns) and publishes facts. Scoring belongs to the risk module.
- **D26. Roles.** Requests use the existing maker, checker, supervisor and commissioner roles through pack approval chains. Six roles are added, for paper and enforcement only.
- **D27. Notices** are rendered by the shared notice receiver from Filing events. Numbers come from a sequence.
- **D28. Receipt signing** uses the shared signer. Moving key custody out of the pack is a platform follow-up for registry certificates and filing receipts together.
- **D29. Group extension.** One decision. Ineligible members are listed with reasons. Eligible members move together in one transaction, up to a pack cap.
- **D30. Batch allocation** is least loaded with a tie-break on officer id. Exclusions are rows.
- **D31. Upload formats.** JSON and CSV now. XLSX, XML and iXBRL are parked: each needs a dependency and a format decision.
- **D32. Real or simulated Filing is a wiring option.** Simulated stays the default until F3n. The simulation remains afterwards as a test double for registry unit tests.
- **D33. Shadow comparison.** For each instruction kind Filing records what the registry's instruction says and what Filing derived from facts. Authority switches kind by kind once they agree.
- **D34. A refusal by Accounting stops the line for that return.** Later versions wait. The roadmap gives retry only. An abandon path is added when a real Accounting names refusals a retry cannot fix.
- **D35. A zero amount is still handed over.** Accounting decides whether a nil return needs a journal.
- **D36. Changes to the review's stages.** F0 is larger because the simulated Filing is more entangled with the registry than the review found (section 1.2). F2 gains the calendar change item. F3 gains exemptions, dormancy, office and segment changes and the clearance gates. F6 gains the relief contract. One thing moved: rejection review went from stage 5 to the paper epic (F7l), because a digital return that fails a blocking rule is refused before acceptance, so the path has no entry until an officer keys content. Auto-correction stays in F5, because a tolerance rule lets a digital return through.

## 1. Module shape

### 1.1 The boundary test

Filing could be moved to its own process and database by changing only `internal/wiring`. Eight rules keep that true: no imports either way, no shared tables, registry facts arrive as events into a local view, Filing derives periods, Filing publishes its own events, the registry's questions are answered through ports, synchronous calls go only to published queries and never on the submission path, and every contract is tested.

### 1.2 What exists today and has to move

The simulated Filing was built inside the registry package. Eight tables carry its data. They are not all the same kind of thing.

| Table (migration) | Who writes it | What it really is | Plan |
| --- | --- | --- | --- |
| `filing_instruction` (`00036`) | Registry, in the suspension transaction | Registry's record of a pause it sent. Foreign keys to `suspension_case`, `type_registration`, `taxpayer` | Stays with the registry |
| `deregistration_filing_instruction` (`00039`) | Registry, in the clearance transaction | Registry's record of a truncate or restore it sent. The registry reads the payload back to build a restore | Stays with the registry |
| `filing_frequency_instruction` (`00072`) | Registry, at frequency approval | The registry's own frequency history. `closureFrequency` and `projectFrequencyAt` read it | Stays with the registry |
| `filing_signal` (`00067`) | Registry, on exemption changes | The registry's record of an exemption signal | Stays with the registry |
| `year_end_filing_instruction` (`00042`) | Simulated Filing consumer | Filing's receipt of a year-end change. Foreign key to the registry outbox | Moves with the simulation (F0m), key dropped |
| `filing_registration_start` (`00057`) | Simulated Filing consumer | Filing's receipt of a start. Foreign key to the registry outbox | Moves with the simulation (F0m), key dropped |
| `filing_back_period` (`00069`) | Simulated Filing consumer | Filing's derived back periods | Moves with the simulation (F0m) |
| `filing_schedule_projection` (`00048`) | Simulated Filing consumer | Filing's projection of resumed periods. The registry reads it in `applyFrequency` (`frequency_store.go:81`) | Moves (F0m). The registry's read becomes a port (F0n) |

The four simulated tables are dropped by F3n when real Filing becomes the default.

### 1.3 Ports between the modules

| Direction | Port | Today | With real Filing |
| --- | --- | --- | --- |
| Registry asks Filing | `OutstandingReturns`, `PrepareReturns` (`internal/registration/filing.go:38`) | In-memory simulation | F2o, F2p |
| Registry asks Filing | `UnpostedReturns` (`suspension_adapters.go:75`) | In-memory simulation | F2o |
| Registry asks Filing | `DraftReturns` (`transfer_clearance.go:14`) | In-memory simulation | F2o |
| Registry asks Filing | Latest opened period for a registration | Direct table read | F0n, then F3f |
| Filing asks registry | Registration snapshot v1 (`GET /api/v1/registrations/{registration_reference}/snapshot`) | Published query | F1b, F1c |
| Filing asks registry | Known TINs in bulk | Does not exist | F4l |

Adapters live in `internal/wiring`. They translate between the two modules' own types. Neither module imports the other.
## 2. Data model

Everything below is in schema `filing`. Identifiers from the registry (TIN, taxpayer reference, registration reference, FIN, branch reference, office, segment, principal id) are stored as plain text values. See `docs/registry-identifiers.md`. Each table is created by the item named in the last column.

### 2.1 Tables

| Cluster | Table | Key columns and constraints | Item |
| --- | --- | --- | --- |
| Inbound | `inbox_event` | `source`, `event_id` (primary key together), `type`, `subject`, `applied_at`. Written in the transaction that applies the event | F1a |
| Inbound | `registration_view` | `registration_reference` (key), `taxpayer_reference`, `tin`, `tax_type`, `branch_reference`, `fin`, `office`, `segment`, `owner_principal`, `parent_state`, `state`, `effective_start`, `effective_end`, `frequency`, `fiscal_year_end`, `dormant`, `exempt`, `details_version`, `source_revision`, `snapshot_cutoff`, `view_state` (`bootstrapping`, `ready`, `stale`), `revision` | F1b |
| Inbound | `registration_view_fact` | Append-only dated facts used for derivation and replay: `registration_reference`, `kind` (`state`, `frequency`, `year_end`, `exemption`, `cessation_case`, `assignment`), `effective_from`, `effective_until`, `value`, `recorded_at`, `source_event`, `supersedes` | F1b |
| Inbound | `mandate_view`, `mandate_view_scope` | `mandate_reference` (key), representative and client taxpayer references, `representative_principal`, `valid_from`, `valid_until`, `state`. Scope rows: `action`, `tax_type` | F4b |
| Inbound | `relief_hold_view`, `source_checkpoint` | Hold reference, `registration_reference`, `placed_at`, `lifted_at`. Checkpoint: `source`, `last_event_time`, used to judge freshness | F6c |
| Inbound | `derivation_comparison`, `derivation_authority` | Instruction kind and reference, instruction periods, derived periods, `result` (`agree`, `differ`). Authority: one row per kind, `instruction` or `fact` | F3a, F3m |
| Obligations | `obligation` | `reference` (key), `registration_reference`, `return_type`, `period_start`, `period_end` (exclusive), `opens_on`, `statutory_due_date`, `effective_due_date`, `extended_due_date`, `state`, `cancel_reason`, `final_period`, `original_period_end`, `filed_return`, `first_filed_on`, `escalated_on`, `review_flag`, `revision`. Unique on (`registration_reference`, `return_type`, `period_start`) | F1d |
| Obligations | `obligation_history` | Append-only: `obligation`, `sequence`, `from_state`, `to_state`, `cause`, `source_event`, `actor`, `recorded_at` | F1d |
| Obligations | `obligation_extension` | Append-only: `obligation`, `request`, `previous_due_date`, `new_due_date` | F2g |
| Obligations | `obligation_reminder` | `obligation`, `offset_days`, `sent_on`. Unique on (`obligation`, `offset_days`) | F2c |
| Returns | `tax_return` | `reference` (key), `obligation` (unique), `registration_reference`, `return_type`, `standing_version`, `latest_version_no`, `review_flag`, `linked_return`, `revision` | F1i |
| Returns | `return_draft` | `return` (key), `based_on_version`, `definition_version`, `content`, `reason`, `revision`, `updated_by` | F1i |
| Returns | `return_version` | (`return`, `version_no`) key, `kind` (`original`, `taxpayer_amendment`, `officer_revision`, `auto_correction`, `deemed`, `copy`), `prior_version`, `state`, `channel`, `definition_code`, `definition_version`, `content`, `content_digest`, `nil`, `reason`, `acknowledged_warnings`, `submitted_by`, `on_behalf_of`, `filed_at` (UTC instant), `filed_on` (statutory local day), `revision`. A trigger rejects any change except to `state` and `revision` | F1l |
| Returns | `return_version_history` | Append-only state changes | F1l |
| Returns | `return_standing` | Append-only: `return`, `sequence`, `version_no` (null when nothing stands), `cause` (`first`, `supersede`, `cancel`, `restore`), `handoff` | F1s |
| Returns | `return_schedule_row` | (`return`, `version_no`, `schedule_code`, `row_no`) key, `row_key`, `content` | F4i |
| Returns | `return_attachment` | `return`, `version_no`, `checklist_code`, `evidence_reference`, `digest`, `recorded_by` | F7c |
| Returns | `filing_receipt` | `reference` (from a sequence), `return`, `version_no`, `kind` (`electronic`, `fact_of_filing`), `serial`, `digest`, `issued_at`, `credential_reference`, `print_count`, `revoked_at` | F1o |
| Returns | `submission_batch`, `submission_batch_item` | Batch reference, submitter, state, counts. Item: position, client TIN, return type, period, outcome, reason, resulting return | F4d |
| Returns | `schedule_upload`, `schedule_upload_row` | Upload reference, return, schedule code, state, counts. Staged rows with row number and issues | F4j |
| Reviews | `review_clearance` | Append-only: `subject_kind` (`obligation`, `return`), `subject_reference`, `flag`, `reason`, `linked_return`, `actor`, `recorded_at` | F5b |
| Assessment | `assessment` | (`return`, `version_no`) key, `outcome` (`passed`, `corrected`, `failed`), `definition_code`, `definition_version`, `pack_edition`, `pack_checksum`, `engine_version`, `rule_rows`, `inputs_digest`, `computed`, `declared_tax_due`, `assessed_tax_due`, `currency`, `due_date`, `filed_on`, `days_late`, `lateness`, `refund_flag`. Immutable | F1p |
| Assessment | `assessment_issue` | Failed rules for a failed assessment: `rule`, `pointer`, `reason` | F7l |
| Assessment | `correction_item` | `return`, `version_no`, `pointer`, `schedule_ref`, `original`, `corrected`, `difference` | F5g |
| Assessment | `post_filing_finding` | `return`, `version_no`, `rule`, `reason`, `visibility` (`taxpayer`, `officer`), `detail` | F4k |
| Handoff | `liability_handoff` | `reference` (key), `return`, `registration_reference`, `cause` (`first_posting`, `supersede`, `cancel`, `restore`, `deemed_replacement`), `state`, `refusal_reason`, `attempts`, `journal_reference`, `revision` | F1s |
| Handoff | `liability_handoff_entry` | Append-only: `handoff`, `sequence`, `kind` (`post`, `reverse`), `business_reference` (unique), `version_no`, `amount`, `currency`, `reverses` | F1s |
| Requests | `request` | `reference` (key), `kind`, `subject_kind`, `subject_reference`, `subject_revision`, `state`, `proposed_by`, `office`, `payload`, `schedule` (pinned approval chain), `reason`, `revision`. Partial unique index: one open request per kind and subject | F2f |
| Requests | `request_vote`, `request_contributor`, `request_history` | Vote: `request`, `level`, `voter`, `decision`, `reason`. Unique on (`request`, `voter`). A trigger rejects a voter who proposed or contributed | F2g |
| Requests | `group_extension_member` | `request`, `tin`, `obligation`, `eligibility`, `reason`, `previous_due_date`, `new_due_date` | F5k |
| Non-filers | `non_filer_case_request`, `non_filer_case_request_obligation` | `reference`, `registration_reference`, `scope_key`, `collection_actions_blocked`, `requested_on`. Unique on (`registration_reference`, `scope_key`) | F6d |
| Non-filers | `relief_check_skip` | Run window, `obligation`, `reason` | F6d |
| Non-filers | `deemed_assessment` | `request` (key), `obligation`, `basis` (`prior_period`, `manual_estimate`), `baseline_return`, `baseline_version`, `content`, `resulting_version` | F6e |
| Paper | `paper_document` | `reference`, `receipt`, `registration_reference`, `return_type`, `obligation`, `stamp_date`, `office`, `capture_mode`, `state`, `batch`, `barcode_token`, `received_by`, `resulting_return`, `resulting_version`, `revision` | F7b |
| Paper | `paper_batch`, `paper_batch_exclusion` | `reference`, `office`, `return_type`, `state`, `system_count`, `sent_count`, `received_count`, `allocated_to`, `revision`. Exclusion rows: `batch`, `officer`, `reason` | F7f, F7i |
| Paper | `capture_attempt` | (`document`, `pass_no`) key, `officer`, `content`, `completed_at`. A trigger rejects the same officer on both passes | F7j |
| Paper | `capture_discrepancy` | `document`, `pointer`, `pass1_value`, `pass2_value`, `resolved_value`, `resolved_by` | F7k |
| Paper | `prepopulated_return`, `print_event` | `reference`, `obligation`, `state` (`created`, `issued`, `filed`), `barcode_token`, `print_count`. Print rows: subject, `printed_by`, `printed_at` | F7o, F7d |
| Reporting | `performance_snapshot`, `performance_snapshot_row` | `cutoff`, `built_at`, `complete`. Rows: period, tax type, segment, measure, numerator, denominator | F6i |
| Events | `outbox`, `event_delivery`, `event_delivery_attempt`, `event_dead_letter` | Same shape as the registry's, owned by Filing | F0g |

### 2.2 Invariants

1. No foreign key leaves the schema, and none enters it.
2. One obligation per registration, return type and period start.
3. One return per obligation. Version numbers run from 1 with no gaps.
4. A version's content, digest, kind and filing instant never change. Only its state and revision move.
5. At most one version of a return is in flight (not yet `posted`, `rejected`, `withdrawn` or `replaced`, and not waiting behind another). A partial unique index enforces it.
6. The standing pointer equals the last `return_standing` row and changes only in a transaction that also writes a handoff.
7. Every handoff entry has a unique business reference. A reverse entry names an earlier post entry of the same return, and a post entry is reversed at most once.
8. The person who decides a request is never its proposer or a contributor. The database enforces it.
9. One open request per kind and subject.
10. The two capture passes of a document are by different officers, and the person who resolves their differences is neither. The database enforces it.
11. Money is integer minor units in the pack currency. No table has a numeric or floating point money column.
12. History, standing, handoff entries, assessments, votes, capture attempts and receipts are append-only. A trigger rejects update and delete.
13. Every consumed event is recorded once in `inbox_event`, in the transaction that applies it.
14. Every row that records a decision pins the pack edition and checksum it was made under.

## 3. State machines

One transition table each. Every move goes through its table and writes its history row in the same transaction. Any other move is refused with `409 invalid_state`.

### 3.1 Obligation

"Clock state" means the state the pure function gives for today: `scheduled` before `opens_on`, `open` until the effective due date has passed, `overdue` after it, `escalated` once the escalation day is reached.

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `scheduled` | Derivation creates the period | Registration view is ready |
| `scheduled` | `open` | Clock reaches `opens_on` | |
| `open` | `overdue` | Statutory local day is after the effective due date | No accepted return |
| `overdue` | `escalated` | Clock reaches the escalation day for the tax type and segment | No accepted return |
| `overdue`, `escalated` | clock state | An approved extension or a calendar change moves the due date | The new date is used by the clock function |
| `open`, `overdue`, `escalated` | `filed` | A return version is accepted | The version is of a taxpayer kind, not `deemed` |
| `filed` | clock state | The last accepted version is rejected, withdrawn or cancelled and none remains | |
| `scheduled`, `open`, `overdue`, `escalated` | `cancelled` | A registry fact removes the period (suspension, cessation, frequency change, year-end change, exemption) | No accepted return. A filed period is never cancelled |
| `cancelled` | clock state | A registry fact restores the period (resumption, withdrawal or rejection of a deregistration, exemption ends, frequency reversion) | The cancellation was not made final by closure |
| `scheduled`, `open`, `overdue`, `escalated` | `waived` | A waiver is approved, or the pack waives nil duty for a dormant registration | |

"Extended" is not a state. It is a row in `obligation_extension` that moves the effective due date.

### 3.2 Return version: processing

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (draft) | `submitted` | Submission is accepted | Blocking validation passes. Warnings acknowledged. Obligation open or later, or the return is already filed and this is an amendment |
| `submitted` | `awaiting_prior` | An earlier version of the same return is in flight | |
| `awaiting_prior` | `submitted` | The earlier version reaches `posted`, `rejected`, `withdrawn` or `replaced` | Released in the same transaction |
| `submitted` | `awaiting_approval` | A pack rule sends it to review, or captured content fails a blocking rule | A request of kind `amendment_review` or `rejection_review` is opened with it |
| `awaiting_approval` | `submitted` | The request is approved, or corrected content is supplied after a send back | |
| `awaiting_approval` | `rejected` | A second person confirms rejection | |
| `submitted` | `assessed` | Assessment passes and its pins are stored | |
| `submitted` | `replaced` | Assessment corrects arithmetic and creates a version of kind `auto_correction` | |
| `assessed` | `handed_over` | The handoff is written to the outbox | The standing pointer moves in the same transaction |
| `handed_over` | `posted` | Accounting acknowledges the handoff | |
| `submitted`, `awaiting_prior`, `awaiting_approval` | `withdrawn` | The filer withdraws before assessment | The filer or a mandated agent |

`posted` is the end of processing. What happens afterwards is a pointer move, not a state change.

### 3.3 Return: which version stands

| Event | Handoff entries, in order | Pointer after |
| --- | --- | --- |
| First version of a return is assessed | post v1 | v1 |
| A new version is assessed while vN stands | reverse vN, post vN+1 | vN+1 |
| The standing version vN is cancelled and vM stood before it | reverse vN, post vM again under a new business reference | vM |
| The standing version is cancelled and nothing stood before it | reverse vN | none. The obligation returns to its clock state |
| An actual return is assessed while a deemed version stands | reverse the deemed version, post the actual one | the actual version |
| A version is rejected, withdrawn or replaced before handoff | none | unchanged |

### 3.4 Assessment

An assessment is an immutable record, not a machine. Its `outcome` is one of:

| Outcome | Meaning | What follows |
| --- | --- | --- |
| `passed` | Every computation and blocking rule holds | The version becomes `assessed` |
| `corrected` | Declared totals differ from computed totals within the pack tolerance | A version of kind `auto_correction` is created with correction items, and is assessed in turn |
| `failed` | A blocking rule fails on content that was captured by an officer or is under authority review | The version becomes `awaiting_approval` with a rejection review |

### 3.5 Liability handoff

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `requested` | A version is assessed and the handoff is written | Entries follow section 3.3 |
| `requested` | `acknowledged` | Accounting's acknowledgement names this handoff and its business references | The version becomes `posted`. Notices are released |
| `requested` | `refused` | Accounting refuses with a reason | Nothing is released. Later versions of the return wait |
| `refused` | `requested` | An officer retries after the cause is fixed | Same business references |

Delivery failures are retried by the dispatcher and do not change state.

### 3.6 Request

Used by extensions, group extensions, extension overrides, amendment reviews, rejection reviews, officer revisions, cancellations, re-attributions, waivers, deemed assessments, intake corrections and electronic filing waivers.

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `draft` | A deemed assessment is saved before it is sent | Deemed assessments only |
| (none), `draft` | `proposed` | The maker sends it | Approval chain pinned from the pack. Subject revision pinned |
| `proposed` | `proposed` | A vote that does not complete the chain | The voter holds the level's role, is in scope and is not a contributor |
| `proposed` | `approved` | The vote that completes the chain | The effect commits in the same transaction |
| `proposed` | `rejected` | Any level rejects with a reason | |
| `proposed` | `sent_back` | A level returns it with comments | |
| `sent_back` | `proposed` | The maker changes and resends it | Earlier votes no longer count |
| `draft`, `proposed`, `sent_back` | `withdrawn` | The maker withdraws it | |
| `draft`, `proposed`, `sent_back` | `auto_rejected` | The taxpayer files an actual return | Deemed assessments only |

### 3.7 Paper document

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `received` | Counter receipt is recorded | The obligation becomes `filed` on the stamp date |
| `received` | `in_capture` | Capture mode is front capture, or the barcode payload is decoded | |
| `received` | `batched` | Batch assembly picks it up | Capture mode is single or double |
| `batched` | `in_capture` | Its batch is allocated and a capture attempt opens | |
| `batched` | `missing` | A batch arrives without it | The taxpayer is notified |
| `missing` | `received` | The taxpayer presents it again | A new receipt with a new stamp date |
| `missing` | `discarded` | An officer discards it | Another version stands for the period |
| `in_capture` | `captured` | The passes agree, or every difference is resolved | A `submitted` version is created with the stamp date as filing date |
| `received` | `corrected` | An intake correction is approved | A new document row carries the corrected details |

### 3.8 Paper batch

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `created` | Batch assembly | Up to the pack batch size, one office and one return type |
| `created` | `prepared` | Dispatch officer confirms the contents | |
| `prepared` | `sent` | Dispatch with a physical count | The count equals the system count |
| `sent` | `received` | Receipt with a physical count | A lower count names the missing documents |
| `received` | `allocated` | Allocation to the least loaded eligible officer | Excluded officers are skipped |
| `allocated` | `pending_reallocation` | The officer rejects the allocation | An exclusion row is written |
| `pending_reallocation` | `allocated` | Allocation runs again | |
| `allocated` | `completed` | Every present document is `captured` | |

### 3.9 Pre-populated return

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `created` | An officer creates a pre-populated return for an obligation | The obligation is not filed and has no pre-populated return |
| `created` | `issued` | The first print | |
| `created`, `issued` | `filed` | The obligation becomes filed by any channel | |

### 3.10 Schedule upload

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `queued` | A schedule file is accepted for a draft | Format, size and row limit pass |
| `queued` | `running` | The claimed job stages its first page | |
| `queued`, `running` | `complete` | The last page is staged with no row issues | Rows are attached to the draft in the same transaction |
| `queued`, `running` | `failed` | The last page is staged with row issues | The draft is unchanged |

## 4. Event contract

### 4.1 Consumed from the registry

Source `urn:civiclevy:registry`, catalogue `api/asyncapi.yaml`. The second column is the computed instruction the registry sends today on the `filing.instructions` channel. Filing accepts it as the published version 1 contract, derives its own answer from the fact, compares the two (F3a), and switches to the fact (F3m).

| Fact event (type suffix) | Instruction today | What Filing does | Item |
| --- | --- | --- | --- |
| `filing_registration_start`, `type_registration_activated` | `start` | Create or refresh the registration view from the snapshot. Derive obligations from the effective start | F1a, F1b, F1d |
| `account_bound` | none | Record the owner principal on the view | F1b |
| `details_approved` | none | Refresh the view at the event's recording instant. A version gap marks the view stale | F1c |
| `suspension_executed`, `type_registration_suspended`, `taxpayer_suspended` | `pause` | Cancel periods that start on or after the suspension day | F3b |
| `type_registration_reactivated`, `taxpayer_reactivated` | `filing_resumption` | Restore or derive periods from the resumption day | F3b |
| `taxpayer_status_proposed`, `type_status_proposed` (deregistration case opened with a cessation day) | `truncate` | Clip the final period, set its due date, cancel later periods | F3c |
| `taxpayer_status_rejected`, `taxpayer_status_withdrawn`, `type_status_rejected`, `type_status_cancelled` | `restore` | Restore the original period end, due date and later periods | F3d |
| `type_registration_closed`, `taxpayer_deregistered`, `taxpayer_deceased` | none | Make the cancellations final. Cancel anything after the end day | F3e |
| `frequency_approve` | none (the registry writes its own table) | Derive periods under the new cadence from its effective start | F3f |
| `filing_registration_start` with a past statutory start | `start` (back periods derived by the simulation) | Derive every period from the statutory start with a grace due date | F3g |
| `year_end_change` | `year_end_change`, `stub_period` | Derive the transitional period and replace open income periods it overlaps | F3i |
| `accreditation_exemption_suspended` and the accreditation family, `taxpayer_dormant` | none (the registry writes `filing_signal`) | Cancel or restore periods inside the exemption. Waive nil duty for dormant registrations where the pack says so | F3j |
| `office_assigned`, `transfer_accepted`, `segmentation_recorded`, `annual_segmentation`, `transfer_segment_changed` | none | Update office and segment on the view | F3k |
| `mandate_accepted`, `mandate_ended`, `mandate_expired`, `mandate_revoked`, `mandate_renounced`, `mandate_withdrawn`, `representative_role_suspended`, `representative_role_closed`, `representative_role_reinstated` | none | Keep the mandate view | F4a, F4b |

Each registry-side change needed to make a fact carry its effective date, registration reference and revision is part of the Filing item that consumes it, and updates `api/asyncapi.yaml` in the same pull request.

### 4.2 Published by Filing

Source `urn:civiclevy:filing`, CloudEvents type `io.civiclevy.filing.<action>`, catalogue `api/asyncapi-filing.yaml`. Every payload carries `schema_id` and `schema_version` 1. The ordering key is the registration reference unless stated.

| Action | Published when | Main fields | Known consumers | Item |
| --- | --- | --- | --- | --- |
| `obligation_created` | Derivation creates a period | obligation, registration, return type, period, due dates | Reporting | F1d |
| `obligation_cancelled`, `obligation_restored` | A registry fact removes or restores a period | obligation, cause, source event | Reporting | F3b |
| `obligation_due_date_changed` | Extension, calendar change or final period | obligation, previous and new due date, cause | Accounting, notices | F2e, F2g |
| `obligation_overdue` | The daily run records overdue | obligation, due date, days overdue | Notices, reporting | F2b |
| `obligation_escalated` | The daily run reaches the escalation day | obligation, days overdue | Enforcement | F6a |
| `obligation_waived` | A waiver takes effect | obligation, cause | Reporting | F5m |
| `return_submitted` | A version is accepted | return, version, kind, channel, `filed_at`, `filed_on`, digest, nil flag, taxpayer and registration | Registry (activity for dormancy), reporting | F1l |
| `return_assessed` | Assessment is stored | return, version, outcome, tax due, pack edition | Risk | F1p |
| `return_version_rejected`, `return_version_withdrawn` | A version ends without posting | return, version, reason | Notices | F2k, F2m |
| `return_version_superseded` | The standing pointer moves forward | return, old and new version | Risk, reporting | F2j |
| `return_cancelled` | The standing pointer moves back | return, cancelled version, restored version or none | Notices | F5f |
| `liability_handoff_requested` | A handoff is written | section 4.3 | Accounting | F1s |
| `liability_posted` | Accounting acknowledges | return, version, amount, currency, journal reference | Payments (later), reporting | F1u |
| `refund_claim_flagged` | An assessed credit exceeds the pack limit | return, version, amount | Risk, Payments (later) | F2n |
| `chronic_nil_detected` | A run of nil returns reaches the pack threshold | registration, count, periods | Risk | F4o |
| `return_finding_recorded` | A post-filing check finds something | return, version, rule, visibility | Risk | F4k |
| `non_filer_case_requested` | The escalation day is reached | section 4.4 | Enforcement | F6d |
| `deemed_assessment_approved`, `deemed_assessment_replaced` | Approval, and replacement by an actual return | obligation, deemed version, actual version | Risk, reporting | F6f, F6h |
| Notice families: `filing_receipt`, `filing_assessment_notice`, `filing_reminder`, `filing_extension_decision`, `filing_rejection_notice`, `filing_revision_notice`, `filing_cancellation_notice`, `filing_correction_appendix`, `filing_deemed_assessment_notice`, `filing_missing_return_notice`, `filing_fact_of_filing_receipt` | The moment named in the owning item | notice number, taxpayer reference, obligation, return type, period, the family's own fields | Shared notice receiver | F1v and the owning items |

### 4.3 Accounting contract

Outbound `liability_handoff_requested` version 1:

| Field | Meaning |
| --- | --- |
| `handoff_reference` | Stable identity of the handoff. The acknowledgement names it |
| `registration_reference`, `taxpayer_reference`, `tax_type` | The account. Filing posts to the registration's account, never to one derived from the form |
| `return_reference`, `return_type`, `period_start`, `period_end` | What the liability is for |
| `cause` | `first_posting`, `supersede`, `cancel`, `restore` or `deemed_replacement` |
| `entries[]` | Ordered. Each has `kind` (`post` or `reverse`), `business_reference`, `version_no`, `amount` (signed minor units, zero allowed), `currency`, and for a reverse entry `reverses` (the business reference being reversed) |
| `due_date`, `statutory_due_date` | Effective and statutory due dates of the obligation |
| `filed_at`, `filed_on`, `first_filed_on` | Legal filing instant, statutory local day, and the earliest standing filing day |
| `lateness` | `days_late`, `nil`, `deemed`, `late_filings_in_lookback` (F2d). Facts only. No penalty amount |
| `refund_verify_hold` | True when F2n flags the credit |

Inbound, source `urn:civiclevy:accounting`: `liability_handoff_acknowledged` version 1 (`handoff_reference`, the business references applied, `journal_reference`, `acknowledged_at`) and `liability_handoff_refused` version 1 (`handoff_reference`, `reason`).

Rules the simulated receiver enforces so the real one can rely on them (ADR 0004): one journal per `(source, kind, business reference)`. An identical retry returns the original acknowledgement. Changed content under the same reference is refused. A reverse entry is applied once and only against a posted entry. Entries of one handoff are applied together or not at all. Direction, value date and the treatment of a zero amount are Accounting's decisions.

### 4.4 Enforcement and relief contract

Outbound `non_filer_case_requested` version 1: `request_reference`, `taxpayer_reference`, `registration_reference`, `tax_type`, the obligations covered (reference, period, due date, days overdue), `collection_actions_blocked`, `requested_on`. One request per registration and scope key. A rerun cannot create a second.

Inbound, source `urn:civiclevy:enforcement`: `relief_hold_placed` and `relief_hold_lifted` version 1 (`hold_reference`, `registration_reference` or taxpayer and tax type, effective instant). Filing keeps them in a local view. When the view is not known to be fresh, the run skips the taxpayer and counts the skip. It never guesses.

### 4.5 Rules for every message

- Delivery is at least once. A consumer records the event id in the transaction that applies it. A second delivery changes nothing.
- A receiver refuses a version it does not know and a malformed body of a version it knows, with distinct errors (`unknown-version`, `malformed-payload`, as `internal/domain/payload.go` does today).
- Order is kept per ordering key. A gap in a per-registration sequence marks that registration's view stale.
- A breaking change needs a new `schema_version`. Adding an optional field does not.
- CI checks every published action and every subscribed type against the catalogue.

## 5. HTTP surface

### 5.1 Conventions

Routes sit under `/api/v1`, name nouns, and follow the registry's rules: an integer `revision` on every mutable resource, RFC 9457 problems, 422 with one entry per field (`pointer`, `reason`, safe `detail`), 409 with one entry whose `reason` is from the published list, 403 with a reason when the person may not act, 404 when the resource is outside the caller's scope, 202 with a status link for long work. Money is a decimal string at the pack scale. Dates are statutory local days. Instants are RFC 3339 in UTC.

Return content has one addressing scheme used by requests, validation issues, comparisons and corrections: `/fields/<field_id>` for a box and `/schedules/<schedule_code>/rows/<row_no>/<column_id>` for a schedule cell.

A validation reply always lists every issue, never only the first. Warnings are typed: each has a `code` and a `pointer`, and the client acknowledges a warning by sending its code back in `acknowledged_warnings`.

### 5.2 Paths

| Who | Method and path | Purpose | Item |
| --- | --- | --- | --- |
| Taxpayer, agent, officer | `GET /api/v1/taxpayers/{tin}/obligations` | Everything due for a taxpayer across registrations | F1e |
| | `GET /api/v1/registrations/{registration_reference}/obligations` | The same for one registration | F1e |
| | `GET /api/v1/obligations/{obligation}` | One obligation with due dates, extension and history | F1e |
| | `GET /api/v1/return-definitions`, `GET /api/v1/return-definitions/{return_type}?date=` | The forms, and the form in force on a day | F1f |
| | `POST /api/v1/obligations/{obligation}/returns` | Open a return with an empty draft | F1i |
| | `GET /api/v1/returns/{return}`, `PUT /api/v1/returns/{return}/draft`, `DELETE /api/v1/returns/{return}/draft` | Read a return, save or discard its draft | F1i |
| | `POST /api/v1/returns/{return}/validation` | Check the draft without filing | F1j |
| | `POST /api/v1/returns/{return}/submission` | File. Idempotency key required | F1l |
| | `POST /api/v1/obligations/{obligation}/nil-return` | File a nil return in one call. Idempotency key required | F1y |
| | `GET /api/v1/returns/{return}/versions`, `.../versions/{n}` | History and one version | F1l |
| | `GET /api/v1/returns/{return}/versions/{n}/receipt` | The signed receipt | F1o |
| | `GET /api/v1/returns/{return}/versions/{n}/assessment` | The assessment and its pins | F1p, F1q |
| | `GET /api/v1/returns/{return}/versions/{n}/comparison?with=` | Changed fields between two versions | F2l |
| | `GET /api/v1/returns/{return}/versions/{n}/corrections` | Arithmetic corrections | F5h |
| | `POST /api/v1/returns/{return}/amendments` | Start an amendment draft | F2i |
| | `POST /api/v1/returns/{return}/versions/{n}/withdrawal` | Withdraw a version that is not yet assessed | F2k |
| | `POST /api/v1/returns/{return}/draft-imports` | Fill the draft from a CSV or JSON file | F4g |
| | `POST /api/v1/returns/{return}/schedule-uploads`, `GET /api/v1/schedule-uploads/{upload}` | Upload a large schedule in the background | F4j |
| Agent | `POST /api/v1/return-submission-batches`, `GET /api/v1/return-submission-batches/{batch}`, `GET .../{batch}/items` | Bulk filing: 202, then one outcome per item | F4d, F4e |
| Taxpayer, agent | `POST /api/v1/obligations/{obligation}/extension-requests` | Ask for more time | F2f |
| | `GET /api/v1/filing-requests/{request}`, `POST /api/v1/filing-requests/{request}/withdrawal` | Read or withdraw any request. Every kind of request uses these paths | F2f |
| Officer | `POST /api/v1/filing-requests/{request}/decision` | Decide any request | F2g |
| | `POST /api/v1/group-extension-requests`, `GET /api/v1/filing-requests/{request}/members` | Group extensions | F5k, F5l |
| | `GET /api/v1/filing-work?kind=` | One work list | F5a |
| | `POST /api/v1/obligations/{obligation}/review-clearances`, `POST /api/v1/returns/{return}/review-clearances` | Clear a review flag with a reason | F5b |
| | `POST /api/v1/returns/{return}/revision-requests` | Propose an officer revision | F5c |
| | `POST /api/v1/returns/{return}/cancellation-requests` | Ask to cancel a version | F5e |
| | `POST /api/v1/returns/{return}/reattribution-requests` | Ask to copy a return to another period | F5i |
| | `POST /api/v1/obligations/{obligation}/waiver-requests` | Ask to waive a filing duty | F5m |
| | `GET /api/v1/liability-handoffs/{handoff}`, `POST /api/v1/liability-handoffs/{handoff}/retry` | Inspect and retry a handoff | F1x |
| | `GET /api/v1/filing-derivation-comparisons` | Where Filing and the registry's instructions disagree | F3a |
| | `GET /api/v1/obligations/{obligation}/deemed-baseline` | The prior period used as a baseline | F6e |
| | `POST /api/v1/deemed-assessments`, `PUT /api/v1/deemed-assessments/{id}`, `POST .../{id}/submission` | Draft and send a deemed assessment | F6e |
| | `POST /api/v1/paper-receipts`, `GET /api/v1/paper-documents/{document}` | Counter receipt. Idempotency key required | F7b |
| | `POST /api/v1/filing-receipts/{reference}/prints` | Reprint a receipt | F7d |
| | `POST /api/v1/paper-batches`, `GET .../{batch}`, `POST .../{batch}/dispatch`, `POST .../{batch}/receipt`, `POST .../{batch}/allocation-rejections` | Batch custody | F7f, F7g, F7h, F7i |
| | `POST /api/v1/paper-documents/{document}/capture-attempts`, `GET /api/v1/paper-documents/{document}/discrepancies`, `POST /api/v1/capture-discrepancies/{id}/resolution` | Capture and its differences | F7j, F7k |
| | `POST /api/v1/paper-documents/{document}/intake-corrections` | Correct intake details before capture | F7n |
| | `POST /api/v1/obligations/{obligation}/prepopulated-returns`, `POST /api/v1/prepopulated-returns/{id}/prints` | Pre-populated returns | F7o |
| | `POST /api/v1/paper-barcodes/decoding` | Decode a barcode at the counter | F7p |
| | `POST /api/v1/electronic-filing-waiver-requests` | Waive mandatory electronic filing once | F7q |
| Public | `GET /api/v1/filing-receipts/{reference}/verification` | Check a receipt | F2r |
| Reporting | `GET /api/v1/reports/filing-performance` | Filing indicators from a complete snapshot | F6j |

### 5.3 Reasons

Reasons declared by a return definition (for example `output_vat_mismatch`) are listed by `GET /api/v1/return-definitions/{return_type}` and are not repeated here. The lists below are the fixed ones. Each item names the reasons it introduces. The item's pull request adds them to the `FieldReason`, `ConflictReason` or `ForbiddenReason` enum of `api/openapi-filing.yaml`.

**400.** `idempotency_key_required` when a command that needs an idempotency key (D17) arrives without one (F1l).

**422, field reasons**

| Reason | Meaning | Item |
| --- | --- | --- |
| `required`, `unknown_field`, `wrong_type`, `out_of_range`, `not_a_choice` | Shape of return content | F1i |
| `excess_precision`, `currency_mismatch` | Money input | F1i |
| `definition_not_found` | No form in force on that day | F1f |
| `warning_not_acknowledged` | A warning code was not sent back | F1l |
| `nil_not_allowed` | The form does not allow a nil return | F1y |
| `reason_required` | An amendment, revision, cancellation or decision needs a reason | F2i |
| `confirmation_required` | Superseding a filed version needs explicit confirmation | F2i |
| `extension_days_exceed_limit`, `extension_too_late` | Extension request rules | F2f |
| `schedule_row_limit`, `schedule_sum_mismatch`, `duplicate_row_key` | Schedule rules | F4i |
| `tin_format` | A TIN in a schedule row fails the pack format | F4l |
| `file_format`, `file_too_large`, `row_malformed` | Imports and uploads | F4g, F4j |
| `batch_too_large`, `batch_empty` | Bulk filing | F4d |
| `stamp_date_in_future`, `stamp_date_too_old` | Counter receipt | F7b |
| `attachment_missing` | A required attachment is absent | F7c |
| `count_required` | A batch move needs a physical count | F7g |
| `estimate_basis_required` | A deemed assessment needs a prior period or a reasoned estimate | F6e |
| `member_list_empty`, `member_list_too_large` | Group extension | F5k |
| `barcode_unreadable`, `barcode_unknown` | Barcode decoding | F7p |

**409, conflict reasons**

| Reason | Meaning | Item |
| --- | --- | --- |
| `stale_revision`, `invalid_state` | As in the registry | all |
| `registration_view_not_ready` | Filing's copy of the registration is missing or has a gap | F1c |
| `registration_not_eligible` | The registration is not active for that period | F1d |
| `obligation_not_open` | The filing window has not opened | F1i |
| `obligation_cancelled`, `obligation_waived` | Nothing is due for that period | F1i |
| `return_already_exists` | A return is already open for the obligation | F1i |
| `return_already_filed` | The period is filed. Amend instead | F1m |
| `draft_missing`, `draft_not_valid` | Nothing to submit, or blocking issues remain | F1l |
| `rule_missing` | A rate or rule the form needs has no row for that day | F1g |
| `replay_unavailable` | The archived pack edition is missing or its checksum differs | F1q |
| `handoff_not_refused` | Only a refused handoff can be retried | F1x |
| `extension_limit_reached`, `extension_already_pending`, `obligation_already_filed` | Extension rules | F2f |
| `version_in_flight` | A version of this return is still being processed | F5c |
| `version_not_withdrawable` | The version is already assessed | F2k |
| `request_already_open` | The same kind of request is open for this subject | F2f |
| `request_changed` | The subject changed since the request was proposed | F2g |
| `channel_not_allowed` | The form does not accept this channel | F4f |
| `electronic_filing_required` | The segment must file electronically | F4f |
| `batch_not_complete` | Batch items are still being processed | F4e |
| `upload_in_progress` | A schedule upload is still running | F4j |
| `authority_initiated_not_cancellable` | This workflow cannot cancel a deemed or officer version | F5e |
| `nothing_changed` | A revision or amendment equals the standing version | F2i |
| `target_not_same_taxpayer`, `target_obligation_missing` | Re-attribution rules | F5i |
| `deemed_not_eligible`, `actual_return_exists` | Deemed assessment rules | F6e |
| `count_mismatch` | The physical count differs from the system count | F7g |
| `capture_already_complete`, `capture_not_allocated` | Capture rules | F7j |
| `discard_requires_other_version` | A missing document can be discarded only if another version stands | F7h |
| `capture_started` | Intake details can no longer be corrected | F7n |
| `already_issued`, `obligation_filed` | Pre-populated return rules | F7o |
| `report_not_ready` | No complete snapshot is fresh enough | F6j |

**403, forbidden reasons**

| Reason | Meaning | Item |
| --- | --- | --- |
| `role_missing` | The caller lacks the role | F1e |
| `office_scope` | The record is outside the caller's office or segment | F1e |
| `mandate_scope_missing` | No mandate covers this client, action, tax type and day | F4c |
| `separation_of_duties` | The caller proposed or contributed to what they are trying to decide, or performed the other capture pass | F2g |

## 6. Pack additions

All of it is JSON, validated at startup, inside the edition checksum, and added to the fictional Republic of Example pack only. Nothing here states a real country's rule.

| Section | Content | Item |
| --- | --- | --- |
| `calendar` (shared, top level) | Working weekdays, holidays, shift direction (`next` or `previous` business day). `processing.deadlines` reads the same lists | F0h |
| `timezone` | An IANA zone name read through one helper. The check stays UTC-only until F0q | F0k, F0q |
| `filing.returnTypes[]` | `code`, `taxType`, cadences served, `opens` (`period_end` or `period_start`), `dueRule`, `nil` (`allowed`, `chronicThreshold`), `channels`, `captureMode`, `deemedEligible`, `backPeriodGraceDays`, definition files | F0j, F1f |
| `filing.returnTypes[].dueRule` | One of three kinds: `day_of_following_month` (`day`), `days_after_period_end` (`days`), `months_after_period_end` (`months`, `day`) | F0j |
| Return definition files | One file per form version: fields with types, schedules, computations, validations with tier, reason and pointer, attachments, the field that holds the tax due, the nil template | F1f, F1g, F1h |
| `filing.obligationHorizonMonths` | How far ahead obligations exist | F1d |
| `filing.extensions` | `maxPerObligation`, `days`, `minDaysBeforeDue`, `allowAfterDue`, `groupMaxMembers` | F2f, F5k |
| `filing.reminders.offsets` | Days relative to the effective due date, for example -7, -1, 1, 30, 60 | F2c |
| `filing.approvals` | One approval chain per request kind, in the shape `internal/approval` already evaluates | F2g |
| `filing.amendments.review` | Thresholds (decrease above, credit above) or a named CEL guard over whole minor units | F2m |
| `filing.refunds.verifyAbove` | Credit above which the handoff carries the hold flag | F2n |
| `filing.lateness.lookbackMonths` | Window for the count of earlier late filings | F2d |
| `filing.finalReturn.dueIntervalDays` | Days from case opening to the final return's due date. Must equal the value the registry uses | F3c |
| `filing.nonFilers` | `escalationDays` (default and by tax type and segment), `caseGranularity` (`one_per_period`, `consolidated_per_registration`) | F6a, F6d |
| `filing.bulk.maxItems`, `filing.schedules.maxRows`, `filing.uploads.maxBytes` | Limits | F4d, F4i, F4j |
| `filing.paper` | `maxBatchSize`, `mandatoryElectronicSegments`, `stampBackdateDays`, `incompleteAttachments` (`refuse` or `record`) | F4f, F7a, F7b, F7c |
| `mandates.actions` | Adds `file_return`, `request_extension`, `read_obligations` | F4b |
| `roles` | Adds `intake_officer`, `dispatch_officer`, `capture_officer`, `capture_supervisor`, `enforcement_officer`, `enforcement_manager` | F7a, F6e |
| `notices` | The eleven Filing families of section 4.2, each with dated templates | the owning items |
| `credential` | Receipt types and serial prefixes for `filing_receipt` and `fact_of_filing_receipt` | F1n |

Formula kinds computed in Go: `sum`, `subtract`, `multiply_rate`, `clamp` (F1g) and `bracket` (F3h). Validation kinds: `equals_computed` with a tolerance in minor units, `compare`, `schedule_sum_equals`, `row_compare`, and `guard` (a named CEL expression over declared inputs, with money visible only as whole minor units) (F1h). The loader rejects a pack whose expression uses a decimal literal, whose rule lacks a reason or a pointer, or whose reason repeats within a form version.

## 7. Background jobs

Every job claims its run through `internal/jobs` before it does anything, freezes its input cutoff, pages by a stable key, commits each item with its effects and outbox rows, and can be resumed after a crash (ADR 0005). The window is the statutory local day unless stated.

| Job | Scope and window | Does | Item |
| --- | --- | --- | --- |
| `filing_horizon` | all, daily | Creates obligations as the horizon moves forward | F2a |
| `filing_open` | all, daily | Persists `scheduled` to `open` | F2a |
| `filing_overdue` | all, daily | Persists `open` to `overdue` and publishes `obligation_overdue` | F2b |
| `filing_reminders` | all, daily | Sends each due reminder once | F2c |
| `filing_escalation` | all, daily | Persists `overdue` to `escalated` | F6a |
| `filing_non_filer_cases` | all, daily | Publishes case requests, or skips and counts when relief facts are not fresh | F6d |
| `filing_assessment_sweep` | all, continuous | Assesses any version left in `submitted` after its submission committed, oldest first per return | F1p |
| `filing_view_repair` | per registration, on demand and daily | Rebuilds a stale registration view from the snapshot | F1c |
| `filing_due_date_recalc` | window is the pack checksum | Moves future due dates after a calendar change | F2e |
| `filing_submission_batch` | per batch | Processes bulk items one by one | F4d |
| `filing_schedule_upload` | per upload | Validates staged rows | F4j |
| `filing_post_filing_checks` | all, continuous by cutoff | Runs tier 3 rules on accepted versions | F4k |
| `filing_performance_snapshot` | all, by reporting period | Builds a complete snapshot off the request path | F6i |
| `filing_paper_batches` | per office, daily or on request | Assembles batches | F7f |

Daily stages run in the order listed, because a later stage reads what an earlier one wrote. Event delivery is the dispatcher's own loop and is not a job.
## 8. Backlog

Each item is one 30 to 45 minute pull request that keeps main green, including build, tests, lint and the SonarQube quality gate.
Keep coverage at or above 85% per package and 90% for new packages. Migrations are append-only.
Use the Republic of Example pack, synthetic data and simulated neighbours. No item calls another module over HTTP.
CI must stay inside its 10 minute job limit with no sharding and no skipped checks. Prefer table-driven unit tests on the pure packages, one integration test file per item, and journeys only where section 9 names them.
An item is eligible when every item it depends on has merged. Section 10 gives the order and the lanes that can run at once.

Every item uses the same headings. **Data** names tables from section 2. **Moves** names transitions from section 3. **Events** names messages from section 4. **API** names paths from section 5. **Reasons** lists the reasons the item introduces. **Done when** lists the acceptance cases. **Proves** names the journeys of section 9.

### Epic F0 · Groundwork

No filing behaviour yet. F0p and F0q do not block the first release.

### F0a · Adopt the Filing PRD and this roadmap | FIL-001 to FIL-050 | Depends on nothing

Commit the PRD as `specs/prd/filing-prd-v1.2.pdf` with a short cover note `specs/prd/filing-prd-v1.2.md`. The note says that the 16-state comparison in section 8.2 is illustrative and not legally verified, that examples use fictional names, that the bibliography was not checked, and that this roadmap's precedence rules apply. Commit this file as `specs/roadmap-filing-v1.md`. Correct the registry PRD's reference to "Filing & Returns PRD v1.1" and its release list. Replace the real country code, currency and office name in quoted examples with Republic of Example values. Outside scope are edits to the PRD's requirements.

- **Done when:**
  - Given the repository, when a contributor opens `specs/`, then the Filing PRD, its cover note and this roadmap are linked from the README and from each other.
  - Given the cover note and this roadmap, when searched for a real country name used as a rule source, then none is found outside the labelled illustrative comparison.
- **Proves:** none. Documents only.

### F0b · Record the Filing model as ADR 0006 | FIL-020, FIL-040, FIL-041, FIL-042 | Depends on F0a

Write `docs/adr/0006-filing-model.md`: three things with separate lives (the duty, the document, the liability), the standing pointer, the handoff with acknowledgement, the single request shape, obligation state through the clock function, the classification of the eight simulated Filing tables (section 1.2) and the shadow comparison. Link it from `docs/adr/README.md` and ARCHITECTURE.md. Outside scope is any code.

- **Done when:**
  - Given ADR 0006, when read beside ADR 0001 and ADR 0004, then no statement contradicts them and each Filing decision D7 to D10, D22 and D33 has a short reason.
  - Given section 3 of this roadmap, when compared with the ADR, then every state name matches.
- **Proves:** none. Documents only.

### F0c · Create the Filing schema, role and migration set | Groundwork | Depends on registry pull request #302

Create schema `filing`, owned by the owner role, and a runtime role `civiclevy_filing_runtime` with `search_path` set to `filing`. Give Filing its own embedded migration set under `internal/filing/migrations` with its own version table inside the schema, applied at startup after the existing set. Build Filing's store in `internal/wiring` from a pool that switches to that role, exactly as pull request #302 does for the registry. Role creation is idempotent and safe when parallel test databases race. Outside scope are moving registry tables and any Filing table beyond a marker.

- **Data:** schema `filing`, its version table, one marker table used only by the tests below.
- **Done when:**
  - Given the Filing store, when it selects from a registry table such as `taxpayer`, then PostgreSQL refuses with insufficient privilege.
  - Given the registry store, when it selects from `filing` tables, then PostgreSQL refuses.
  - Given a fresh database and a restart, when the service starts twice, then both migration sets apply once and the readiness check reports both versions.
- **Proves:** no journey of its own (boundary tests, test plan report section 9).

### F0d · Move the shared core tables to their own schema and prove the limits | Groundwork | Depends on F0c

Move the audit, history and mutation records with their chain tables, the idempotency records, job runs and the pack archive from `registry` to a `core` schema with a forward migration, keeping every trigger and append-only guarantee. Both runtime roles get the same narrow grants there and `core` joins each `search_path`, so no query changes. Make `internal/audit`, `internal/idempotency` and `internal/jobs` usable from a Filing store. Filing gets no grant on `registry`. Outside scope are new audit tables, changes to the audit chain and the registry outbox, which stays in `registry`.

- **Done when:**
  - Given the Filing role, when it appends a history record and claims a job run, then both succeed and the audit chain head advances.
  - Given the Filing role, when it updates or deletes a history record, then the database refuses.
  - Given the Filing role, when it reads the pack archive by checksum, then the archived edition is returned.
  - Given a database upgraded from before this item and one migrated from empty, when their schemas are compared, then they are identical, and the registry suites pass unchanged.
- **Proves:** no journey of its own (boundary tests, test plan report section 9).

### F0e · Guard the package boundary in both directions | Groundwork | Depends on nothing

Create `internal/filing` and its three leaf packages as documented empty packages. Add depguard rules: the leaf packages allow only the standard library and `internal/domain` (`calendar` also allows the pack's calendar types), `internal/filing` denies every registry slice, the server and stubs, every registry slice denies `internal/filing`, and `internal/filing` denies `internal/filing/paper`. Add one architecture test that walks the import graph, because the existing rules are deny lists that name packages one by one. Outside scope is any behaviour.

- **Done when:**
  - Given a scratch change that imports `internal/registration` from `internal/filing`, when lint and the architecture test run, then both fail and name the import.
  - Given a scratch change that imports `internal/filing` from `internal/registration`, when they run, then both fail.
- **Proves:** no journey of its own (boundary tests, test plan report section 9).

### F0f · Let the dispatcher read a named outbox source | Groundwork | Depends on nothing

Refactor `internal/delivery` so the outbox it reads is a named source: its tables, its CloudEvents source value and its envelope decoder. Register the registry's outbox as the only source. Keep grants, leases, retries, dead letters and status reads as they are. Outside scope are a second source and any change to registry payloads.

- **Done when:**
  - Given the registry source alone, when the full existing test suite runs, then every delivery, retry and dead-letter test passes unchanged.
  - Given a second source registered in a unit test with its own tables, when an event is committed to each, then each destination receives only the events of the sources it subscribed to, once.
- **Proves:** no journey of its own (existing registry journey suite unchanged).

### F0g · Add the Filing outbox and its event catalogue | Groundwork | Depends on F0c, F0f

Add `filing.outbox` and its delivery tables. Add a small envelope type in `internal/filing` with source `urn:civiclevy:filing`, typed payloads and `schema_id` and `schema_version`. Register it as the dispatcher's second source. Create `api/asyncapi-filing.yaml` with an empty catalogue and a coverage test in the style of `api/asyncapi_sources_test.go`: every published action is in the catalogue and every catalogue entry has a producer. Outside scope are real events.

- **Data:** `outbox`, `event_delivery`, `event_delivery_attempt`, `event_dead_letter`.
- **Done when:**
  - Given a test event appended in a Filing transaction that rolls back, when the dispatcher polls, then nothing is delivered. After a commit, it is delivered once.
  - Given a producer whose action is missing from the catalogue, when CI runs, then the coverage test fails and names it.
  - Given an event with source `urn:civiclevy:registry` offered to the Filing outbox, when appended, then it is refused.
- **Proves:** J11, J15 (contract and redelivery tests in test plan report section 7).

### F0h · Share one statutory calendar in the pack | FIL-002 | Depends on nothing

Move working weekdays and holidays to a top-level `calendar` section with a shift direction (`next` or `previous`). Make `processing.deadlines` read the same lists so the registry's behaviour is unchanged. Add a pure function that shifts a day to a business day, bounded so a broken calendar cannot loop. Outside scope are regional holidays and due-date rules.

- **Done when:**
  - Given a Saturday due date and a holiday on the following Monday, when shifted with direction `next`, then the result is Tuesday. With direction `previous`, it is Friday.
  - Given a pack with no working weekday or more than a pack bound of consecutive non-business days, when loaded, then startup fails naming `calendar`.
  - Given the registry's existing deadline tests, when run, then they pass unchanged.
- **Proves:** J1.

### F0i · Derive filing periods in Filing's own calendar package | FIL-001 | Depends on F0e

In `internal/filing/calendar`, compute period bounds (start inclusive, end exclusive) for monthly, two-monthly, quarterly, semi-annual and annual cadences from a fiscal year end, with the first period clipped to an effective start and a final period clipped to a cessation day. Occasional and non-regular cadences yield no recurring periods. Take every input as a parameter. No I/O, no clock. Outside scope are due dates and storage.

- **Done when:**
  - Given a monthly cadence starting 1 July, when a full year is listed, then there are 12 periods and the first starts 1 July.
  - Given a start on 18 June, when listed, then the first monthly period runs from 18 June to 1 July (exclusive).
  - Given a 28 or 29 February year end and a quarterly cadence, when listed across a leap year, then each boundary falls on the correct month end.
  - Given the registry's `filingPeriodBounds` and `transitionalPeriod` as a test oracle over a table of dates, cadences and year ends, when both are evaluated, then every answer agrees.
- **Proves:** no journey of its own (unit tests). First used by J1.

### F0j · Compute statutory and effective due dates from pack rules | FIL-001, FIL-002 | Depends on F0h, F0i

Add `filing.returnTypes` to the pack with a due-date rule per return type (the three kinds in section 6) and the day the filing window opens. Add the pure function that gives the statutory due date for a period and the effective due date after the business-day shift. Give the reference pack a `vat_monthly` return type due on day 20 of the following month, matching the existing `taxes.vat.dueDay`, and fail startup if the two disagree. A missing rule for a scheduled tax type is a startup error, never a default. Outside scope are extensions.

- **Done when:**
  - Given `vat_monthly` and the June period, when computed, then the statutory due date is 20 July.
  - Given a statutory due date on a Saturday with a Monday holiday, when computed, then the effective due date is Tuesday and the statutory date is unchanged.
  - Given a scheduled tax type with a cadence and no return type, when the pack loads, then startup fails naming the tax type.
- **Proves:** J1.

### F0k · Resolve the statutory local day from the pack zone | FIL-011 | Depends on nothing

Add one pack helper that turns an instant into the statutory local day and the reverse (the first and last instant of a local day), given the pack's zone. Embed time zone data in the binary. Keep the startup check that the shipped pack is on UTC. Every Filing item uses this helper and never formats a UTC day itself. A lint rule forbids `UTC().Format` of a date layout inside `internal/filing`. Outside scope is converting registry code (F0p, F0q).

- **Done when:**
  - Given a zone two hours ahead of UTC, when 22:30 UTC on 20 July is resolved, then the local day is 21 July.
  - Given a zone with daylight saving, when the instants either side of a change are resolved, then each maps to the correct local day and no day is skipped or repeated.
  - Given code in `internal/filing` that formats a UTC date directly, when lint runs, then it fails.
- **Proves:** J3.

### F0l · Move the in-memory Filing simulation out of the registry package | Groundwork | Depends on nothing

Move `LocalFilingSimulation` and `LocalSuspensionFilingAdapter` to `internal/simulated/filing`. The port interfaces and their types stay in `internal/registration`, which owns them. The simulation imports those types. The registry does not import the simulation. `internal/wiring` builds it and passes it in. Tests reach its fixture methods through wiring or the harness. No behaviour changes. Outside scope are the database-backed consumers (F0m).

- **Done when:**
  - Given the full registry unit, integration and journey suites, when run, then all pass with no assertion changed.
  - Given `internal/registration`, when its imports are listed, then `internal/simulated/filing` is not among them and a depguard rule keeps it so.
- **Proves:** no journey of its own (existing registry journey suite unchanged).

### F0m · Move the simulated Filing consumers and cut their links to the registry outbox | Groundwork | Depends on F0l

Move the year-end, resumption and registration-start consumers and their four tables' code (section 1.2) to `internal/simulated/filing`. Drop the two foreign keys from `year_end_filing_instruction` and `filing_registration_start` to `domain_events_outbox` with a new migration. The event id stays as a plain unique value. The four registry-owned tables stay where they are. Outside scope are schema moves and renames.

- **Done when:**
  - Given a year-end change and a compulsory registration, when approved and delivered twice, then the simulated Filing records each once, exactly as before.
  - Given the migrations, when searched, then no simulated Filing table has a foreign key to a registry table.
  - Given the registry suites, when run, then all pass unchanged.
- **Proves:** no journey of its own (existing registry journey suite unchanged).

### F0n · Ask Filing which periods are open through a port | Groundwork | Depends on F0l

Replace the registry's direct read of `filing_schedule_projection` in `applyFrequency` with a port, `OpenedThrough(registration)`, that returns the start of the latest opened period. The simulation answers it from its projection. The lock that serialises frequency approval with resumption stays. Outside scope is real Filing's answer (F3f).

- **Done when:**
  - Given a registration with periods opened through August, when a quarterly change is approved with a July start, then the effective start is the same day as before this change.
  - Given the port returns an error, when a frequency change is approved, then approval is refused and nothing is written.
  - Given `internal/registration`, when searched, then no query names a simulated Filing table.
- **Proves:** no journey of its own (existing registry journey suite unchanged).

### F0o · Add the facts Filing needs to the registration snapshot | Groundwork | Depends on nothing

Add to the version 1 snapshot, as optional fields that old readers ignore: taxpayer reference, TIN, office, segment, owner principal and, for income types, the taxpayer's fiscal year end. Update `api/openapi.yaml` and `api/guide.md`. Authorisation, audit and the two-time rules do not change. Outside scope are mandates and profile data beyond these fields.

- **Done when:**
  - Given a VAT registration at office B in the large segment, when an entitled service reads the snapshot, then the reply carries the taxpayer reference, TIN, office, segment and owner principal.
  - Given a snapshot read at a cutoff before an office transfer, when read, then it carries the office that was assigned at that cutoff.
  - Given an unentitled consumer, when it reads, then it gets no facts and the refusal is audited, as today.
- **Proves:** no journey of its own. First used by J1 and J15.

### F0p · Convert registry day arithmetic to the pack zone, registration package | FIL-011 | Depends on F0k

Replace the 46 places in `internal/registration` that format a UTC day with the pack helper. Behaviour on the UTC reference pack must not change. Does not block the first release.

- **Done when:**
  - Given the registry suites on the UTC pack, when run, then all pass unchanged.
  - Given a test pack two hours ahead of UTC, when a daily run fires at 23:30 UTC, then the registration work for the next local day runs.
  - Given `internal/registration`, when searched for a UTC date format outside the helper, then none remains and a lint rule keeps it so.
- **Proves:** no journey of its own (existing registry journey suite unchanged).

### F0q · Convert the remaining day arithmetic and accept a non-UTC pack | FIL-011 | Depends on F0p

Convert the 9 remaining places in `internal/credential` and `internal/party`. Then let the pack check accept any IANA zone. Does not block the first release.

- **Done when:**
  - Given a pack on a non-UTC zone, when the service starts, then it starts and the snapshot's `date` is the local day.
  - Given the same pack, when J3 runs at 23:59:58 local on the due date and again two seconds after local midnight, then the first filing is on time and the second is one day late.
- **Proves:** J3.

### Epic F1 · Walking skeleton: monthly VAT through the API

From a registry event to a posted liability for one tax type, on the API channel.

### F1a · Receive registry events once, in order | FIL-001 | Depends on F0c, F0e

Register Filing as a destination of the registry dispatcher with its own grant and an explicit subscription list, starting with `filing_registration_start`, `type_registration_activated`, `account_bound` and `details_approved`. The receiver opens a Filing transaction, records the event in `inbox_event` and applies it, or does nothing if it is already recorded. It refuses unknown versions and malformed payloads with distinct errors and never half-applies. At this stage "apply" only records the event. Outside scope are the view and obligations.

- **Data:** `inbox_event`.
- **Events:** consumes the four types above.
- **Done when:**
  - Given one event delivered three times, when received, then `inbox_event` holds one row and the handler ran once.
  - Given a version 99 payload and a malformed version 1 payload, when received, then both are refused with distinct errors, nothing is recorded, and both appear as dead letters for the Filing destination.
  - Given an event type Filing did not subscribe to, when the dispatcher polls, then Filing receives nothing.
- **Proves:** J1, J15.

### F1b · Build the registration view from the snapshot | FIL-001, FIL-003 | Depends on F1a, F0o

On a start or activation event, read the version 1 snapshot through a port wired in `internal/wiring` and store Filing's own copy: who, which tax type, branch, office, segment, owner, dated state, frequency, year end, dormant and exempt flags, and the revisions it came from. Subscribe before reading and buffer events that arrive during the read, as ADR 0002 requires. Record each dated fact as an append-only row so a derivation can be replayed. `account_bound` updates the owner. Outside scope are obligations and repair.

- **Data:** `registration_view`, `registration_view_fact`.
- **Done when:**
  - Given a newly activated monthly VAT registration, when its start event is delivered, then the view is `ready` and carries the effective start, frequency, office, segment and owner.
  - Given a change delivered while the first snapshot is loading, when the read completes, then the buffered change is applied once and the view agrees with the registry.
  - Given a snapshot that says `missing_evidence`, when read, then the view stays `bootstrapping` and nothing is derived.
- **Proves:** J1, J15.

### F1c · Fail closed on a gap and repair from the snapshot | FIL-001 | Depends on F1b

Detect a gap in a registration's detail versions or a failed snapshot read and mark the view `stale`. Every command and derivation that needs the view refuses while it is not `ready`. A claimed repair job, and the next event for that registration, read a fresh snapshot and restore the view only if it is not older than what Filing already holds. Reads of existing obligations still work and say the view is stale. Outside scope is any guess from current registry state.

- **Moves:** view `ready` to `stale` and back.
- **Reasons:** 409 `registration_view_not_ready`.
- **Done when:**
  - Given a view at detail version 2, when version 4 arrives without version 3, then the view is `stale` and opening a return answers 409 `registration_view_not_ready`.
  - Given a stale view, when the repair job runs and the snapshot is at version 4, then the view is `ready` at version 4 and the refused command now succeeds.
  - Given a stale view and a snapshot older than the view, when repair runs, then the view stays `stale`.
- **Proves:** J15.

### F1d · Derive obligations for an active registration | FIL-001, FIL-002 | Depends on F1b, F0j, F0g

Derive the periods an active, scheduled, non-exempt, non-dormant registration owes from its effective start to the pack horizon, with statutory and effective due dates, and reconcile them with the stored obligations: create what is missing and leave the rest alone. Derivation is a pure function of the dated view facts and the pack. Obligations are created only once the registration is active, never at approval. Outside scope are cancellation and restoration (F3) and the daily horizon job (F2a).

- **Data:** `obligation`, `obligation_history`.
- **Moves:** obligation created as `scheduled`.
- **Events:** publishes `obligation_created`.
- **Reasons:** 409 `registration_not_eligible`.
- **Done when:**
  - Given monthly VAT active from 1 July and a 13 month horizon, when derived, then one obligation exists per month from July with due date day 20 of the following month.
  - Given the same event delivered again, when derived, then no obligation is added or changed.
  - Given a start on 18 June, when derived, then the first obligation covers 18 to 30 June.
  - Given a dormant or exempt registration, when derived, then it has no obligations.
- **Proves:** J1.

### F1e · List what is due | FIL-003 | Depends on F1d, F1c

Serve the obligation lists and the single obligation, sorted by effective due date, with the clock state, both due dates, any extension, days remaining or overdue, the return if one exists and whether the view is stale. Filters: state, tax type, due before, due after. The owner sees their own taxpayer. Staff see their office and segment. Others get 404. Paging follows the registry's list convention. Outside scope are agents (F4c).

- **API:** `GET /api/v1/taxpayers/{tin}/obligations`, `GET /api/v1/registrations/{registration_reference}/obligations`, `GET /api/v1/obligations/{obligation}`.
- **Reasons:** 403 `role_missing`, `office_scope`.
- **Done when:**
  - Given three open obligations, when the owner lists them, then they are ordered by effective due date and each shows days remaining.
  - Given an obligation whose window opened today and no daily run yet, when read, then its state is `open`.
  - Given a checker at office A and a taxpayer at office B, when the checker lists, then the reply is 404.
  - Given an applicant who is not the owner, when they list, then the reply is 404.
- **Proves:** J1.

### F1f · Load versioned return definitions from the pack | FIL-006 | Depends on F0j

Load each form version from its own pack file: typed fields (money, whole number, rate, date, text, choice, boolean), required flags, the field that holds the tax due, the nil template and the allowed channels. Validate at startup: unique field ids, versions of one form covering dates with no gap or overlap, every referenced rate table present. Add `vat_monthly` version 1 for the reference pack, on the fictional "Simple VAT 1" edition. Serve the definitions. Outside scope are computations and validations (F1g, F1h).

- **API:** `GET /api/v1/return-definitions`, `GET /api/v1/return-definitions/{return_type}?date=`.
- **Reasons:** 422 `definition_not_found` at `/date`.
- **Done when:**
  - Given two versions of a form meeting on 1 January, when the form for a December period and for a January period is requested, then each gets its own version.
  - Given two versions that overlap or leave a gap, when the pack loads, then startup fails naming the form.
  - Given two packs that differ in one field of one form file, when loaded, then their checksums differ.
- **Proves:** no journey of its own. First used by J2.

### F1g · Evaluate typed formulas exactly | FIL-006, FIL-036 | Depends on F1f

In `internal/filing/formula`, evaluate a form's computations over typed values: `sum`, `subtract`, `multiply_rate` (against the dated rate row in force on a named day, with one rounding by pack policy) and `clamp`. Money is integer minor units through `domain.Money`. A missing rate row is a typed refusal. The loader rejects a cycle, an unknown field or a kind applied to the wrong type. Add the computations to `vat_monthly`. Outside scope are validations and brackets.

- **Reasons:** 409 `rule_missing`.
- **Done when:**
  - Given sales of 100,000.00 and a rate of 10, when output tax is computed, then it is exactly 10,000.00.
  - Given output tax 15,000.00, input tax 9,000.00 and import tax 0.00, when net tax is computed, then it is 6,000.00.
  - Given a period with no rate row, when computed, then the result is a `rule_missing` refusal and no value is returned.
  - Given a computation that would overflow or mixes currencies, when evaluated, then it fails without a result.
- **Proves:** no journey of its own (unit tests). First used by J2.

### F1h · Validate in three tiers with a reason per rule | FIL-010 | Depends on F1g

Add validation kinds to the engine (section 6) and three tiers: blocking, warning and post-filing. Every rule declares a tier, a reason code and a pointer. The engine returns every failed rule, never only the first. Guards are named CEL expressions that see money only as whole minor units. The loader rejects decimal literals, a rule without a reason or pointer, and a repeated reason. Add to `vat_monthly`: a blocking check that declared net tax equals the computed value, and a warning when input tax exceeds a pack share of output tax. Outside scope are tolerance corrections (F5g) and running post-filing rules (F4k).

- **Done when:**
  - Given a draft whose net tax is wrong by 1,000.00, when validated, then one blocking issue names `/fields/net_tax_due` with the form's reason.
  - Given a high input ratio, when validated, then one warning with its code and pointer is returned and no blocking issue.
  - Given a pack whose guard compares money with `0.05`, when loaded, then startup fails naming the rule.
  - Given two failing blocking rules, when validated, then both are returned.
- **Proves:** no journey of its own (unit tests). First used by J2.

### F1i · Create and save a draft return | FIL-007 | Depends on F1e, F1f

Open a return for an obligation with an empty draft pinned to the form version for the period. Save the draft with an expected revision. A draft may be incomplete, but its shape is checked: unknown fields, wrong types and excess money precision are refused field by field. Only the owner (and later a mandated agent) may open or save. Outside scope are submission and amendments.

- **Data:** `tax_return`, `return_draft`.
- **API:** `POST /api/v1/obligations/{obligation}/returns`, `GET /api/v1/returns/{return}`, `PUT /api/v1/returns/{return}/draft`, `DELETE /api/v1/returns/{return}/draft`.
- **Reasons:** 422 `required`, `unknown_field`, `wrong_type`, `out_of_range`, `not_a_choice`, `excess_precision`, `currency_mismatch`. 409 `obligation_not_open`, `obligation_cancelled`, `obligation_waived`, `return_already_exists`, `stale_revision`.
- **Done when:**
  - Given an open obligation, when the owner opens a return and saves two boxes, then a fresh read returns them and revision 2.
  - Given a box value of `10.005` on a two-place pack, when saved, then the reply is 422 `excess_precision` at that box's pointer and nothing is saved.
  - Given a scheduled obligation whose window has not opened, when a return is opened, then the reply is 409 `obligation_not_open`.
  - Given two saves with the same expected revision, when they race, then one succeeds and one answers 409 `stale_revision`.
- **Proves:** J2.

### F1j · Check a draft without filing | FIL-010 | Depends on F1i, F1h

Run the full validation on the saved draft and return every blocking issue, every warning and the computed values, without changing anything. The same function is used by submission, so the answers cannot differ. Outside scope is saving anything.

- **API:** `POST /api/v1/returns/{return}/validation`.
- **Done when:**
  - Given a draft with a missing required box and a wrong total, when validated, then both issues are returned with pointers and reasons, the reply is 200 and the draft's revision is unchanged.
  - Given a clean draft, when validated, then `issues` is empty and the computed values are returned as money strings.
- **Proves:** J2.

### F1k · Canonicalise and digest return content | FIL-011 | Depends on F0e

In `internal/filing/canon`, produce the canonical bytes of typed return content (RFC 8785 for strings, booleans and integers, with money as minor units) and their SHA-256 digest. Reject a value outside the supported space instead of encoding it. Outside scope are signatures.

- **Done when:**
  - Given the same content with keys in a different order and different whitespace, when canonicalised, then the bytes and digest are identical.
  - Given the string test vectors of RFC 8785, when encoded, then the output matches byte for byte.
  - Given a floating point number or an integer beyond the safe range, when canonicalised, then it is refused.
- **Proves:** no journey of its own (unit tests). First used by J2.

### F1l · Submit a return as an immutable version | FIL-007, FIL-011, FIL-020 | Depends on F1j, F1k, F0k, F0g

Accept the draft as version 1: validate, require every warning code to be acknowledged, store the canonical content and digest, the channel, who filed, the UTC instant from the injected clock and the statutory local day, and move the obligation to `filed`, all in one transaction with the history and the outbox event. The idempotency key is required. A repeat with the same key returns the stored result. The draft is removed. Outside scope are assessment, receipts and amendments.

- **Data:** `return_version`, `return_version_history`.
- **Moves:** draft to `submitted`. Obligation `open`, `overdue` or `escalated` to `filed`.
- **Events:** publishes `return_submitted`.
- **API:** `POST /api/v1/returns/{return}/submission`, `GET /api/v1/returns/{return}/versions`, `GET /api/v1/returns/{return}/versions/{n}`.
- **Reasons:** 400 `idempotency_key_required`. 422 `warning_not_acknowledged` at `/acknowledged_warnings`. 409 `draft_missing`, `draft_not_valid`, `registration_view_not_ready`.
- **Done when:**
  - Given a clean draft, when submitted, then version 1 exists in `submitted`, the obligation is `filed`, and the reply carries the digest, `filed_at` and `filed_on`.
  - Given a submission at 23:59:58 local on the due date and another two seconds after midnight for a second taxpayer, when accepted, then the first has `filed_on` equal to the due date and the second is one day later.
  - Given a draft with one unacknowledged warning, when submitted, then the reply is 422 `warning_not_acknowledged` naming the code and nothing is stored.
  - Given a stored version, when any statement updates its content or digest, then the database refuses.
  - Given the same idempotency key sent twice, when processed, then one version exists and both replies are identical.
- **Proves:** J2, J3.

### F1m · Refuse a second return for the same period | FIL-021 | Depends on F1l

Keep one return per obligation under concurrency. Opening a return for a filed obligation, or submitting a second original, is refused with a reason that carries the existing return's reference so the client can offer an amendment. Outside scope is the amendment itself (F2i).

- **Reasons:** 409 `return_already_filed`, with the existing return in the problem's `errors` entry pointer `/return`.
- **Done when:**
  - Given a filed June return, when the owner opens another return for June, then the reply is 409 `return_already_filed` naming the existing return.
  - Given two clients opening a return for the same open obligation at once, when both commit, then one return exists and the other call answers 409 `return_already_exists`.
- **Proves:** J7.

### F1n · Let the shared signer issue filing receipts | FIL-011, FIL-050 | Depends on nothing

Extend `internal/credential` so its signer can sign a receipt document whose subject is a filing, not a registration: taxpayer reference, return type, period, version, digest, filing instant and local day. Add the receipt types and serial prefixes to the pack. Reuse the existing key, compact signature and verification code. Outside scope are status lists and documents (F2r, F2s).

- **Done when:**
  - Given a receipt document, when signed and verified with the pack public key, then the signature is valid and the payload round-trips.
  - Given a receipt signed by another key or altered by one byte, when verified, then verification fails.
  - Given the registry's certificate tests, when run, then they pass unchanged.
- **Proves:** no journey of its own. First used by J2.

### F1o · Issue a signed filing receipt at acceptance | FIL-011, FIL-050 | Depends on F1l, F1n

Issue one receipt per accepted version in the submission transaction, numbered from a sequence, signed over the digest and legal filing time. Return it in the submission reply and on its own path. Outside scope are status and public verification.

- **Data:** `filing_receipt`.
- **API:** `GET /api/v1/returns/{return}/versions/{n}/receipt`.
- **Done when:**
  - Given an accepted version, when the receipt is read and verified, then its digest equals the version's digest and its filing day equals `filed_on`.
  - Given a submission retried with the same idempotency key, when processed, then one receipt exists.
  - Given a submission that fails validation, when processed, then no receipt number is consumed.
- **Proves:** J2.

### F1p · Assess a version from pinned inputs | FIL-036, FIL-006 | Depends on F1l, F1g, F0d

Assessment runs in its own transaction right after the submission commits, so the legal filing time never depends on it, and a claimed sweep picks up any version left in `submitted`. Compute the version's assessment from its stored content and record it immutably with everything needed to repeat it: form code and version, pack edition and checksum, engine version, the rate rows used, a digest of the inputs, the computed values, declared and assessed tax due, due date and filing day. Archive the pack edition if it is not already archived. Move the version to `assessed`. For a digital return the outcome is always `passed`, because blocking rules already held at submission. Outside scope are corrections, lateness facts and the handoff.

- **Data:** `assessment`.
- **Moves:** version `submitted` to `assessed`.
- **Events:** publishes `return_assessed`.
- **API:** `GET /api/v1/returns/{return}/versions/{n}/assessment`.
- **Done when:**
  - Given an accepted VAT version, when assessed, then the assessment shows assessed tax due equal to the computed net tax and names the pack edition, checksum and rate row.
  - Given an assessment, when any statement updates it, then the database refuses.
  - Given a rate row missing at assessment time, when assessed, then the version stays `submitted`, the failure is recorded and retried, and no value is invented.
- **Proves:** J2.

### F1q · Replay an assessment from its pins | FIL-036 | Depends on F1p

Recompute an assessment from its pinned edition, rows and inputs and compare with the stored result. Replay never substitutes the current pack. Show the pins to officers and auditors. Outside scope are bulk replays.

- **Reasons:** 409 `replay_unavailable`.
- **Done when:**
  - Given an assessment made under edition 1 and a pack now at edition 2 with a different rate, when replayed, then the result equals the stored one.
  - Given a missing archived edition or a checksum that does not match, when replayed, then the answer is `replay_unavailable` and no figure is returned.
- **Proves:** J17.

### F1r · Publish the liability contract with Accounting | FIL-040 | Depends on F0g

Add `liability_handoff_requested`, `liability_handoff_acknowledged` and `liability_handoff_refused` version 1 to `api/asyncapi-filing.yaml` with schemas and fixtures (section 4.3), and write the business reference rule: `<return reference>/v<version>/<post or reverse>/<sequence>`. Add a builder and a reader with contract tests against the fixtures. Outside scope are sending and receiving.

- **Done when:**
  - Given the fixture for a first posting, when built by the real builder and read by the real reader, then they agree field by field.
  - Given a handoff with a reverse entry that names no earlier reference, when validated, then it is refused as malformed.
  - Given a version 99 acknowledgement, when read, then it is refused as an unknown version.
- **Proves:** no journey of its own (contract tests). First used by J11.

### F1s · Hand an assessed liability to Accounting | FIL-040 | Depends on F1p, F1r

When a version is assessed and no earlier version stands, write the handoff with one post entry, move the version to `handed_over`, set the standing pointer and append the outbox event, in the assessment's transaction. Post to the registration's account. Send the amount as assessed, including zero and credits. Outside scope are supersession (F2j) and lateness facts (F2d).

- **Data:** `liability_handoff`, `liability_handoff_entry`, `return_standing`.
- **Moves:** version `assessed` to `handed_over`. Handoff created `requested`.
- **Events:** publishes `liability_handoff_requested`.
- **Done when:**
  - Given an assessed version with tax due 42,500.00, when the transaction commits, then one handoff in `requested` with one post entry of 4250000 minor units exists and the return's standing version is 1.
  - Given the transaction rolls back, when the dispatcher polls, then no handoff event exists and the version is still `submitted`.
  - Given the same business reference inserted twice, when committed, then the database refuses the second.
- **Proves:** J11.

### F1t · Build the simulated Accounting receiver | FIL-040 | Depends on F1r, F0f

Add `internal/simulated/accounting` with its own schema, a journal keyed by source, kind and business reference, and its own outbox source `urn:civiclevy:accounting`. It applies a handoff's entries together, returns the original acknowledgement on an identical retry, refuses changed content and refuses a reversal of something not posted. It has a switch that makes it unavailable or makes it refuse, reachable from the test harness only. Outside scope are balances, payments and the registry's balance snapshots.

- **Done when:**
  - Given a handoff delivered twice, when received, then one journal exists and both replies carry the same journal reference.
  - Given the same business reference with a different amount, when received, then it is refused and the journal is unchanged.
  - Given the receiver is switched to unavailable, when a handoff is delivered, then delivery fails, is retried, and succeeds once it is switched back.
- **Proves:** J11.

### F1u · Mark a version posted on acknowledgement | FIL-040 | Depends on F1s, F1t

Consume Accounting's acknowledgement in a Filing transaction: match it to the handoff and its business references, move the handoff to `acknowledged` and the version to `posted`, and publish `liability_posted`. An acknowledgement that matches nothing, or names different references, changes nothing and is recorded as a dead letter. Outside scope are notices (F1w) and refusals (F1x).

- **Moves:** handoff `requested` to `acknowledged`. Version `handed_over` to `posted`.
- **Events:** consumes `liability_handoff_acknowledged`. Publishes `liability_posted`.
- **Done when:**
  - Given a requested handoff, when its acknowledgement arrives twice, then the version is `posted` once and one `liability_posted` event exists.
  - Given an acknowledgement for an unknown handoff, when received, then no state changes.
  - Given Accounting unavailable for a time, when it recovers, then the version moves from `handed_over` to `posted` with no manual step.
- **Proves:** J2, J11.

### F1v · Deliver Filing notices through the shared notice receiver | FIL-050 | Depends on F0g, F1o

Let the shared notice receiver subscribe to the Filing source and render pack templates for Filing families, enriching with the taxpayer's masked contact details as it does today. Number each notice from a sequence. Add the `filing_receipt` family and publish it when a receipt is issued. A Filing event never carries contact details. Outside scope are other families.

- **Events:** publishes `filing_receipt`.
- **Done when:**
  - Given an accepted return, when events are delivered, then the owner has one receipt notice rendered from the pack template with the period and receipt reference.
  - Given the notice event delivered twice, when rendered, then one notice exists.
  - Given a family with no template in force on the day, when the pack loads, then startup fails naming the family.
- **Proves:** J2.

### F1w · Release the assessment notice only after acknowledgement | FIL-040, FIL-050 | Depends on F1u, F1v

Publish the `filing_assessment_notice` family in the transaction that marks the version `posted`, and nowhere else. It states declared and assessed tax due, the period, the version and the due date. Outside scope is a payment order (D24).

- **Events:** publishes `filing_assessment_notice`.
- **Done when:**
  - Given a version in `handed_over` with Accounting unavailable, when an hour passes, then no assessment notice exists.
  - Given the acknowledgement then arrives, when delivered, then exactly one assessment notice exists with the assessed amount.
- **Proves:** J11.

### F1x · Retry and surface a refused or stalled handoff | FIL-040 | Depends on F1u

Consume a refusal: move the handoff to `refused` with its reason, release nothing, and show it to officers with its age. Let a supervisor retry a refused handoff under the same business references. Show handoffs that have waited longer than a pack threshold. Outside scope is abandoning a handoff (D34).

- **Moves:** handoff `requested` to `refused`, `refused` to `requested`.
- **Events:** consumes `liability_handoff_refused`.
- **API:** `GET /api/v1/liability-handoffs/{handoff}`, `POST /api/v1/liability-handoffs/{handoff}/retry`.
- **Reasons:** 409 `handoff_not_refused`. 403 `role_missing`.
- **Done when:**
  - Given a refused handoff, when read by a supervisor, then it shows the reason and the version is still `handed_over` with no notice.
  - Given the cause is fixed, when the supervisor retries, then the same business references are sent and the version becomes `posted`.
  - Given a handoff in `requested`, when a retry is attempted, then the reply is 409 `handoff_not_refused`.
- **Proves:** J11.

### F1y · File a nil return | FIL-005 | Depends on F1u

File a nil return in one call where the form allows it: Filing builds the content from the form's nil template, marks the version `nil`, and runs the same submission, receipt, assessment and handoff path with a zero amount. The idempotency key is required. Outside scope are chronic nil detection (F4o) and USSD.

- **API:** `POST /api/v1/obligations/{obligation}/nil-return`.
- **Reasons:** 422 `nil_not_allowed`. 409 `return_already_filed`, `obligation_not_open`.
- **Done when:**
  - Given an open obligation on a form that allows nil, when a nil return is filed, then the version is `nil`, the obligation is `filed`, a receipt exists and a handoff with amount zero is acknowledged.
  - Given a form that does not allow nil, when attempted, then the reply is 422 `nil_not_allowed` and nothing is stored.
- **Proves:** J4.
### Epic F2 · Time passes: overdue, extensions, amendments

The clock moves, due dates change, and a posted return is replaced.

### F2a · Open obligations and extend the horizon each day | FIL-001 | Depends on F1d, F0d

Add two claimed daily stages. The horizon stage derives obligations for every ready registration as the pack horizon moves forward. The open stage persists `scheduled` to `open` for windows that have opened. Both freeze a cutoff, page by registration reference, commit each registration with its history, and resume after a crash. Outside scope are overdue and reminders.

- **Moves:** obligation `scheduled` to `open`.
- **Events:** publishes `obligation_created` for new periods.
- **Done when:**
  - Given a registration whose obligations end 13 months ahead, when a month passes and the run fires, then one new obligation exists and no existing one changed.
  - Given a run that stops after half the registrations, when it resumes, then every registration is processed once.
  - Given the run fires twice for the same local day, when the second starts, then it does nothing.
- **Proves:** J5.

### F2b · Detect overdue obligations | FIL-017 | Depends on F2a

Add the daily overdue stage: an open obligation whose effective due date has passed in the statutory local day, with no accepted return, becomes `overdue` and an event is published. A read before the run already shows `overdue` through the clock function. A return filed late moves the obligation to `filed` as usual. Outside scope are reminders and escalation.

- **Moves:** obligation `open` to `overdue`.
- **Events:** publishes `obligation_overdue`.
- **Done when:**
  - Given an obligation due on the 20th and no return, when the run fires on the 21st, then it is `overdue` with one history row and one event.
  - Given a return accepted at 23:59:58 local on the 20th, when the run fires on the 21st, then the obligation stays `filed`.
  - Given an obligation due on the 20th in a zone ahead of UTC, when the run fires while UTC is still the 20th but the local day is the 21st, then it is `overdue`.
- **Proves:** J5.

### F2c · Send each reminder once | FIL-017 | Depends on F2b, F1v

Add the daily reminder stage from pack offsets relative to the effective due date (before and after). Each offset is sent once per obligation, guarded by a unique row. Offsets that passed while the system was down are sent once, latest first, never as a flood. A filed, cancelled or waived obligation gets nothing. An extension moves the remaining offsets with the new due date. Outside scope are channels beyond the owner notice and behavioural wording.

- **Data:** `obligation_reminder`.
- **Events:** publishes `filing_reminder`.
- **Done when:**
  - Given offsets of minus 7 and plus 1, when the clock passes each day, then the owner has two reminders for that obligation and no more on later runs.
  - Given a return filed before the plus 1 day, when that day's run fires, then no reminder is sent.
  - Given the system was down across three offsets, when it runs again, then one reminder is sent for the latest missed offset and the others are recorded as skipped.
- **Proves:** J5.

### F2d · Attach lateness facts to the handoff | FIL-019 | Depends on F1s, F2b

Compute and pin on the assessment, and carry on the handoff: days late against the effective due date (after any extension), whether the return is nil, whether it is deemed, and the number of late filings for the registration in the pack lookback. Filing never computes a penalty amount. Outside scope are penalty rules.

- **Done when:**
  - Given a return filed 31 days after its due date, when handed over, then the handoff shows `days_late` 31 and the earlier late count.
  - Given a return filed inside an approved extension, when handed over, then `days_late` is 0.
  - Given an amendment filed late for a period first filed on time, when handed over, then `first_filed_on` is the original day and `days_late` is 0.
- **Proves:** J5.

### F2e · Move future due dates when the calendar changes | FIL-002 | Depends on F0j, F2a

When a new pack edition changes holidays or working days, a claimed job keyed by the pack checksum recomputes the effective due date of every obligation not yet filed whose due date is today or later, and publishes the change. Past due dates and filed obligations never move. An extended due date is recomputed from its extension length. Outside scope are regional calendars.

- **Events:** publishes `obligation_due_date_changed` with cause `calendar`.
- **Done when:**
  - Given an edition that adds a holiday on a future due date, when the service starts with it, then that obligation's effective due date moves to the next business day and one event is published.
  - Given an obligation that was due last month, when the job runs, then it is unchanged.
  - Given the job runs twice for the same edition, when the second starts, then it does nothing.
- **Proves:** J22.

### F2f · Request a filing extension | FIL-004 | Depends on F1e

Create the shared request record and its first kind, `extension`. The owner asks for more time on an obligation that is not filed, with a reason. Pack rules set the number of extensions per obligation, the length, and how late a request may arrive. A request never pauses the clock. The request can be read and withdrawn through the shared request paths. Outside scope is the decision.

- **Data:** `request`, `request_history`.
- **Moves:** request created `proposed`, `proposed` to `withdrawn`.
- **API:** `POST /api/v1/obligations/{obligation}/extension-requests`, `GET /api/v1/filing-requests/{request}`, `POST /api/v1/filing-requests/{request}/withdrawal`.
- **Reasons:** 422 `reason_required`, `extension_days_exceed_limit`, `extension_too_late`. 409 `extension_limit_reached`, `extension_already_pending`, `obligation_already_filed`, `request_already_open`.
- **Done when:**
  - Given an open obligation and a limit of one extension, when the owner asks for the pack length, then a request in `proposed` exists and the obligation's due date is unchanged.
  - Given a second request while one is pending, when sent, then the reply is 409 `extension_already_pending`.
  - Given an obligation that already had its one extension, when another is requested, then the reply is 409 `extension_limit_reached`.
  - Given a filed obligation, when an extension is requested, then the reply is 409 `obligation_already_filed`.
- **Proves:** J8.

### F2g · Decide an extension with a second person | FIL-004 | Depends on F2f, F0d

Add the shared decision path. The pack names an approval chain per request kind in the shape `internal/approval` evaluates. The chain is pinned on the request when it is proposed. A vote is refused from the proposer or a contributor, by the service and by a database trigger. On the completing approval, in one transaction, the extension row is written, the obligation's effective due date moves, an overdue obligation returns to its clock state, and events are published. A rejection needs a reason. Outside scope are group extensions and overrides.

- **Data:** `request_vote`, `request_contributor`, `obligation_extension`.
- **Moves:** request `proposed` to `approved`, `rejected` or `sent_back`. Obligation `overdue` to its clock state.
- **Events:** publishes `obligation_due_date_changed` with cause `extension`, and `filing_extension_decision`.
- **API:** `POST /api/v1/filing-requests/{request}/decision`.
- **Reasons:** 403 `separation_of_duties`, `role_missing`, `office_scope`. 409 `request_changed`, `invalid_state`. 422 `reason_required`.
- **Done when:**
  - Given a proposed extension, when a checker in scope approves, then the due date moves by the pack length, the statutory due date is unchanged, and the owner has a decision notice.
  - Given the officer who recorded the request on the taxpayer's behalf, when they try to approve it, then the reply is 403 `separation_of_duties` and the database also refuses a direct insert.
  - Given the obligation was filed after the request was proposed, when approval is attempted, then the reply is 409 `request_changed`.
  - Given an overdue obligation, when an extension to a future date is approved, then it reads `open` and no overdue reminder is sent.
- **Proves:** J8.

### F2h · Override the extension limit at a senior level | FIL-004 | Depends on F2g

Add request kind `extension_override`. A request beyond the pack limit is refused for the taxpayer, and an officer may propose an override with a reason. Its pack chain needs a senior level (supervisor, then commissioner in the reference pack). The effect is the same extension row, marked as an override. Outside scope are group overrides.

- **Done when:**
  - Given an obligation at its extension limit, when an officer proposes an override and a supervisor and a commissioner approve, then the due date moves and the extension row is marked as an override.
  - Given a checker without the senior role, when they vote, then the reply is 403 `role_missing`.
  - Given an override, when the taxpayer lists obligations, then the new due date is shown with the reason category, not the internal note.
- **Proves:** J8.

### F2i · Amend a filed return | FIL-020, FIL-043 | Depends on F1u

Start an amendment draft from the standing version, with a required reason. Submitting it creates version N+1 of kind `taxpayer_amendment`, linked to version N, through the same validation, receipt and assessment path. The client must confirm that it replaces the filed version. Content identical to the standing version is refused. The earlier version is never changed. Outside scope are the reversal (F2j) and officer revisions (F5c).

- **API:** `POST /api/v1/returns/{return}/amendments`.
- **Reasons:** 422 `reason_required`, `confirmation_required`. 409 `nothing_changed`, `return_already_exists` (a draft is already open).
- **Done when:**
  - Given a posted June return, when the owner starts an amendment, edits one box, confirms and submits with a reason, then version 2 exists, version 1 is unchanged, and the obligation stays `filed` with the original first filing day.
  - Given an amendment with no change, when submitted, then the reply is 409 `nothing_changed`.
  - Given a submission without the confirmation flag, when sent, then the reply is 422 `confirmation_required` at `/confirm_supersede`.
- **Proves:** J6.

### F2j · Replace a posted version through one handoff | FIL-041 | Depends on F2i

When a version is assessed while another stands, write one handoff with two ordered entries: reverse the standing version, then post the new one. Move the standing pointer in the same transaction and append the standing history row. The old version stays `posted` and is no longer the standing one. Outside scope are cancellation and deemed versions.

- **Moves:** standing pointer vN to vN+1.
- **Events:** publishes `liability_handoff_requested` with cause `supersede`, and `return_version_superseded`.
- **Done when:**
  - Given version 1 posted at 42,500.00 and version 2 assessed at 38,000.00, when handed over and acknowledged, then the simulated journal nets to 38,000.00, version 2 is `posted` and the standing version is 2.
  - Given the handoff is delivered twice, when received, then the journal is unchanged after the first.
  - Given the receiver applies the handoff, when its journal is read between entries, then there is no moment with zero or double liability, because the entries commit together.
- **Proves:** J6.

### F2k · Hold a new version while an earlier one is in flight | FIL-038 | Depends on F2j

Serialise processing per return. A version submitted while an earlier one has not finished waits in `awaiting_prior`, and is released in the transaction that finishes the earlier one. A partial unique index allows one in-flight version per return. The filer may withdraw a version that is not yet assessed. Outside scope are officer queues.

- **Moves:** version `submitted` to `awaiting_prior` and back, and to `withdrawn`.
- **Events:** publishes `return_version_withdrawn`.
- **API:** `POST /api/v1/returns/{return}/versions/{n}/withdrawal`.
- **Reasons:** 409 `version_not_withdrawable`.
- **Done when:**
  - Given version 2 is `handed_over` and Accounting is unavailable, when version 3 is submitted, then it is `awaiting_prior` and no handoff for it exists.
  - Given Accounting recovers, when version 2 is acknowledged, then version 3 is assessed and its handoff reverses version 2, not version 1.
  - Given a waiting version, when the owner withdraws it, then it is `withdrawn` and the standing version is unchanged.
  - Given two submissions for one return at the same instant, when both commit, then one is in flight and one is waiting.
- **Proves:** J19.

### F2l · Compare two versions field by field | FIL-020, FIL-043 | Depends on F2i

Return the differences between two versions of a return: each changed box and schedule row with its pointer, both values and the money difference. Unchanged content is not listed. The same function feeds officer review (F5d). Outside scope is free-text diffing.

- **API:** `GET /api/v1/returns/{return}/versions/{n}/comparison?with=`.
- **Done when:**
  - Given versions that differ in two boxes, when compared, then exactly two entries are returned with pointers and signed differences.
  - Given a version number that does not exist, when compared, then the reply is 404.
- **Proves:** J6.

### F2m · Send an amendment to review when a pack rule says so | FIL-043, FIL-022 | Depends on F2k, F2g

Evaluate the pack's amendment review rule at submission: a decrease in tax due above a threshold, a credit above a threshold, or a named guard. When it fires, the version moves to `awaiting_approval` with a request of kind `amendment_review` that shows only the differences. Approval releases it to assessment. Rejection ends it as `rejected` and the standing version is unchanged. Otherwise the amendment goes straight through. Outside scope is risk scoring.

- **Moves:** version `submitted` to `awaiting_approval`, then `submitted` or `rejected`.
- **Events:** publishes `return_version_rejected` and `filing_rejection_notice` on rejection.
- **Done when:**
  - Given a rule that reviews decreases above 10,000.00 and an amendment that lowers tax by 12,000.00, when submitted, then it is `awaiting_approval`, no handoff exists and the taxpayer still has a receipt.
  - Given a checker approves, when processed, then the version is assessed and replaces the standing one.
  - Given a checker rejects with a reason, when processed, then the version is `rejected`, the standing version is unchanged and the owner has a rejection notice.
  - Given an amendment that raises tax, when submitted, then it goes straight through.
- **Proves:** J6, J33.

### F2n · Flag a refund claim above the pack limit | FIL-022 | Depends on F1s

When the assessed amount is a credit beyond `filing.refunds.verifyAbove`, set `refund_verify_hold` on the handoff and publish a fact for the risk and payments modules. Filing does not hold the posting and does not score risk. Outside scope are the refund itself and offsets.

- **Events:** publishes `refund_claim_flagged`.
- **Done when:**
  - Given a credit of 60,000.00 and a limit of 50,000.00, when handed over, then the handoff carries `refund_verify_hold` true and one flag event exists.
  - Given a credit of 40,000.00, when handed over, then neither is set.
- **Proves:** J6, J33.

### F2o · Answer the registry's questions from real Filing data | FIL-001 | Depends on F2b, F1u

Implement the registry's three read ports from Filing's tables, behind adapters in `internal/wiring`: outstanding returns (obligations overdue and unfiled as of a day), unposted returns (versions accepted and not yet `posted`), and draft returns. An error from Filing is an error for the caller, never an empty answer. A wiring option selects simulated or real Filing. Simulated stays the default. Outside scope is `PrepareReturns` (F2p).

- **Done when:**
  - Given real Filing selected and a taxpayer with an overdue unfiled period, when the registry's dormancy check asks, then it gets that period with its statutory and extended due dates.
  - Given a version in `handed_over`, when suspension asks for unposted returns, then the return is listed, and after acknowledgement it is not.
  - Given Filing's store is unavailable, when a port is called, then the registry operation fails closed with its existing reason.
- **Proves:** J20.

### F2p · Prepare returns up to a day when the registry asks | FIL-001 | Depends on F2o

Implement the `PrepareReturns` port: make sure obligations exist for a taxpayer's registrations up to a given day, so a reactivation or a compliance check sees every period. It is idempotent and derives through the same function as the daily run. Outside scope is deriving for registrations whose view is not ready, which is refused.

- **Done when:**
  - Given a registration whose horizon stops before the requested day, when the registry prepares returns to that day, then the missing obligations exist and a second call adds nothing.
  - Given a stale view, when called, then the port returns an error and the registry operation is refused.
- **Proves:** J20.

### F2q · Count an accepted filing as registry activity | FIL-005 | Depends on F1l

Let the registry subscribe to `return_submitted` and record it as activity for its dormancy rule, replacing the simulated seed. A nil return counts or not according to the registry's existing pack setting. The registry keeps its own small projection. It does not read Filing tables. Outside scope are other activity sources.

- **Events:** registry consumes `return_submitted`.
- **Done when:**
  - Given a taxpayer with no activity for the dormancy period, when a non-nil return is accepted and the event delivered, then the dormancy run does not mark them dormant.
  - Given the event delivered twice, when recorded, then one activity row exists.
  - Given real Filing is not selected, when the registry runs, then it behaves as before.
- **Proves:** J20.

### F2r · Check a filing receipt in public | FIL-050 | Depends on F1o

Give each receipt a status (valid or revoked) and a public verification path that returns the signed facts and status for a receipt reference and nothing else: no taxpayer name, no amounts. A receipt is revoked when its version is cancelled or rejected. Unknown references and malformed references look the same to the caller. Reuse the registry's public verification limits. Outside scope is a full verifiable credential data model beyond what the registry certificate already uses.

- **API:** `GET /api/v1/filing-receipts/{reference}/verification`.
- **Done when:**
  - Given a valid receipt, when verified without credentials, then the reply shows the return type, period, filing day, digest and `valid`.
  - Given a receipt whose version was cancelled, when verified, then the status is `revoked`.
  - Given an unknown reference, when verified, then the reply is the same 404 as for a malformed one and the attempt is rate limited.
- **Proves:** J2.

### F2s · Render the receipt as a document with a verification code | FIL-050 | Depends on F2r

Render the receipt as a PDF through the existing document path, with a QR code that encodes the public verification address. The document is built from the stored receipt, never from current data. Outside scope are branding and languages beyond the pack template.

- **Done when:**
  - Given a receipt, when its document is requested with `Accept: application/pdf`, then a PDF is returned whose QR code decodes to the verification address for that reference.
  - Given the same receipt requested twice, when compared, then the two documents are byte for byte identical.
- **Proves:** J2.

### Epic F3 · Registry lifecycle effects

Filing derives every period change itself and the registry's computed instructions are retired. Each of F3b to F3j also makes sure the registry fact it consumes carries the registration reference, the effective day and the revision, and updates `api/asyncapi.yaml` in the same pull request.

### F3a · Compare Filing's answer with the registry's instruction | FIL-001 | Depends on F1d, F0m

Subscribe to the registry's version 1 instructions (start, pause, resume, truncate, restore, year-end, stub). For each, record what the instruction says and what Filing derives from facts, and whether they agree. Add `derivation_authority`, one row per kind, all set to `instruction`. Officers can list disagreements. Nothing is applied from an instruction yet beyond what F1d already does for a start. Outside scope is switching authority.

- **Data:** `derivation_comparison`, `derivation_authority`.
- **API:** `GET /api/v1/filing-derivation-comparisons`.
- **Done when:**
  - Given a start instruction and the matching facts, when both arrive, then one comparison row says `agree`.
  - Given an instruction whose period differs from the derived one by a day, when compared, then the row says `differ` and lists both.
  - Given an instruction kind Filing does not know, when received, then it is refused as an unknown version and nothing is recorded.
- **Proves:** J10a to J10e.

### F3b · Suspend and resume filing duties | FIL-001 | Depends on F3a

On suspension, cancel obligations whose period starts on or after the suspension day and that have no accepted return. The period that contains the suspension day stays due. On resumption, restore cancelled obligations whose period ends after the resumption day and derive forward. A filed period is never cancelled. A period that was overdue before the suspension stays overdue. Taxpayer-level suspension applies to each of the taxpayer's registrations. Outside scope are deregistration and exemptions.

- **Moves:** obligation to `cancelled` with cause `suspension`, and `cancelled` to its clock state.
- **Events:** publishes `obligation_cancelled`, `obligation_restored`.
- **Done when:**
  - Given monthly VAT suspended on 10 August, when applied, then August stays due, September onward is `cancelled`, and July, already overdue, stays `overdue`.
  - Given resumption on 5 November, when applied, then November is restored with its normal due date and December onward exists.
  - Given the suspension event is delivered twice, when applied, then the result is the same.
  - Given the instruction for the same case, when compared, then the comparison says `agree`.
- **Proves:** J10a.

### F3c · Clip the final period when deregistration starts | FIL-001 | Depends on F3b

When a deregistration case opens with a cessation day, clip the obligation that contains that day to end on it, mark it final, set its due date to the case opening day plus the pack interval, remember the original end and due date, and cancel later obligations. Fail startup if Filing's interval differs from the registry's. If the final period is already filed, leave it and record that. Outside scope are closure and restoration.

- **Moves:** obligation period clipped. Later obligations to `cancelled` with cause `cessation`.
- **Events:** publishes `obligation_due_date_changed` with cause `final_period`, and `obligation_cancelled`.
- **Done when:**
  - Given monthly VAT and a cessation day of 18 September with the case opened on 20 September, when applied, then the September obligation covers 1 to 18 September, is marked final, and is due 30 days after 20 September.
  - Given October onward existed, when applied, then they are `cancelled`.
  - Given September was already filed for the full month, when applied, then it is unchanged and the obligation carries the review flag `final_period_mismatch`, visible to officers.
- **Proves:** J10b.

### F3d · Restore periods when a deregistration is withdrawn or rejected | FIL-001 | Depends on F3c

Undo F3c from Filing's own record: restore the clipped obligation's original end and due date, clear the final mark, and restore the later obligations to their clock state. If a final return was already filed for the clipped period, keep it and set the review flag `final_period_mismatch` on the obligation, because the period it covers is now shorter than the restored one. Outside scope is correcting that return, which is an ordinary amendment.

- **Moves:** obligation `cancelled` to its clock state. Period end restored.
- **Events:** publishes `obligation_restored`, `obligation_due_date_changed`.
- **Done when:**
  - Given the case in F3c is withdrawn, when applied, then September again covers the whole month with its statutory due date and October onward is restored.
  - Given the same restore delivered twice, when applied, then nothing changes the second time.
  - Given a final return was filed for 1 to 18 September, when the case is rejected, then the return stands, the obligation covers the full month, and the review flag is set.
- **Proves:** J10b.

### F3e · Close filing duties when a registration or taxpayer ends | FIL-001 | Depends on F3c

On closure of a registration, deregistration of a taxpayer or a recorded death, make earlier cancellations final and cancel anything that starts after the end day. Obligations that fell due before the end day stay due. A closed registration derives nothing further. Outside scope are estates and successor taxpayers.

- **Moves:** obligation to `cancelled` with cause `closure`, final.
- **Done when:**
  - Given a VAT registration closed on 30 September with August unfiled, when applied, then August stays `overdue` and nothing after September exists as due.
  - Given a closed registration, when the daily horizon run fires, then it creates nothing for it.
  - Given a taxpayer with two registrations is deregistered, when applied, then both are closed in Filing.
- **Proves:** J10b.

### F3f · Change filing frequency from an effective day | FIL-001 | Depends on F3b, F0n

On an approved frequency change, cancel unfiled obligations that start on or after the effective start and derive periods under the new cadence from that day. Answer the registry's `OpenedThrough` port from real obligations, so the registry's choice of effective start and Filing's periods cannot overlap or leave a gap. Filed periods stay. Outside scope are frequency changes for income types.

- **Moves:** obligation to `cancelled` with cause `frequency`. New obligations created.
- **Done when:**
  - Given monthly VAT with periods opened through August and a change to quarterly from 1 October, when applied, then September stays monthly, and the next obligation covers October to December.
  - Given the days from the old cadence's last period to the new cadence's first, when listed, then every day is covered once.
  - Given a reversion to monthly approved later, when applied, then periods return to monthly from its effective start.
- **Proves:** J10c.

### F3g · Derive back periods for a compulsory registration | FIL-001 | Depends on F3a

When a registration becomes active with a statutory start in the past, derive every period from that start. Each back period is open at once, and its due date is the later of its statutory due date and the day Filing learned of the registration plus the pack grace days. The statutory due date is kept for the lateness facts. Outside scope are penalties for the back periods.

- **Done when:**
  - Given compulsory VAT recorded on 10 October with a statutory start of 1 July and 30 grace days, when derived, then July, August and September exist as `open` and are due 9 November.
  - Given the same registration, when the October period is derived, then it has its normal due date.
  - Given the instruction's back periods, when compared, then the comparison says `agree`.
- **Proves:** J10d.

### F3h · Define the annual income tax return | FIL-006, FIL-027 | Depends on F1h

Add the `bracket` formula kind (progressive bands from a dated pack table, each slice rounded once) and an `income_annual` return type and form for the reference pack, due a pack number of months after the period end. Obligations for annual income tax follow the taxpayer's fiscal year end from the view. Outside scope are credits, losses carried forward and provisional tax.

- **Done when:**
  - Given bands of 0 percent to 50,000.00, 18 percent to 150,000.00 and 30 percent above, when taxable income is 200,000.00, then tax is exactly 33,000.00.
  - Given taxable income on a band edge, when computed, then the lower band applies up to and including the edge as the pack table states.
  - Given an income registration with a 31 March year end, when derived, then its obligation covers 1 April to 31 March and is due by the pack rule.
- **Proves:** J26, J17.

### F3i · Apply a year-end change with its transitional period | FIL-027 | Depends on F3h, F3a

On an approved year-end change, replace unfiled income obligations that overlap the change with one transitional obligation from the old year start to the new year end, then derive normal years after it. The registry already refuses a transitional period above the pack cap, and Filing refuses to derive one too, so a contract fault cannot create it. A year that is already filed stays. Outside scope is splitting a long period (Q5).

- **Moves:** obligation to `cancelled` with cause `year_end`. Transitional obligation created.
- **Done when:**
  - Given a year end moving from 31 December to 31 March effective next year, when applied, then one obligation covers 1 January to 31 March of the following year (15 months) and the next covers a normal year.
  - Given a fact that would produce a 20 month period, when received, then Filing refuses it, marks the view stale and records a dead letter.
  - Given the registry's stub instruction, when compared, then the comparison says `agree`.
- **Proves:** J10e.

### F3j · Honour exemptions and dormancy | FIL-001, FIL-005 | Depends on F3b

Cancel obligations inside an exemption window and restore them when the exemption is suspended or ends. For a dormant taxpayer, follow the pack: either keep filing duties, or waive nil-eligible obligations while dormancy lasts. A reactivation derives forward from its day. Outside scope are the registry's own dormancy rules.

- **Moves:** obligation to `cancelled` with cause `exemption`, or to `waived` with cause `dormant`.
- **Done when:**
  - Given an accredited exemption from 1 March, when applied, then obligations from March are `cancelled`, and when the exemption is suspended on 1 June they are restored from June.
  - Given a pack that waives nil duty for dormant taxpayers, when a taxpayer becomes dormant, then open nil-eligible obligations are `waived` and no reminders are sent.
  - Given the taxpayer is reactivated, when applied, then new obligations are derived from the reactivation day.
- **Proves:** J20 (dormancy); exemptions package tests.

### F3k · Follow office and segment changes | FIL-003 | Depends on F1b

Update the view's office and segment from assignment, transfer and segmentation events, so staff scope on Filing reads and decisions follows the registry. Open requests keep the office they were proposed in, and the work list shows them to both offices until decided. Outside scope is moving paper batches.

- **Done when:**
  - Given a taxpayer transferred from office A to office B, when the event is applied, then a checker at B can read the obligations and a checker at A gets 404.
  - Given an extension request proposed at A before the transfer, when listed, then both offices see it and either may decide it.
  - Given a segment change to large, when applied, then segment-based rules (escalation day, electronic filing) use the new segment from that day.
- **Proves:** J21 (scoped reads); office transfer package tests.

### F3l · Prove the registry's gates against real Filing | FIL-001 | Depends on F2o, F2p, F3b

With real Filing selected, run the registry's suspension, deregistration, transfer and reactivation rules against real obligations and returns. Fix any difference between the simulation's answers and Filing's, in Filing's adapter. This item adds no feature. It closes the gap between the two. Outside scope is removing the simulation.

- **Done when:**
  - Given a taxpayer with a version in `handed_over`, when suspension is attempted, then the registry refuses with `unposted_return` exactly as it does against the simulation.
  - Given an overdue unfiled period, when a transfer is attempted, then it is refused with `overdue_unfiled_period`.
  - Given every return posted and nothing overdue, when deregistration clearance runs, then it passes.
- **Proves:** J20.

### F3m · Switch each instruction kind to facts | FIL-001 | Depends on F3c, F3d, F3f, F3g, F3i

For each instruction kind, once its comparison rows agree across the full test suite, set its authority to `fact`. From then Filing ignores that kind's instruction except to compare, and a disagreement is an officer-visible finding, not a change. A startup check refuses a production configuration where real Filing is selected and any kind is still on `instruction`. Outside scope is removing the instruction messages from the registry.

- **Done when:**
  - Given every kind on `fact`, when J10 runs, then every period matches what the instructions say and no comparison row says `differ`.
  - Given a kind left on `instruction` with real Filing selected, when the service starts in production mode, then it refuses to start and names the kind.
- **Proves:** J10a to J10e.

### F3n · Make real Filing the default and retire the simulation from production | FIL-001 | Depends on F3m, F3l, F3e, F3j

Make real Filing the default wiring. Keep the in-memory simulation as a test double for registry unit tests. Remove the simulated consumers from production wiring and drop their four tables with a migration. The registry keeps publishing version 1 instructions until a later registry item retires them. Outside scope are the registry's own four tables.

- **Done when:**
  - Given the default configuration, when the service starts, then the registry's ports are answered by real Filing and the full journey suite passes.
  - Given the migrations, when applied, then `year_end_filing_instruction`, `filing_registration_start`, `filing_back_period` and `filing_schedule_projection` no longer exist.
  - Given the registry unit suite, when run, then it still uses the in-memory double and passes.
- **Proves:** J10a to J10e; existing registry journey suite unchanged.
### Epic F4 · Agents, bulk filing and more forms

Mandated agents, the bulk channel, payroll with schedules, annual income tax and post-filing checks.

### F4a · Publish mandate facts with their scope | FIL-008 | Depends on nothing

Make the registry's mandate events carry what a consumer needs to keep its own copy: mandate reference, representative and client taxpayer references, the representative's principal, actions, tax types, valid from and until, and state. Cover acceptance, end, expiry, revocation, renunciation, withdrawal and role suspension, closure and reinstatement. Update `api/asyncapi.yaml`. Outside scope is any change to mandate rules.

- **Done when:**
  - Given an accepted mandate for VAT filing valid for a year, when its event is read, then it carries the scope and both dates.
  - Given a representative role suspended, when its event is read, then it names the representative so a consumer can suspend every mandate they hold.
  - Given the catalogue coverage test, when run, then every mandate action is listed with its schema.
- **Proves:** no journey of its own. First used by J9.

### F4b · Keep a mandate view in Filing | FIL-008 | Depends on F4a, F1a

Subscribe to mandate events and keep Filing's own view with scope rows. Add the generic `file_return` action and `request_extension` and `read_obligations` to the pack's mandate actions, with `file_vat_return` accepted as `file_return` limited to VAT. Bootstrap existing mandates through the snapshot path of ADR 0002. Outside scope is using the view.

- **Data:** `mandate_view`, `mandate_view_scope`.
- **Done when:**
  - Given an accepted mandate, when its event is delivered twice, then the view holds one mandate with its scope.
  - Given a revocation, when delivered, then the view shows the mandate ended from that instant.
  - Given a mandate with the old `file_vat_return` action, when loaded, then it grants `file_return` for VAT only.
- **Proves:** no journey of its own. First used by J9.

### F4c · Let a mandated agent act for a client | FIL-008 | Depends on F4b, F1y, F2i, F2f

Allow an agent to list obligations, open and save drafts, submit, file nil returns, amend and request extensions for a client when a mandate covers the action, the tax type and today. Record both the agent and the client on the version. A client the agent has no mandate for looks like a taxpayer that does not exist. A missing action or tax type on an existing mandate is refused with a reason. The mandate is checked at the moment of each command. Outside scope is bulk filing.

- **Reasons:** 403 `mandate_scope_missing`.
- **Done when:**
  - Given a mandate for VAT filing, when the agent submits the client's VAT return, then the version records the agent as submitter and the client as the taxpayer.
  - Given the same mandate, when the agent opens the client's payroll return, then the reply is 403 `mandate_scope_missing`.
  - Given a mandate that expired yesterday, when the agent submits, then the reply is 403 `mandate_scope_missing` and the draft is kept.
  - Given no mandate at all, when the agent lists the client's obligations, then the reply is 404.
- **Proves:** J9.

### F4d · Accept a bulk filing batch | FIL-008, FIL-007 | Depends on F4c, F0d

Accept a batch of returns from an agent and answer 202 with a status link. The idempotency key is required. A claimed job processes items one by one through the same submission function as a single return. One item's failure never fails another. Each item has its own derived idempotency key, so a resumed job cannot file twice. Outside scope are files (F4g) and schedules.

- **Data:** `submission_batch`, `submission_batch_item`.
- **API:** `POST /api/v1/return-submission-batches`, `GET /api/v1/return-submission-batches/{batch}`.
- **Reasons:** 422 `batch_empty`, `batch_too_large`.
- **Done when:**
  - Given ten items of which two are for clients with no mandate, when processed, then eight returns are filed and the batch shows eight accepted and two refused.
  - Given the job is stopped after five items, when it resumes, then the remaining five are processed and none is filed twice.
  - Given a batch above the pack limit, when sent, then the reply is 422 `batch_too_large` and nothing is stored.
  - Given the same batch sent again with the same key, when received, then the original batch reference is returned.
- **Proves:** J9.

### F4e · Report each batch item's outcome | FIL-008 | Depends on F4d

List a batch's items with position, client, return type, period, outcome and, for a refusal, the same reason and field issues a single submission would give. Accepted items link to their return and receipt. Outside scope is a downloadable file.

- **API:** `GET /api/v1/return-submission-batches/{batch}/items`.
- **Reasons:** 409 `batch_not_complete` when a complete result is required and items are pending.
- **Done when:**
  - Given the batch in F4d, when its items are listed, then the two refused items show `mandate_scope_missing` and the eight accepted ones show their receipt references.
  - Given an item that failed validation, when listed, then its issues carry the same pointers and reasons as the validation endpoint.
  - Given another agent, when they read the batch, then the reply is 404.
- **Proves:** J9.

### F4f · Enforce allowed channels and mandatory electronic filing | FIL-007, FIL-009 | Depends on F1l

Record the channel on every version (`api`, `portal`, `upload`, `bulk`, `counter`). Refuse a channel the form does not allow. Refuse the counter channel for a segment the pack names as mandatory electronic, unless a waiver exists (F7q). Until paper exists the counter refusal is tested at the service level. Outside scope is USSD.

- **Reasons:** 409 `channel_not_allowed`, `electronic_filing_required`.
- **Done when:**
  - Given a form that allows `api` and `bulk` only, when an upload is attempted, then the reply is 409 `channel_not_allowed`.
  - Given a large-segment taxpayer and a pack that makes electronic filing mandatory for that segment, when a counter receipt is attempted, then it is refused with `electronic_filing_required`.
- **Proves:** J38.

### F4g · Fill a draft from a file and prove channels agree | FIL-007 | Depends on F4f

Import a JSON or CSV file into the draft through the same shape checks as a direct save, with issues reported per row and column. The file's size is capped by the pack. Add a test that files the same content through the API, an import and a bulk item and compares digest, validation result and assessment. Outside scope are XLSX, XML and iXBRL.

- **API:** `POST /api/v1/returns/{return}/draft-imports`.
- **Reasons:** 422 `file_format`, `file_too_large`, `row_malformed`.
- **Done when:**
  - Given a CSV with one malformed row, when imported, then the reply is 422 naming the row and column and the draft is unchanged.
  - Given the same content filed three ways, when compared, then the three versions have the same digest and the same assessed amount.
  - Given a file above the pack size, when sent, then the reply is 422 `file_too_large`.
- **Proves:** J9, J27.

### F4h · Add the monthly payroll return | FIL-006, FIL-039 | Depends on F1h

Add a `paye_monthly` return type and form for the reference pack: totals of remuneration and tax withheld, with the same computation and validation kinds as VAT. Obligations derive from payroll registrations. The schedule of employees comes in F4i. Outside scope is the annual reconciliation.

- **Done when:**
  - Given an active payroll registration, when derived, then monthly obligations exist with the pack due date.
  - Given a payroll return with tax withheld of 12,000.00, when submitted and acknowledged, then a liability of 12,000.00 is posted to the payroll registration's account.
- **Proves:** J25.

### F4i · Add schedules of rows to a return | FIL-039 | Depends on F4h

Let a form declare schedules: typed columns, a row key, a row limit, row-level rules and rules that tie schedule totals to boxes. Rows are stored one per row and are part of the canonical content and digest in row order. Add an employee schedule to `paye_monthly` whose withheld total must equal the box. Outside scope are uploads and TIN checks.

- **Data:** `return_schedule_row`.
- **Reasons:** 422 `schedule_row_limit`, `schedule_sum_mismatch`, `duplicate_row_key`.
- **Done when:**
  - Given three employee rows totalling 12,000.00 and a box of 12,500.00, when validated, then one blocking issue with `schedule_sum_mismatch` names the box.
  - Given two rows with the same employee key, when validated, then the second row is named with `duplicate_row_key`.
  - Given a submitted version, when its rows are read, then they are in row order and a change of order changes the digest.
- **Proves:** J25.

### F4j · Upload a large schedule in the background | FIL-039 | Depends on F4i, F0d

Accept a schedule file for a draft and answer 202 with a status link. A claimed job stages and validates rows in pages, reports progress and row issues, and attaches the rows to the draft only when the whole file is clean. Submission is refused while an upload runs. Outside scope are formats beyond CSV and JSON.

- **Data:** `schedule_upload`, `schedule_upload_row`.
- **API:** `POST /api/v1/returns/{return}/schedule-uploads`, `GET /api/v1/schedule-uploads/{upload}`.
- **Reasons:** 409 `upload_in_progress`. 422 `file_format`, `file_too_large`, `schedule_row_limit`.
- **Done when:**
  - Given a file of 5,000 clean rows, when uploaded, then the status moves to complete and the draft holds 5,000 rows.
  - Given a file with errors in rows 17 and 2,301, when processed, then both are reported with row numbers and the draft is unchanged.
  - Given the job is stopped mid-file, when it resumes, then no row is duplicated.
  - Given an upload still running, when the return is submitted, then the reply is 409 `upload_in_progress`.
- **Proves:** J25.

### F4k · Run post-filing checks as findings | FIL-010 | Depends on F1p, F0d

Run tier 3 rules on accepted versions from a claimed job with a cutoff. A finding never blocks or changes the return. Each rule says whether its finding is visible to the taxpayer or only to officers. A taxpayer never sees an officer-only finding. Outside scope are third-party data matches.

- **Data:** `post_filing_finding`.
- **Events:** publishes `return_finding_recorded`.
- **Done when:**
  - Given a tier 3 rule comparing this period's sales with the average of the last three, when a return trips it, then one finding exists and the return's state is unchanged.
  - Given an officer-only finding, when the owner reads the return, then the finding is absent, and when an officer reads it, it is present.
  - Given the job runs twice over the same versions, when it finishes, then no finding is duplicated.
- **Proves:** J25.

### F4l · Check employee TINs on a payroll schedule | FIL-039 | Depends on F4i

Check each employee TIN's format against the pack as a blocking row rule. After filing, check existence in bulk through a registry port that answers only "known or not" for a list of TINs, and record unknown ones as taxpayer-visible findings. The check is not on the submission path and never calls the registry while a return is being accepted. Outside scope are name matches.

- **Reasons:** 422 `tin_format` at the row's TIN column.
- **Done when:**
  - Given a row whose TIN fails the pack format, when validated, then that row and column are named with `tin_format`.
  - Given a well-formed TIN the registry does not know, when the post-filing check runs, then a finding names the row and the return stays filed.
  - Given the registry port is unavailable, when the check runs, then it retries later and records nothing wrong.
- **Proves:** J25.

### F4m · Reconcile annual payroll against the months | FIL-039 | Depends on F4i, F3h

Add a `paye_annual` reconciliation return type and form. Its tier 3 rule compares the annual totals with the sum of the standing monthly versions for the same year and records a difference as a finding. A missing month is named. Outside scope are employee certificates.

- **Done when:**
  - Given twelve monthly returns totalling 144,000.00 withheld and a reconciliation that declares 150,000.00, when checked, then a finding shows the difference of 6,000.00.
  - Given one month unfiled, when checked, then the finding names that month.
  - Given a monthly return amended after the reconciliation, when the check runs again, then it uses the standing version.
- **Proves:** J25.

### F4n · File and assess annual income tax | FIL-006, FIL-036 | Depends on F3h, F1u

Carry the `income_annual` form through the full path: draft, validation, submission, assessment with the bracket table in force for the period, handoff and posting. The assessment pins the band rows it used. Outside scope are provisional payments and credits.

- **Done when:**
  - Given taxable income of 200,000.00 and the reference bands, when filed and acknowledged, then a liability of 33,000.00 is posted to the income tax registration's account.
  - Given the bands change in a later pack edition, when the earlier assessment is replayed, then it still gives 33,000.00.
- **Proves:** J26, J17.

### F4o · Detect a run of nil returns | FIL-005 | Depends on F1y

After each nil return is accepted, count the consecutive nil standing versions for the registration. When the count reaches the form's pack threshold, publish a fact once for that run. A non-nil return, or an amendment that makes a period non-nil, resets the count. Filing takes no other action. Outside scope is the risk response.

- **Events:** publishes `chronic_nil_detected`.
- **Done when:**
  - Given a threshold of six and five earlier nil returns, when a sixth is accepted, then one event names the registration and the six periods.
  - Given a seventh nil return, when accepted, then no second event is published for the same run.
  - Given a non-nil return and then six more nil returns, when the sixth is accepted, then a new event is published.
- **Proves:** J34.

### Epic F5 · Officer lifecycle

Everything an officer decides goes through the request record of F2f and F2g, with a second person.

### F5a · Give officers one work list | FIL-043, FIL-045 | Depends on F2g

List open requests for the caller's office and segment: kind, subject, age, proposer, and whether the caller may decide it. Filter by kind. A request the caller proposed is listed and marked as not theirs to decide. Outside scope are assignment and claiming.

- **API:** `GET /api/v1/filing-work?kind=`.
- **Done when:**
  - Given three open requests in office A and one in office B, when a checker at A lists, then they see three.
  - Given a request the caller proposed, when listed, then it is marked `may_decide: false` with reason `separation_of_duties`.
  - Given an applicant, when they list, then the reply is 403 `role_missing`.
- **Proves:** J11, J12, J28 (work-list package tests; no dedicated journey).

### F5b · Show and clear review flags and stalled handoffs | FIL-040, FIL-001 | Depends on F5a, F1x, F3d

Add to the work list the things that are not requests: refused handoffs and handoffs waiting longer than the pack threshold, and obligations and returns that carry a review flag. Let an officer clear a flag with a reason, optionally naming a linked return. The clearance is a history row. A flag also clears when a new version of the return stands. Outside scope are new kinds of flag.

- **API:** `POST /api/v1/obligations/{obligation}/review-clearances`, `POST /api/v1/returns/{return}/review-clearances`.
- **Reasons:** 422 `reason_required`. 409 `invalid_state` when nothing is flagged.
- **Done when:**
  - Given a refused handoff, when a supervisor lists kind `handoff`, then it appears with its reason and age.
  - Given an obligation flagged `final_period_mismatch`, when an officer clears it with a reason, then it leaves the list and the history names the officer.
  - Given the taxpayer amends the flagged return, when the new version stands, then the flag is cleared without an officer.
- **Proves:** J11, J12, J28 (work-list package tests; no dedicated journey).

### F5c · Propose an officer revision | FIL-043 | Depends on F5a, F2i

Let an officer propose changed content for a filed return as a request of kind `officer_revision`, with a reason. The request stores the proposed content and the standing version's number and revision. Proposing changes nothing on the return. Outside scope is the decision.

- **API:** `POST /api/v1/returns/{return}/revision-requests`.
- **Reasons:** 422 `reason_required`. 409 `nothing_changed`, `request_already_open`, `version_in_flight`.
- **Done when:**
  - Given a posted return, when a maker proposes a revision of one box with a reason, then a request exists and the return is unchanged.
  - Given proposed content equal to the standing version, when sent, then the reply is 409 `nothing_changed`.
  - Given a revision already open for the return, when another is proposed, then the reply is 409 `request_already_open`.
- **Proves:** J29.

### F5d · Decide a revision on its differences only | FIL-043 | Depends on F5c, F2l

Show the approver only what differs between the standing version and the proposal, using the comparison of F2l. On approval, create a version of kind `officer_revision` and send it through assessment and supersession. If the standing version changed since the proposal, refuse. Notify the taxpayer with the differences. Outside scope are objections.

- **Events:** publishes `filing_revision_notice`.
- **Reasons:** 409 `request_changed`.
- **Done when:**
  - Given a proposed revision, when a checker reads the request, then only the changed boxes are shown with both values.
  - Given approval, when processed, then a new version of kind `officer_revision` stands after acknowledgement and the owner has a revision notice listing the changes.
  - Given the taxpayer amended the return after the proposal, when approval is attempted, then the reply is 409 `request_changed`.
- **Proves:** J29.

### F5e · Ask to cancel a return version | FIL-045 | Depends on F5a

Let an officer, or the taxpayer through an officer, ask to cancel the standing version with a reason. Deemed versions and officer revisions cannot be cancelled this way. A version still being processed cannot be cancelled. Outside scope is the effect.

- **API:** `POST /api/v1/returns/{return}/cancellation-requests`.
- **Reasons:** 422 `reason_required`. 409 `authority_initiated_not_cancellable`, `version_in_flight`, `request_already_open`.
- **Done when:**
  - Given a posted taxpayer version, when a maker asks to cancel it with a reason, then a request exists and nothing else changes.
  - Given a standing deemed version, when cancellation is asked, then the reply is 409 `authority_initiated_not_cancellable`.
  - Given a version in `handed_over`, when cancellation is asked, then the reply is 409 `version_in_flight`.
- **Proves:** J12.

### F5f · Cancel a version and restore the one before it | FIL-042, FIL-045 | Depends on F5e, F2j

On approval, in one transaction: reverse the standing version and, if another version stood before it, post that one again under a new business reference and point to it. If none stood before, the pointer becomes empty and the obligation returns to its clock state. The receipt of the cancelled version is revoked. No old row is rewritten. Outside scope is restoring a cancelled deemed version.

- **Moves:** standing pointer back. Obligation `filed` to its clock state when nothing stands.
- **Events:** publishes `liability_handoff_requested` with cause `cancel`, `return_cancelled`, `filing_cancellation_notice`.
- **Done when:**
  - Given version 1 at 42,500.00 replaced by version 2 at 38,000.00, when version 2 is cancelled and the handoff acknowledged, then the journal nets to 42,500.00, the standing version is 1 and version 2's receipt verifies as `revoked`.
  - Given a return with only version 1, when it is cancelled, then nothing stands, the journal nets to zero, and the obligation is `overdue` if its due date has passed.
  - Given the handoff is delivered twice, when received, then the journal is unchanged after the first.
- **Proves:** J12.

### F5g · Correct arithmetic as a new version | FIL-037 | Depends on F2j, F1h

Activate the `auto_correct` mode of `equals_computed`. A form may say that a declared total which differs from the computed one by no more than a tolerance is accepted and corrected, not refused. At assessment, create a version of kind `auto_correction` whose content carries the computed values, record one correction item per changed line, mark the submitted version `replaced`, and assess the new one. The submitted content is never changed. A difference above the tolerance is a blocking issue for a digital return and a rejection review for a captured one (F7l). Add the mode to `vat_monthly` with a tolerance of 1.00. Outside scope are corrections to non-arithmetic content.

- **Data:** `correction_item`.
- **Moves:** version `submitted` to `replaced`.
- **Done when:**
  - Given a return whose total is wrong by 0.50 with a tolerance of 1.00, when submitted and assessed, then version 2 of kind `auto_correction` stands with the computed total and version 1 is `replaced` with its content intact.
  - Given a difference of 500.00, when submitted through the API, then the reply is 422 with the rule's reason and nothing is stored.
  - Given a correction, when the correction items are read, then each shows the pointer, the submitted value, the corrected value and the difference.
  - Given an amendment that is auto-corrected while version 1 stands, when handed over, then the handoff reverses version 1 and posts the corrected version.
- **Proves:** J30.

### F5h · Tell the taxpayer what was corrected | FIL-037 | Depends on F5g, F1w

Serve the correction items of a version and attach them to the assessment notice as an appendix. The appendix is released with the notice, after acknowledgement. Outside scope is an objection path.

- **API:** `GET /api/v1/returns/{return}/versions/{n}/corrections`.
- **Events:** publishes `filing_correction_appendix`.
- **Done when:**
  - Given an auto-corrected return that is acknowledged, when the owner's notices are read, then the assessment notice carries an appendix listing each corrected line.
  - Given a version with no corrections, when its corrections are read, then the list is empty and no appendix is sent.
- **Proves:** J30.

### F5i · Copy a return to another period of the same taxpayer | FIL-046 | Depends on F5f

Let an officer ask to move a return filed for the wrong period: a request of kind `reattribution` naming a target obligation of the same taxpayer and return type. On approval, in one transaction, the source version is cancelled as in F5f and a version of kind `copy` with the same content is created on the target obligation and assessed under the target period's form and rates. The filing day of the copy is the original filing day. Outside scope is another taxpayer.

- **API:** `POST /api/v1/returns/{return}/reattribution-requests`.
- **Reasons:** 409 `target_not_same_taxpayer`, `target_obligation_missing`, `return_already_filed` (target), `version_in_flight`.
- **Done when:**
  - Given a return filed for July that belongs to June, when re-attribution to June is approved, then July has no standing version, June has a version of kind `copy` with the original filing day, and the journal shows July reversed and June posted.
  - Given a target obligation of another taxpayer, when proposed, then the reply is 409 `target_not_same_taxpayer`.
  - Given June already has a return, when proposed, then the reply is 409 `return_already_filed`.
- **Proves:** J31.

### F5j · Handle a return filed under the wrong taxpayer | FIL-046 | Depends on F5f, F5b

Give the cancellation request a reason category `wrong_taxpayer`. On approval the version is cancelled and the return carries the review flag `recapture_pending`, so the work list shows it until the return is filed under the right taxpayer and an officer clears the flag naming that return. No content is copied across taxpayers by the system. Outside scope is automatic re-capture.

- **Done when:**
  - Given a counter return received under the wrong TIN, when cancellation with category `wrong_taxpayer` is approved, then the version is cancelled and the return is flagged `recapture_pending` on the work list.
  - Given the right taxpayer's return is then captured, when an officer clears the flag naming it, then the flag is gone and both histories name each other.
- **Proves:** J31.

### F5k · Propose a group extension | FIL-044 | Depends on F2g

Let an officer propose one extension for many taxpayers: a return type, a period, a new due date, a reason and a list of TINs up to a pack limit. On proposal, record each member's eligibility with a reason (no obligation, already filed, cancelled, already at its limit, outside the proposer's scope). Outside scope is the decision.

- **Data:** `group_extension_member`.
- **API:** `POST /api/v1/group-extension-requests`, `GET /api/v1/filing-requests/{request}/members`.
- **Reasons:** 422 `member_list_empty`, `member_list_too_large`, `reason_required`.
- **Done when:**
  - Given ten TINs of which one has already filed and one has no such obligation, when proposed, then the request lists eight eligible members and two ineligible with reasons.
  - Given a list above the pack limit, when proposed, then the reply is 422 `member_list_too_large`.
- **Proves:** J32.

### F5l · Decide a group extension for every eligible member together | FIL-044 | Depends on F5k

On approval, re-check each member, then move the due date of every eligible obligation in one transaction with one extension row and one event each. Members that became ineligible since the proposal are skipped with a recorded reason. If any eligible member fails to update, none does. Outside scope are groups above the pack limit, which need several requests.

- **Events:** publishes `obligation_due_date_changed` per member and `filing_extension_decision` per taxpayer.
- **Done when:**
  - Given eight eligible members, when a supervisor approves, then all eight due dates move and each owner has a decision notice.
  - Given one member filed between proposal and approval, when approved, then seven move and the eighth is recorded as skipped.
  - Given a database failure on the fifth member, when the transaction aborts, then no due date moved and the request is still `proposed`.
- **Proves:** J32.

### F5m · Waive a filing duty | FIL-045 | Depends on F2g

Add request kind `waiver` for an obligation that should never have been due and that no registry fact removes. On approval the obligation becomes `waived`, reminders and escalation stop, and the taxpayer is told. A filed obligation cannot be waived. Outside scope is restoring a waived obligation, which needs a new decision.

- **Moves:** obligation to `waived`.
- **Events:** publishes `obligation_waived`.
- **API:** `POST /api/v1/obligations/{obligation}/waiver-requests`.
- **Reasons:** 409 `obligation_already_filed`, `request_already_open`. 422 `reason_required`.
- **Done when:**
  - Given an overdue obligation, when a waiver is approved by a second person, then it is `waived` and the next reminder run sends nothing.
  - Given a filed obligation, when a waiver is proposed, then the reply is 409 `obligation_already_filed`.
- **Proves:** no journey of its own (package tests).
### Epic F6 · Non-filers, deemed assessments and reporting

What happens when nobody files, and how filing performance is measured.

### F6a · Escalate long-overdue obligations | FIL-017, FIL-018, FIL-049 | Depends on F2b

Add the daily escalation stage. An overdue obligation that reaches the pack's escalation day for its tax type and segment (90 days by default in the reference pack, so the run on day 91 acts) becomes `escalated` and an event is published. An extension or a filed return stops it. Outside scope is the case request.

- **Moves:** obligation `overdue` to `escalated`.
- **Events:** publishes `obligation_escalated`.
- **Done when:**
  - Given an obligation 90 days overdue, when the run fires on day 91, then it is `escalated` with one history row and one event.
  - Given a pack that sets 30 days for the large segment, when a large-segment obligation is 31 days overdue, then it is escalated and a small-segment one is not.
  - Given a return accepted on day 90, when the run fires, then nothing is escalated.
- **Proves:** J13.

### F6b · Publish the enforcement and relief contract | FIL-049 | Depends on F0g, F0f

Add `non_filer_case_requested` version 1 to Filing's catalogue, and `relief_hold_placed` and `relief_hold_lifted` version 1 as consumed messages from `urn:civiclevy:enforcement` (section 4.4), with fixtures and contract tests. Add `internal/simulated/enforcement` with its own outbox source: it records case requests once per request reference and can place and lift holds from the test harness. Outside scope is any case handling.

- **Done when:**
  - Given a case request delivered twice, when received by the simulated receiver, then it holds one request.
  - Given the fixtures, when built and read by the real builder and reader, then they agree field by field.
  - Given a version 99 hold message, when read, then it is refused as an unknown version.
- **Proves:** no journey of its own (contract tests). First used by J13.

### F6c · Keep a view of relief holds and know when it is fresh | FIL-049 | Depends on F6b, F1a

Consume hold events into Filing's own view. Keep a checkpoint per source: the time of the last event or heartbeat applied. The view is fresh when the checkpoint is within a pack tolerance of the run's cutoff. Filing never calls the relief owner during a run. Outside scope is what a hold means for collection.

- **Data:** `relief_hold_view`, `source_checkpoint`.
- **Done when:**
  - Given a hold placed and later lifted, when both events are applied, then the view shows the hold with both instants.
  - Given no event or heartbeat for longer than the tolerance, when freshness is asked, then the answer is "not fresh".
  - Given a hold event delivered twice, when applied, then one row exists.
- **Proves:** J13.

### F6d · Ask Enforcement to open a non-filer case | FIL-018, FIL-049 | Depends on F6a, F6c

Add the daily case stage. For each newly escalated obligation, publish one case request, either per period or consolidated per registration as the pack says. A unique scope key makes a rerun harmless. If a relief hold is active, the request is still published with `collection_actions_blocked` true, because a hold pauses collection and not the duty to file. If the hold view is not fresh, skip the taxpayer, record the skip with a reason, count it as a metric, and try again on the next run. Outside scope is the case itself.

- **Data:** `non_filer_case_request`, `non_filer_case_request_obligation`, `relief_check_skip`.
- **Events:** publishes `non_filer_case_requested`.
- **Done when:**
  - Given an escalated VAT obligation under an active relief hold, when the run fires, then one request exists with `collection_actions_blocked` true.
  - Given the hold view is not fresh, when the run fires, then no request is published, one skip row exists, and the next run with a fresh view publishes it.
  - Given the run fires twice on the same day, when the second finishes, then still one request exists.
  - Given consolidated granularity and three escalated periods, when the run fires, then one request lists all three.
- **Proves:** J13.

### F6e · Draft a deemed assessment from the prior period | FIL-018, FIL-048 | Depends on F6a, F2g

Add the `enforcement_officer` and `enforcement_manager` roles. For an overdue or escalated obligation of a pack-eligible return type with no accepted return, show the baseline (the standing version of the prior period, or of the last period of the prior year for a first period) and let an enforcement officer save a draft request of kind `deemed_assessment` with estimated content and a basis. Sending it moves it to `proposed`. The engine values the estimate with the same formulas. Outside scope is the decision.

- **Data:** `deemed_assessment`.
- **Moves:** request created `draft`, `draft` to `proposed`.
- **API:** `GET /api/v1/obligations/{obligation}/deemed-baseline`, `POST /api/v1/deemed-assessments`, `PUT /api/v1/deemed-assessments/{id}`, `POST /api/v1/deemed-assessments/{id}/submission`.
- **Reasons:** 409 `deemed_not_eligible`, `actual_return_exists`, `request_already_open`. 422 `estimate_basis_required`.
- **Done when:**
  - Given an escalated VAT obligation and a posted prior period, when the officer reads the baseline, then the prior period's standing content is returned.
  - Given no prior period and no reasoned manual estimate, when the draft is sent, then the reply is 422 `estimate_basis_required`.
  - Given a return type the pack does not make eligible, when a draft is created, then the reply is 409 `deemed_not_eligible`.
  - Given an obligation that is only 10 days overdue and not escalated, when a draft is created, then it is accepted, because the pack sets eligibility and not the escalation day.
- **Proves:** J13.

### F6f · Decide a deemed assessment | FIL-048 | Depends on F6e, F2j

An enforcement manager approves, sends back or rejects. On approval a version of kind `deemed` is created on the obligation's return, assessed and handed over like any other, and the taxpayer is told. The obligation stays overdue or escalated: a deemed assessment does not discharge the duty to file. A send back returns it to the officer for a new estimate. Outside scope is replacement by an actual return.

- **Moves:** request `proposed` to `approved`, `sent_back` or `rejected`.
- **Events:** publishes `deemed_assessment_approved`, `filing_deemed_assessment_notice` after acknowledgement.
- **Done when:**
  - Given a proposed deemed assessment of 50,000.00, when a manager approves and Accounting acknowledges, then a `deemed` version stands, a liability of 50,000.00 is posted, the obligation is still `escalated` and the owner has a notice.
  - Given the officer who drafted it, when they try to approve, then the reply is 403 `separation_of_duties`.
  - Given a send back with comments, when the officer changes the estimate and resends, then earlier votes no longer count.
- **Proves:** J13.

### F6g · Reject a pending deemed assessment when the taxpayer files | FIL-048 | Depends on F6f

In the transaction that accepts an actual return, move any open deemed assessment request for that obligation to `auto_rejected`. Approval takes the same lock, so exactly one of the two wins. The actual return proceeds as normal. Outside scope is a deemed assessment that is already approved.

- **Moves:** request `draft`, `proposed` or `sent_back` to `auto_rejected`.
- **Done when:**
  - Given a deemed assessment awaiting approval, when the taxpayer's return is accepted, then the request is `auto_rejected` and the return is assessed.
  - Given approval and submission racing, when both commit, then either the request is `auto_rejected` and no deemed version exists, or the deemed version exists and the actual return replaces it under F6h. Never both a pending request and a filed return.
  - Given an auto-rejected request, when a manager tries to approve it, then the reply is 409 `invalid_state`.
- **Proves:** J13.

### F6h · Replace a posted deemed assessment with the actual return | FIL-018, FIL-041, FIL-048 | Depends on F6g

When an actual return is assessed while a deemed version stands, hand over a reversal of the deemed version and a posting of the actual one together, mark the cause `deemed_replacement`, and move the obligation to `filed`. Lateness facts are computed from the actual filing day. Outside scope is cancelling a deemed version by request.

- **Events:** publishes `liability_handoff_requested` with cause `deemed_replacement`, `deemed_assessment_replaced`.
- **Done when:**
  - Given a deemed version at 50,000.00, when the taxpayer files an actual return of 18,000.00 and it is acknowledged, then the journal nets to 18,000.00, the actual version stands and the obligation is `filed`.
  - Given the actual return was filed 120 days late, when handed over, then the lateness facts show 120 days and `deemed` false.
- **Proves:** J13.

### F6i · Build filing performance snapshots off the request path | FIL-024 | Depends on F2b, F0d

Add a claimed job that builds a complete snapshot per reporting period from a frozen cutoff: for each tax type and segment, obligations due, filed on time, filed late, unfiled, filed electronically, nil, registrations with a chronic run of nil returns, auto-corrected, deemed, and deemed replaced, each with numerator and denominator. Readers only ever see a snapshot marked complete. The denominator is obligations whose effective due date falls in the period and that are not cancelled or waived. Outside scope are indicators owned by other modules.

- **Data:** `performance_snapshot`, `performance_snapshot_row`.
- **Done when:**
  - Given 100 VAT obligations due in a quarter of which 80 were filed by their effective due date, when the snapshot is built, then on-time filing shows 80 over 100.
  - Given a return filed inside an approved extension, when counted, then it is on time.
  - Given a build that stops half way, when a reader asks, then they get the previous complete snapshot.
- **Proves:** J37.

### F6j · Serve the filing performance report | FIL-024 | Depends on F6i

Serve the latest complete snapshot for a period, filtered by tax type and segment, with its cutoff and build time. Auditors and supervisors may read it. The request never computes anything. Outside scope are exports and dashboards.

- **API:** `GET /api/v1/reports/filing-performance`.
- **Reasons:** 409 `report_not_ready`. 403 `role_missing`.
- **Done when:**
  - Given a complete snapshot for the last quarter, when an auditor reads it, then each row shows numerator, denominator and the cutoff.
  - Given no complete snapshot for the period, when read, then the reply is 409 `report_not_ready`.
  - Given an applicant, when they read it, then the reply is 403 `role_missing`.
- **Proves:** J37.

### Epic F7 · Paper channel

Counter intake, custody, capture and pre-populated forms. Everything a captured return does after capture is the ordinary path of F1, F2 and F5.

### F7a · Add paper roles, capture modes and limits to the pack | FIL-009, FIL-030 | Depends on F4f

Add the roles `intake_officer`, `dispatch_officer`, `capture_officer` and `capture_supervisor`. Add a capture mode per return type (`front`, `single`, `double`, `barcode`) and the `filing.paper` limits. Create `internal/filing/paper`. The loader refuses a return type that allows the counter channel and has no capture mode. Outside scope is any behaviour.

- **Done when:**
  - Given a pack where a return type allows `counter` with no capture mode, when loaded, then startup fails naming the return type.
  - Given the reference pack, when loaded, then `vat_monthly` is `double` and one other return type is `front`.
- **Proves:** no journey of its own. First used by J14.

### F7b · Record a paper return at the counter | FIL-029, FIL-009 | Depends on F7a, F1o

An intake officer records that a paper return was received: taxpayer, return type, period, stamp date and office. In one transaction the document is created, the obligation becomes `filed` with the stamp date as the legal filing day, and a fact-of-filing receipt is issued once. The idempotency key is required. The stamp date may be earlier than today by at most the pack number of days and never later. The electronic filing gate of F4f applies. Outside scope are attachments and capture.

- **Data:** `paper_document`.
- **Moves:** document created `received`. Obligation to `filed`.
- **Events:** publishes `filing_fact_of_filing_receipt`.
- **API:** `POST /api/v1/paper-receipts`, `GET /api/v1/paper-documents/{document}`.
- **Reasons:** 422 `stamp_date_in_future`, `stamp_date_too_old`. 409 `return_already_filed`, `electronic_filing_required`, `obligation_not_open`.
- **Done when:**
  - Given an open obligation, when an intake officer records a paper return stamped today, then the document is `received`, the obligation is `filed` today and one receipt exists.
  - Given a return already filed for the period, when another is recorded, then the reply is 409 `return_already_filed`.
  - Given a stamp date tomorrow, when recorded, then the reply is 422 `stamp_date_in_future` at `/stamp_date`.
  - Given the same key sent twice, when processed, then one document and one receipt exist.
- **Proves:** J14.

### F7c · Enforce the attachment checklist | FIL-029 | Depends on F7b

Let a form version list required attachments. At the counter, record each attachment's evidence reference and digest. If one is missing, follow the pack: refuse the receipt, or record the document as incomplete and say so on the receipt. Outside scope is storing files, which stays with the evidence mechanism.

- **Data:** `return_attachment`.
- **Reasons:** 422 `attachment_missing` at `/attachments/<code>`.
- **Done when:**
  - Given a form that needs audited statements and a pack set to `refuse`, when a paper return is recorded without them, then the reply is 422 `attachment_missing` and nothing is stored.
  - Given a pack set to `record`, when the same return is recorded, then the document is `received`, marked incomplete, and the receipt says which attachment is missing.
- **Proves:** J38.

### F7d · Print a receipt once and audit each reprint | FIL-029, FIL-026 | Depends on F7b

Record every print of a fact-of-filing receipt with who and when, and count them. A reprint never changes the receipt, the document or the obligation. The document of a reprint is marked as a copy with its number. Outside scope are printers.

- **Data:** `print_event`.
- **API:** `POST /api/v1/filing-receipts/{reference}/prints`.
- **Done when:**
  - Given a receipt printed once, when an officer reprints it, then the count is 2, a print row names the officer, and the receipt's digest is unchanged.
  - Given an applicant, when they request a print of a counter receipt, then the reply is 403 `role_missing`.
- **Proves:** J14.

### F7e · Route a received return by capture mode | FIL-030 | Depends on F7b

After receipt, route by the return type's capture mode: `front` opens a capture attempt for the intake officer at once, `single` and `double` wait for batch assembly, and `barcode` waits for a decoded payload (F7p). Outside scope are the capture screens.

- **Moves:** document `received` to `in_capture` for front capture.
- **Done when:**
  - Given VAT set to `double` and another return type set to `front`, when one of each is received, then the front-capture document is `in_capture` with an open attempt and the VAT document is waiting for a batch.
- **Proves:** J14.

### F7f · Assemble paper batches | FIL-031 | Depends on F7e, F0d

Add a claimed job that groups received documents by office and return type into batches of at most the pack size, oldest first. A document joins one batch. A dispatch officer confirms the contents to move the batch to `prepared`. Outside scope are counts and transport.

- **Data:** `paper_batch`.
- **Moves:** batch created `created`, then `prepared`. Document `received` to `batched`.
- **API:** `POST /api/v1/paper-batches`, `GET /api/v1/paper-batches/{batch}`.
- **Done when:**
  - Given 25 received VAT returns at one office and a batch size of 20, when assembly runs, then batch 1 holds 20 and batch 2 holds 5.
  - Given assembly runs twice, when the second finishes, then no document is in two batches.
  - Given returns of two types, when assembled, then no batch mixes types.
- **Proves:** J14.

### F7g · Verify physical counts at dispatch and receipt | FIL-031 | Depends on F7f

Dispatch needs a physical count equal to the system count. Receipt needs a physical count too. Each move records who counted. The officer who dispatched a batch cannot receive it. Outside scope is a short count at receipt (F7h).

- **Moves:** batch `prepared` to `sent` to `received`.
- **API:** `POST /api/v1/paper-batches/{batch}/dispatch`, `POST /api/v1/paper-batches/{batch}/receipt`.
- **Reasons:** 422 `count_required`. 409 `count_mismatch`. 403 `separation_of_duties`.
- **Done when:**
  - Given a batch of 20, when dispatch is recorded with a count of 19, then the reply is 409 `count_mismatch` and the batch stays `prepared`.
  - Given a count of 20, when dispatched and then received with 20 by another officer, then the batch is `received` and both counts and officers are recorded.
  - Given the dispatching officer, when they record receipt, then the reply is 403 `separation_of_duties`.
- **Proves:** J14.

### F7h · Split a batch when a paper return is missing | FIL-035 | Depends on F7g

When the count at receipt is lower than the system count, the receiving officer names the missing documents. They become `missing`, the taxpayer is told to present the return again, and the rest of the batch continues. A missing document can be presented again with a new receipt and stamp date, or discarded only if another version stands for the period. While it is missing the obligation stays `filed` on the original stamp date. Outside scope is a search process.

- **Moves:** document `batched` to `missing`, then `received` or `discarded`.
- **Events:** publishes `filing_missing_return_notice`.
- **Reasons:** 409 `discard_requires_other_version`.
- **Done when:**
  - Given a batch of 20 received with 19, when the missing document is named, then 19 proceed, one is `missing` and its owner has a notice.
  - Given the missing document and no other version for the period, when discard is attempted, then the reply is 409 `discard_requires_other_version`.
  - Given the taxpayer presents it again, when recorded, then a new receipt exists with the new stamp date and the document is `received`.
- **Proves:** J39.

### F7i · Allocate a batch to the least loaded officer | FIL-032 | Depends on F7g

Allocate a received batch to the eligible capture officer with the fewest open documents, with ties broken by officer id. An officer may reject an allocation with a reason. The batch moves to `pending_reallocation`, an exclusion row is written, and that officer is never chosen again for that batch. Outside scope is manual assignment.

- **Data:** `paper_batch_exclusion`.
- **Moves:** batch `received` to `allocated`, `allocated` to `pending_reallocation` and back.
- **API:** `POST /api/v1/paper-batches/{batch}/allocation-rejections`.
- **Done when:**
  - Given officer A with 40 open documents and officer B with 15, when a batch is allocated, then B is chosen.
  - Given B rejects it, when allocation runs again, then A is chosen and B is never chosen for that batch.
  - Given every eligible officer is excluded, when allocation runs, then the batch stays `pending_reallocation` and appears on the supervisor's work list.
- **Proves:** J40.

### F7j · Capture twice, blind | FIL-033 | Depends on F7i

For double capture, two officers key the document independently. The second pass never returns the first pass's values through any path. The same officer cannot do both passes, enforced by the service and by a database trigger. When the passes agree on every field the document is `captured`. Single capture needs one pass. Outside scope are differences (F7k).

- **Data:** `capture_attempt`.
- **Moves:** document `batched` to `in_capture`, then `captured` when the passes agree.
- **API:** `POST /api/v1/paper-documents/{document}/capture-attempts`.
- **Reasons:** 403 `separation_of_duties`. 409 `capture_already_complete`, `capture_not_allocated`.
- **Done when:**
  - Given pass 1 by officer A, when A opens pass 2, then the reply is 403 `separation_of_duties` and a direct insert is refused by the database.
  - Given officer B opens pass 2, when they read the document, then every field is blank and pass 1's values are absent from the reply.
  - Given both passes agree on every field, when pass 2 is saved, then the document is `captured`.
- **Proves:** J14.

### F7k · Resolve differences between the two passes | FIL-034 | Depends on F7j

When the passes differ, record one discrepancy per differing field. A capture supervisor who did neither pass sees only those fields, with both values, and chooses one or enters the right value. When every discrepancy is resolved the document is `captured`. Outside scope are disputes about the paper form itself.

- **Data:** `capture_discrepancy`.
- **API:** `GET /api/v1/paper-documents/{document}/discrepancies`, `POST /api/v1/capture-discrepancies/{id}/resolution`.
- **Reasons:** 403 `separation_of_duties`.
- **Done when:**
  - Given a 45-field return where only one box differs (1,200.00 against 1,250.00), when the supervisor reads the discrepancies, then one entry shows both values and no other field is returned.
  - Given the supervisor resolves it, when saved, then the document is `captured` with the resolved value.
  - Given an officer who did one of the passes, when they try to resolve, then the reply is 403 `separation_of_duties`.
- **Proves:** J14.

### F7l · Route captured content that fails a rule to a rejection review | FIL-036 | Depends on F7k, F5a

When content that an officer captured fails a blocking rule at assessment, record a `failed` assessment with its issues and open a request of kind `rejection_review`. A second person either confirms rejection, which ends the version and notifies the taxpayer with the issues, or sends it back for corrected content, which re-enters assessment. Digital submissions never reach this path, because they are refused before acceptance. Outside scope is arithmetic inside the tolerance, which F5g corrects.

- **Data:** `assessment_issue`.
- **Moves:** version `submitted` to `awaiting_approval`, then `rejected` or `submitted`.
- **Events:** publishes `return_version_rejected`, `filing_rejection_notice`.
- **Done when:**
  - Given a captured return with a missing mandatory box, when assessed, then the assessment is `failed`, the version is `awaiting_approval` and no handoff exists.
  - Given a checker confirms rejection, when processed, then the version is `rejected`, the owner's notice lists each issue, and the obligation returns to its clock state if nothing else stands.
  - Given the capturing officer, when they try to confirm, then the reply is 403 `separation_of_duties`.
- **Proves:** J28.

### F7m · Turn a captured document into an ordinary version | FIL-036, FIL-009 | Depends on F7k, F7l, F5g

When a document is `captured`, create a version with channel `counter`, the stamp date as the legal filing day and the captured content, and send it down the ordinary path: assessment, auto-correction or rejection review, handoff and posting. If a draft was open for the same obligation, it is discarded and the owner is told. Outside scope is anything paper-specific after this point.

- **Done when:**
  - Given a captured VAT return stamped on the due date and keyed five days later, when assessed and acknowledged, then the version's `filed_on` is the stamp date, `days_late` is 0 and the liability is posted.
  - Given captured content that fails a blocking rule, when assessed, then a rejection review opens as in F7l.
  - Given the owner had a digital draft for the same period, when the paper version is created, then the draft is discarded and a notice says so.
- **Proves:** J14.

### F7n · Correct intake details before capture starts | FIL-047 | Depends on F7b, F2g

While a document is `received`, an intake officer may ask to correct its period, branch or attachments, and a supervisor decides. On approval of a period or branch change, the original obligation returns to its clock state, the corrected obligation becomes `filed` on the same stamp date, the old receipt is revoked and a revised one is issued. A change to attachments only does not issue a new receipt. Once capture has started, the request is refused and the officer is pointed to re-attribution. Outside scope is correcting the taxpayer.

- **Moves:** document `received` to `corrected`. A new document is created `received`.
- **API:** `POST /api/v1/paper-documents/{document}/intake-corrections`.
- **Reasons:** 409 `capture_started`, `return_already_filed` (corrected period).
- **Done when:**
  - Given a counter return logged to the wrong quarter and still `received`, when a supervisor approves the correction, then the original obligation is back to its clock state, the corrected one is `filed`, and a revised receipt exists while the old one verifies as `revoked`.
  - Given a correction of attachments only, when approved, then no new receipt is issued.
  - Given a document already `in_capture`, when a correction is requested, then the reply is 409 `capture_started`.
- **Proves:** J41.

### F7o · Issue pre-populated returns | FIL-026 | Depends on F1e, F7d

Let an officer create a pre-populated return for an obligation: a printable form with the taxpayer's details, the period and a barcode token. It moves from `created` to `issued` at first print, and to `filed` when the obligation is filed by any channel. Every print is audited and counted without changing its state. Issuing is refused for an obligation that is already filed. Outside scope is pre-filling amounts from third-party data.

- **Data:** `prepopulated_return`.
- **API:** `POST /api/v1/obligations/{obligation}/prepopulated-returns`, `POST /api/v1/prepopulated-returns/{id}/prints`.
- **Reasons:** 409 `obligation_filed`, `already_issued`.
- **Done when:**
  - Given an issued pre-populated return, when an officer reprints it, then the print count rises, a print row names the officer and the state stays `issued`.
  - Given a filed obligation, when issue is attempted, then the reply is 409 `obligation_filed`.
  - Given the taxpayer files through the API, when the return is accepted, then the pre-populated return is `filed`.
- **Proves:** J42.

### F7p · Decode a barcode at the counter | FIL-029, FIL-030 | Depends on F7o, F7e

Decode a scanned barcode payload at the counter. A token from a pre-populated return resolves to its taxpayer, return type and period and fills the receipt. A full payload in the pack's published format, for return types in `barcode` mode, also carries the content: it is checked like an import and becomes the single capture pass, which an officer verifies against the paper. Outside scope are image scanning and third-party software formats.

- **API:** `POST /api/v1/paper-barcodes/decoding`.
- **Reasons:** 422 `barcode_unreadable`, `barcode_unknown`.
- **Done when:**
  - Given the token of an issued pre-populated return, when decoded, then the reply names the taxpayer, return type and period.
  - Given a payload with a bad checksum, when decoded, then the reply is 422 `barcode_unreadable`.
  - Given a well-formed token that matches nothing, when decoded, then the reply is 422 `barcode_unknown`.
- **Proves:** J38.

### F7q · Waive mandatory electronic filing once | FIL-009 | Depends on F7b, F2g

Add request kind `electronic_filing_waiver` for one taxpayer, return type and period, decided by a supervisor. With an approved waiver the counter accepts the paper return that F4f would refuse. The waiver is used once. Outside scope are standing waivers.

- **API:** `POST /api/v1/electronic-filing-waiver-requests`.
- **Done when:**
  - Given a large-segment taxpayer refused at the counter with `electronic_filing_required`, when a waiver for that period is approved, then the counter receipt succeeds.
  - Given the waiver was used, when a second paper return for another period is recorded, then it is refused again.
- **Proves:** J38.

### F7r · Report paper share and turnaround | FIL-024, FIL-009 | Depends on F7m, F6i

Add to the performance snapshot: the share of returns filed by channel, and the time from stamp date to capture and from stamp date to posting for paper returns, per office and return type. Outside scope are targets.

- **Done when:**
  - Given 90 electronic and 10 counter returns in a period, when the snapshot is built, then electronic filing shows 90 over 100.
  - Given paper returns captured 2, 4 and 6 days after their stamp dates, when the snapshot is built, then the capture turnaround shows those three values' total and count so a reader can state the mean exactly.
- **Proves:** J37.
## 9. Journeys

The testing and journeys plan ([filing-test-plan.md](filing-test-plan.md) and [filing-journeys.md](filing-journeys.md)) owns the steps, fixtures and assertions. This section is the shared key only. A journey is finished when its last item has merged.

### 9.1 Journeys inherited from the PRD review

The testing plan keeps J1 to J15 and splits J10 into five legs, one per registry event. It adds J16 to J42 for the workflows the review did not number; each item's Proves line names the testing plan's id.

| Journey | What it shows | Items | Finished by |
| --- | --- | --- | --- |
| J1 | Register for VAT, see the obligations with shifted due dates | F0h, F0j, F1b, F1d, F1e | F1e |
| J2 | Draft, validate, fix, submit, receipt, posted | F1i, F1j, F1l, F1o, F1p, F1u, F1v, F2r, F2s | F1v (receipt check and document added by F2r, F2s) |
| J3 | 23:59:58 on the due date against two seconds after midnight | F0k, F1l, F0q | F1l on UTC. F0q for a non-UTC pack |
| J4 | Nil return | F1y | F1y |
| J5 | Nobody files: overdue, reminders, late return with lateness facts | F2a, F2b, F2c, F2d | F2d |
| J6 | Amend a posted return | F2i, F2j, F2l | F2l |
| J7 | Same period twice | F1m | F1m |
| J8 | Extension request, decision, second request, senior override | F2f, F2g, F2h | F2h |
| J9 | Agent bulk filing with two clients lacking a mandate | F4c, F4d, F4e | F4e |
| J10a | Registry suspends and resumes the tax type | F3b | F3b |
| J10b | Registry deregisters, then reverses the deregistration | F3c, F3d | F3d |
| J10c | Registry changes the filing frequency | F3f | F3f |
| J10d | Compulsory registration with back periods | F3g | F3g |
| J10e | Registry changes the year end; stub period | F3i | F3i |
| J11 | Accounting unavailable, then refuses, then recovers | F1s, F1t, F1u, F1w, F1x | F1x |
| J12 | Cancel the latest version and restore the one before | F5e, F5f | F5f |
| J13 | Day 91 under a relief hold, deemed assessment, then the real return | F6a, F6c to F6h | F6h |
| J14 | Paper: counter, batch, blind double capture, posted | F7b, F7d to F7g, F7j, F7k, F7m | F7m |
| J15 | Registration view gap and recovery | F1b, F1c | F1c |

### 9.2 Testing plan ids for the roadmap's requests

The roadmap's earlier request ids JR1 to JR23 are kept here only as a bridging key. The Proves lines use the testing plan's ids. Where the testing plan covers a request at package level or in the contract tests rather than in a numbered journey, the row says so.

| Request | Testing plan ids | What it shows | Items |
| --- | --- | --- | --- |
| JR1 | Boundary tests (test plan report section 9); no J id | Boundary proof: neither role reads the other's tables, lint and architecture test reject a cross import | F0c, F0d, F0e |
| JR2 | J11, J15; contract and redelivery tests in test plan report section 7 | Event contract: duplicate delivery, unknown version, malformed body, dead letter, catalogue coverage | F0g, F1a |
| JR3 | J17 | An old assessment replays to the same figure after the pack changes | F1q |
| JR4 | J19 | A new version waits behind one in flight, then reverses the right one | F2k |
| JR5 | J6, J33 | An amendment that lowers tax goes to review; a large credit carries the refund flag | F2m, F2n |
| JR6 | J22 | A new holiday moves a future due date and leaves past ones alone | F2e |
| JR7 | J20 | The registry's suspension, transfer, dormancy and clearance rules give the same answers against real Filing | F2o, F2p, F2q, F3l |
| JR8 | J9, J27 | The same content through API, import and bulk gives the same digest and assessment | F4g |
| JR9 | J25 | Payroll: schedule rows, background upload, TIN checks, annual reconciliation | F4h, F4i, F4j, F4l, F4m |
| JR10 | J25, J34 | Post-filing findings stay out of the taxpayer's view when officer-only; a run of nil returns is flagged once | F4k, F4o |
| JR11 | J11, J12, J28; work-list package tests | Officer work list, review flags and stalled handoffs | F5a, F5b |
| JR12 | J29 | Officer revision decided on its differences, refused when the return changed | F5c, F5d |
| JR13 | J30 | Arithmetic auto-correction and its appendix | F5g, F5h |
| JR14 | J31 | Re-attribution to another period; wrong taxpayer cancelled and recaptured | F5i, F5j |
| JR15 | J32 | Group extension with ineligible members and an all-or-nothing rollout | F5k, F5l |
| JR16 | J37 | Performance report from a complete snapshot, including paper share | F6i, F6j, F7r |
| JR17 | J28, J38, J39, J40, J41, J42 | Paper edge cases: attachments, missing return, allocation rejection, rejection review, intake correction, pre-populated return, barcode | F7c, F7h, F7i, F7l, F7n, F7o, F7p |
| JR18 | J38 | Mandatory electronic filing refused at the counter, then allowed once by waiver | F4f, F7q |
| JR19 | J10d, J20 | Compulsory back periods with grace; exemptions and dormancy | F3g, F3j |
| JR20 | J10b, J21 | Closure and taxpayer-level events; office transfer changes who may read | F3e, F3k |
| JR21 | J26, J17 | Annual income tax with progressive bands, replayed after the bands change | F3h, F4n |
| JR22 | Package tests; no J id | Waiver stops reminders and escalation | F5m |
| JR23 | Existing registry journey suite; no new Filing J id | Groundwork leaves every existing registry journey unchanged | F0f, F0l, F0m, F0n, F0p, F3n |

## 10. Order of work

### 10.1 Releases

| Release | Epics | Items | What a user can do |
| --- | --- | --- | --- |
| First usable release | F0 (15 of 17), F1, F2, F3 | 73 | File monthly VAT through the API from obligation to posted liability, file nil, amend, ask for an extension, and have suspension, deregistration, frequency and year-end changes move the periods. Annual income tax obligations exist. Real Filing answers the registry |
| Second | F4 | 15 | Agents file for clients singly and in bulk. Payroll with schedules. Annual income tax is filed and assessed. Post-filing findings |
| Third | F5 | 13 | Officers revise, cancel, re-attribute, correct arithmetic, extend groups and waive |
| Fourth | F6 | 10 | Non-filers are escalated, deemed assessments are made and replaced, performance is reported |
| Fifth | F7 | 18 | Paper returns from counter to posted |
| Any time | F0p, F0q | 2 | A non-UTC country pack |

### 10.2 Critical path of the first release

Fifteen items, each waiting on the one before, after registry pull request #302 merges:

F0c, F1a, F1b, F1d, F1e, F1i, F1j, F1l, F1p, F1s, F1u, F2o, F2p, F3l, F3n.

A second chain of the same length ends at F2m: the same first eleven items, then F2i, F2j, F2k, F2m. Everything else in F0 to F3 has slack and should be scheduled around these two chains. The side branches that must be ready when the path reaches them are F0e and F0g and F0o (before F1a, F1b, F1d), F0h, F0i, F0j, F0k (before F1d and F1l), F1f, F1g, F1h, F1k (before F1i, F1j, F1l), F1r and F1t (before F1s and F1u), and F0l, F0m, F3a to F3m (before F3n).

### 10.3 Waves

A wave lists the items whose dependencies are all in earlier waves. It is the earliest an item can start, not a schedule. Items in one wave can run at once, subject to the lanes below.

| Wave | Items that become eligible |
| --- | --- |
| 1 | F0a, F0c, F0e, F0f, F0h, F0k, F0l, F0o, F1n, F4a |
| 2 | F0b, F0d, F0g, F0i, F0m, F0n, F0p, F1a, F1k |
| 3 | F0j, F0q, F1b, F1r, F4b, F6b |
| 4 | F1c, F1d, F1f, F1t, F3k, F6c |
| 5 | F1e, F1g, F2a, F3a |
| 6 | F1h, F1i, F2b, F2e, F2f, F3b, F3g |
| 7 | F1j, F2g, F3c, F3f, F3h, F3j, F4h, F6a, F6i |
| 8 | F1l, F2h, F3d, F3e, F3i, F4i, F5a, F5k, F5m, F6d, F6e, F6j |
| 9 | F1m, F1o, F1p, F2q, F3m, F4f, F4j, F4l, F4m, F5e, F5l |
| 10 | F1q, F1s, F1v, F2r, F4g, F4k, F7a |
| 11 | F1u, F2c, F2d, F2n, F2s, F7b |
| 12 | F1w, F1x, F1y, F2i, F2o, F4n, F7c, F7d, F7e, F7n, F7q |
| 13 | F2j, F2l, F2p, F4c, F4o, F5b, F5c, F7f, F7o |
| 14 | F2k, F3l, F4d, F5d, F5f, F5g, F6f, F7g, F7p |
| 15 | F2m, F3n, F4e, F5h, F5i, F5j, F6g, F7h, F7i |
| 16 | F6h, F7j |
| 17 | F7k |
| 18 | F7l |
| 19 | F7m |
| 20 | F7r |

### 10.4 Lanes

Items in different lanes touch different packages and files and can be built at the same time. Inside a lane, follow the dependencies.

| Lane | Touches | Items |
| --- | --- | --- |
| A. Boundary and delivery | Migrations, roles, `internal/delivery`, `internal/wiring`, lint | F0c, F0d, F0e, F0f, F0g |
| B. Calendar and pack | `internal/countrypack`, `internal/filing/calendar` | F0h, F0i, F0j, F0k, F2e |
| C. Simulation move | `internal/registration`, `internal/simulated/filing` | F0l, F0m, F0n |
| D. Registry contract | Registry snapshot, mandate events, `api/asyncapi.yaml`, `api/openapi.yaml` | F0o, F4a, F2q, F0p, F0q |
| E. View and obligations | `internal/filing` inbound and obligation files | F1a, F1b, F1c, F1d, F1e, F2a, F2b, F2c, F3k |
| F. Forms and engine | `internal/filing/formula`, `internal/filing/canon`, pack form files | F1f, F1g, F1h, F1k, F3h, F4h, F4i |
| G. Returns | `internal/filing` return and version files | F1i, F1j, F1l, F1m, F1y, F2i, F2k, F2l |
| H. Receipts and notices | `internal/credential`, notice receiver | F1n, F1o, F1v, F1w, F2r, F2s |
| I. Assessment and handoff | `internal/filing` assessment and handoff files, `internal/simulated/accounting` | F1p, F1q, F1r, F1s, F1t, F1u, F1x, F2d, F2j, F2n |
| J. Requests | `internal/filing` request files | F2f, F2g, F2h, F2m, then all of F5 |
| K. Registry lifecycle | `internal/filing` derivation files, wiring adapters | F2o, F2p, F3a to F3g, F3i, F3j, F3l, F3m, F3n |
| L. Agents and bulk | `internal/filing` mandate and batch files | F4b to F4g, F4j to F4o |
| M. Non-filers and reporting | `internal/filing` non-filer and report files, `internal/simulated/enforcement` | F6a to F6j |
| N. Paper | `internal/filing/paper` | F7a to F7r |

Lanes A, B, C, D, F and H need nothing from Filing's behaviour and can all start on day one. Lane A is the gate for E. F4a, F1n, F1r and F1t are safe early starts for later lanes.

### 10.5 Where parallel work collides

- **`api/openapi-filing.yaml` and `api/asyncapi-filing.yaml`.** Almost every item adds to them. Keep paths, schemas and reasons in alphabetical order and one entry per line so merges are mechanical. The reason enums are the hot spot.
- **The pack.** Form files are separate (D6). The `filing` section of the main pack file is shared: one key per item, alphabetical.
- **`internal/wiring`.** Lanes A, C, I and K all edit it. Keep one file per neighbour (`filing.go`, `accounting.go`, `enforcement.go`).
- **Migrations.** Filing's set is numbered separately from the registry's, so the two never collide. Inside Filing's set, two open pull requests can still pick the same number: the later one renumbers.
- **The transition tables of section 3.** An item that adds a move edits this file in the same pull request.

### 10.6 Time budget

CI uses about 7.7 of its 10 minutes today. The first release adds 73 items. To stay inside the limit without sharding: put arithmetic in the pure leaf packages and test it without a database, give each item one integration test file that shares a migrated template database, and add journeys only where section 9 names them. Measure the job time in every pull request of lane A and stop to fix it if the total passes 9 minutes.

## 11. Traceability

Every FIL requirement, the items that implement it, and what is left out.

| FIL | Requirement | Level | Items | Note |
| --- | --- | --- | --- | --- |
| FIL-001 | Automated obligation derivation and calendar | MUST | F0i, F0j, F1a, F1b, F1c, F1d, F2a, F2o, F2p, F3a, F3b, F3c, F3d, F3e, F3f, F3g, F3j, F3l, F3m, F3n, F5b |  |
| FIL-002 | Weekend and holiday due-date shifting | MUST | F0h, F0j, F1d, F2e |  |
| FIL-003 | Unified what-is-due view | MUST | F1b, F1e, F3k |  |
| FIL-004 | Single filing extensions | MUST | F2f, F2g, F2h |  |
| FIL-005 | Nil returns and chronic nil detection | MUST | F1y, F2q, F3j, F4o |  |
| FIL-006 | Declarative versioned return definitions | MUST | F1f, F1g, F1p, F3h, F4h, F4n |  |
| FIL-007 | Multi-channel electronic submission | MUST | F1i, F1l, F4d, F4f, F4g | Portal is a later frontend on this API. USSD, XML, iXBRL and XLSX are parked |
| FIL-008 | Agent bulk filing and scope | MUST | F4a, F4b, F4c, F4d, F4e |  |
| FIL-009 | Controlled paper channel and phase-out | MUST | F4f, F7a, F7b, F7m, F7q, F7r | The phase-out policy is the pack's mandatory electronic segments plus the paper share report |
| FIL-010 | Tiered validation | MUST | F1h, F1j, F4k |  |
| FIL-011 | Legal time of filing, signature and receipt | MUST | F0k, F0p, F0q, F1k, F1l, F1n, F1o |  |
| FIL-012 | Non-resident digital VAT and global reporting hooks | SHOULD | Parked | Parked. Needs multi-currency money and exchange-rate tables that the shared core does not have |
| FIL-013 | Third-party data and pre-filled returns | MUST | Parked | Parked. Needs third-party data sources and a data-sharing contract |
| FIL-014 | Auto-assessment and no-return confirmation | SHOULD | Parked | Parked. Depends on FIL-013 |
| FIL-015 | E-invoicing feed for VAT returns | SHOULD | Parked | Parked. Needs an e-invoicing feed |
| FIL-016 | Real-time payroll ingestion | SHOULD | Parked | Parked. Needs a payroll event feed |
| FIL-017 | Non-filer detection and reminders | MUST | F2b, F2c, F6a |  |
| FIL-018 | Escalation to estimated assessment and replacement | MUST | F6a, F6d, F6e, F6h |  |
| FIL-019 | Late-filing penalty signal | MUST | F2d | Lateness facts only (Q7). The penalty owner computes amounts |
| FIL-020 | Immutable amendments and superseding returns | MUST | F0b, F1l, F2i, F2l |  |
| FIL-021 | Duplicate and conflicting return prevention | MUST | F1m |  |
| FIL-022 | Risk-based straight-through processing and refund controls | MUST | F2m, F2n | Two pack thresholds and published facts. Risk scoring belongs to the risk module |
| FIL-023 | Third-party mismatch presentation | SHOULD | Parked | Parked. Depends on FIL-013. The taxpayer and officer visibility split exists in F4k |
| FIL-024 | Filing indicators and performance reporting | MUST | F6i, F6j, F7r |  |
| FIL-025 | WASM escape hatch | SHOULD | Parked | Parked (Q2). No WASM |
| FIL-026 | Pre-populated return issuance and reprint audit | MUST | F7d, F7o |  |
| FIL-027 | Year-end transition and 18 month cap | MUST | F3h, F3i | The transitional period is derived. The split above the cap is parked (Q5): the registry refuses instead |
| FIL-028 | Ad hoc duty returns and payment matching | MUST | Parked | Parked. Needs a Payments contract and an intake design for non-periodic duties |
| FIL-029 | Counter fact of filing, attachments and barcodes | MUST | F7b, F7c, F7d, F7p |  |
| FIL-030 | Capture mode routing | MUST | F7a, F7e, F7p |  |
| FIL-031 | Paper batch assembly, counts and custody | MUST | F7f, F7g |  |
| FIL-032 | Officer allocation, rejection and exclusion | MUST | F7i |  |
| FIL-033 | Blind double capture and separation of duties | MUST | F7j |  |
| FIL-034 | Discrepancy verification and resolution | MUST | F7k |  |
| FIL-035 | Batch split, missing returns and discard | MUST | F7h |  |
| FIL-036 | Assessment pipeline and rejection routing | MUST | F1g, F1p, F1q, F4n, F7l, F7m |  |
| FIL-037 | Arithmetic auto-correction and appendix | MUST | F5g, F5h |  |
| FIL-038 | Version serialisation and in-flight hold | MUST | F2k |  |
| FIL-039 | Payroll and withholding schedules | MUST | F4h, F4i, F4j, F4l, F4m | CSV and JSON. XLSX is parked |
| FIL-040 | Ledger posting and post-commit payment order | MUST | F0b, F1r, F1s, F1t, F1u, F1w, F1x, F5b | Handoff and acknowledgement. The payment order is parked until a Payments contract exists (D24) |
| FIL-041 | Automatic superseding reversals | MUST | F0b, F2j, F6h |  |
| FIL-042 | Cancellation reversal and prior-state restoration | MUST | F0b, F5f |  |
| FIL-043 | Taxpayer and authority revisions with delta-only approval | MUST | F2i, F2l, F2m, F5a, F5c, F5d |  |
| FIL-044 | Group filing extensions | MUST | F5k, F5l |  |
| FIL-045 | Controlled return cancellation | MUST | F5a, F5e, F5f, F5m |  |
| FIL-046 | Return copy and re-attribution | MUST | F5i, F5j | Within one taxpayer. A wrong-taxpayer filing is cancelled and captured again (D21) |
| FIL-047 | Pre-capture fact-of-filing correction | MUST | F7n |  |
| FIL-048 | Deemed assessment with auto-rejection guard | MUST | F6e, F6f, F6g, F6h |  |
| FIL-049 | Non-filer enforcement handoff and relief-hold decoupling | MUST | F6a, F6b, F6c, F6d |  |
| FIL-050 | Verifiable filing receipts and notice catalogue | MUST | F1n, F1o, F1v, F1w, F2r, F2s | Signed receipts, public check, document with QR and eleven notice families. Signing key custody is a platform follow-up (D28) |

Counts: 42 of 50 requirements have items (42 MUST of 44, 0 SHOULD of 6). Eight are parked: FIL-013 and FIL-028 (MUST) and FIL-012, FIL-014, FIL-015, FIL-016, FIL-023, FIL-025 (SHOULD).

## 12. Not in this backlog

| Left out | Why | What would bring it in |
| --- | --- | --- |
| Pre-filled returns, auto-assessment, mismatch views (FIL-013, FIL-014, FIL-023) | They need third-party data and a data-sharing contract that do not exist | A source of third-party data with a published contract |
| E-invoicing and payroll event feeds (FIL-015, FIL-016) | They need feeds that do not exist | The feed's contract |
| Non-resident multi-currency VAT (FIL-012) | Shared money is single currency and there are no exchange-rate tables | A shared core decision on multi-currency money |
| WASM modules (FIL-025) | Settled by Q2 | A form that the typed formula kinds cannot express |
| Ad hoc duty returns with payment matching (FIL-028) | Needs a Payments contract and an intake design for duties with no period | The Payments module |
| Splitting a year-end transition above the cap (part of FIL-027) | Settled by Q5: the registry refuses | A pack policy item in the registry and a matching derivation item here |
| Penalty amounts (part of FIL-019) | Settled by Q7 | The penalty owner |
| Payment order document (part of FIL-040) | Needs a Payments contract | The Payments module |
| Risk scoring (part of FIL-022) | Belongs to the risk module | The risk module's contract |
| USSD, XML, iXBRL, XLSX (parts of FIL-007, FIL-039) | Each needs a dependency and a format decision | A country that needs one |
| Copying a return to another taxpayer (part of FIL-046) | Cancelling and capturing again is safer and fully audited | Evidence that recapture is too slow in practice |
| Abandoning a refused handoff (D34) | No real Accounting refusal exists yet to design against | The real Accounting module |
| Real authentication, signing key custody outside the pack | Platform work shared with the registry | The platform item that does it for registry certificates |
| Retiring the registry's version 1 filing instructions | A registry change, safe only after F3n has run in production | A registry roadmap item after F3n |
| Performance targets | Settled by Q10 | A rehearsal under ADR 0005 |
| Portal screens | Backend APIs first | The frontend roadmap, modelled on this API |

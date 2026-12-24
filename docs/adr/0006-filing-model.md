# ADR 0006. The Filing model: duty, document and liability

Status: Accepted

Date: 2026-12-24

## Context

The [Filing roadmap](../../specs/roadmap-filing-v1.md) implements FIL-020, FIL-040, FIL-041 and FIL-042 alongside the rest of the Filing and Returns PRD v1.2. The simulated Filing built inside the registry package mixes three records that have different lifetimes:

- the legal duty to file for a period, which exists before any return and outlives any particular return;
- the document the taxpayer or officer submitted, which must remain readable exactly as filed;
- the money liability handed to Accounting, which may be reversed and posted again without changing what was filed.

The PRD describes parts of this in place-oriented terms: a later version changes an earlier posting, a cancellation restores a prior posting, and a deemed assessment is replaced by an actual return. The build uses immutable versions, an explicit standing pointer, and an append-only ledger. [ADR 0001](0001-module-boundaries-and-event-contracts.md) gives Filing its own schema, role, outbox and event contracts, with Registry data arriving as events into a local view. [ADR 0004](0004-ledger.md) gives Accounting the journal, unique business references, atomic all-or-nothing postings and reversal by reference. This ADR records the Filing model that fits both.

## Decision

### Three records with separate lives

**The duty is an obligation.** One `obligation` row exists per registration, return type and period start. It carries the period, statutory and effective due dates, the stored state and its history, extensions, cancellations, waivers and the link to the accepted return. Filing derives obligations from facts in its registration view and its own calendar; it never copies a period from a registry table. An obligation exists before any return is opened, is cancelled or waived by registry facts or an approved decision, and is never deleted when a return version is rejected, withdrawn or cancelled. Its only states are those in roadmap section 3.1, recorded below.

**The document is a return with immutable versions.** A `tax_return` identifies the obligation's return and holds the standing version number, the latest version number and the revision. The editable draft is a separate `return_draft` row with its own revision. A submitted document is a `return_version` row, keyed by return and version number, with kind `original`, `taxpayer_amendment`, `officer_revision`, `auto_correction`, `deemed` or `copy`. Its content, digest, kind, filing instant, statutory filing day and submission facts never change; only its processing state and revision may move, by database trigger. A new amendment, revision or correction creates the next version and links `prior_version`, with a reason. A draft is not a version (D8): it is mutable, has a revision and no version number; a version is created at submission, is immutable, and starts at `submitted`. The assessment record is immutable and pins the pack edition, checksum and rules that produced its outcome.

**The liability belongs to Accounting.** Filing assesses a version and publishes what the taxpayer owes or is owed as a `liability_handoff`. It never holds balances or writes a journal; [ADR 0004](0004-ledger.md) reserves postings to Accounting's single posting handler for the movement kind. Money is stored and sent as signed integer minor units at the pack currency and scale, with a decimal string at the pack scale on the wire (D12). The handoff carries the account, return period, cause, ordered entries, due dates, filing dates and lateness facts. Lateness is facts only: amount calculation belongs to the penalty owner (Q7, D23). A payment order document is parked until a Payments contract exists (D24). The assessment outcome is one of `passed`, `corrected` or `failed`, and a corrected outcome creates an `auto_correction` version that is assessed in turn.

Each record changes through its own transition table in roadmap section 3, writing its history in the same transaction as the change. Any move not in the table is refused with `409 invalid_state`.

### The standing pointer

Which version of a return currently stands is not a mutable status on an old version. `tax_return.standing_version` holds the number of the standing version, and `return_standing` is an append-only history of pointer moves with cause `first`, `supersede`, `cancel` or `restore`. The pointer always equals the last history row. It moves only in a transaction that also writes a handoff to Accounting, so the legal position and the instruction to post it cannot diverge (D9).

| Event | Handoff entries, in order | Pointer after |
| --- | --- | --- |
| First version of a return is assessed | post v1 | v1 |
| A new version is assessed while vN stands | reverse vN, post vN+1 | vN+1 |
| The standing version vN is cancelled and vM stood before it | reverse vN, post vM again under a new business reference | vM |
| The standing version is cancelled and nothing stood before it | reverse vN | none; the obligation returns to its clock state |
| An actual return is assessed while a deemed version stands | reverse the deemed version, post the actual one | the actual version |
| A version is rejected, withdrawn or replaced before handoff | none | unchanged |

No old version row is rewritten to say it was reversed or posted again. Reversal is an Accounting entry against the prior posting, and restoration is a new post entry under a new business reference. `posted` on a version means Accounting acknowledged that version's post entry; it is reached once and is the end of that version's processing.

### The handoff with acknowledgement

A `liability_handoff` is one atomic instruction to Accounting. Its state moves only through roadmap section 3.5:

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `requested` | A version is assessed and the handoff is written | Entries follow the pointer table |
| `requested` | `acknowledged` | Accounting's acknowledgement names this handoff and its business references | The version becomes `posted`; notices are released |
| `requested` | `refused` | Accounting refuses with a reason | Nothing is released; later versions of the return wait |
| `refused` | `requested` | An officer retries after the cause is fixed | Same business references |

`liability_handoff_entry` is append-only. Each entry has kind `post` or `reverse`, a unique `business_reference`, version number, signed amount, currency, and for a reverse entry the entry it reverses. One handoff message carries both a reversal and its replacement as an ordered list (D10), so the receiver never observes a moment with no liability or with two. The receiver applies all entries together or not at all, applies a reverse entry once and only against a posted entry, returns the original acknowledgement for an identical retry, and refuses changed content under the same reference ([ADR 0004](0004-ledger.md)). Delivery failures are retried by the dispatcher and do not change handoff state. Only an acknowledgement naming the handoff and its business references is evidence of posting; a timeout or a delivery receipt is not. A refusal stops the line for that return until an officer retries (D34), and a zero amount is still handed over for Accounting to decide (D35).

The handoff is written to Filing's outbox in the same transaction as the assessment, pointer move, version state and history. Its acknowledgement arrives as a versioned inbound event from source `urn:civiclevy:accounting` and is applied idempotently in one transaction with the state change, version `posted`, `liability_posted` event and notice release. Every handoff entry's unique business reference is enforced in storage, not only in Go.

### Return version processing states

A version moves only through roadmap section 3.2. The states are `submitted`, `awaiting_prior`, `awaiting_approval`, `rejected`, `assessed`, `replaced`, `handed_over`, `posted` and `withdrawn`. A draft is the mutable `return_draft` row and is not a version state (D8); roadmap section 3.2 writes it as `(draft)` before submission.

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (draft) | `submitted` | Submission is accepted | Blocking validation passes; warnings acknowledged; obligation open or later, or the return is already filed and this is an amendment |
| `submitted` | `awaiting_prior` | An earlier version of the same return is in flight | One version in flight is enforced by a partial unique index |
| `awaiting_prior` | `submitted` | The earlier version reaches `posted`, `rejected`, `withdrawn` or `replaced` | Released in the same transaction |
| `submitted` | `awaiting_approval` | A pack rule sends it to review, or captured content fails a blocking rule | A request of kind `amendment_review` or `rejection_review` is opened with it |
| `awaiting_approval` | `submitted` | The request is approved, or corrected content is supplied after a send back | |
| `awaiting_approval` | `rejected` | A second person confirms rejection | Separation of duties enforced in storage |
| `submitted` | `assessed` | Assessment passes and its pins are stored | |
| `submitted` | `replaced` | Assessment corrects arithmetic and creates a version of kind `auto_correction` | |
| `assessed` | `handed_over` | The handoff is written to the outbox | The standing pointer moves in the same transaction |
| `handed_over` | `posted` | Accounting acknowledges the handoff | The acknowledgement names the handoff and business references |
| `submitted`, `awaiting_prior`, `awaiting_approval` | `withdrawn` | The filer withdraws before assessment | The filer or a mandated agent |

### Obligation state through the clock function

The obligation states are `scheduled`, `open`, `overdue`, `escalated`, `filed`, `cancelled` and `waived` (roadmap section 3.1). "Clock state" means the state the one pure clock function gives for the statutory local day: `scheduled` before `opens_on`, `open` until the effective due date has passed, `overdue` after it, and `escalated` once the escalation day is reached. "Extended" is not a state: an `obligation_extension` row moves `effective_due_date`, and the clock function uses the new date.

The stored state changes only through the transition table. Reads apply pending time moves in memory for the current statutory day and never write them. Commands persist any pending time moves first, then act on the persisted result. The daily job persists the time moves for every obligation and publishes `obligation_overdue` and `obligation_escalated`; running it twice on one day changes nothing the second time.

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `scheduled` | Derivation creates the period | Registration view is ready |
| `scheduled` | `open` | Clock reaches `opens_on` | |
| `open` | `overdue` | Statutory local day is after the effective due date | No accepted return |
| `overdue` | `escalated` | Clock reaches the escalation day for the tax type and segment | No accepted return |
| `overdue`, `escalated` | clock state | An approved extension or a calendar change moves the due date | The new date is used by the clock function |
| `open`, `overdue`, `escalated` | `filed` | A return version is accepted | The version is of a taxpayer kind, not `deemed` |
| `filed` | clock state | The last accepted version is rejected, withdrawn or cancelled and none remains | |
| `scheduled`, `open`, `overdue`, `escalated` | `cancelled` | A registry fact removes the period (suspension, cessation, frequency change, year-end change, exemption) | No accepted return; a filed period is never cancelled |
| `cancelled` | clock state | A registry fact restores the period (resumption, withdrawal or rejection of a deregistration, exemption ends) | The cancellation was not made final by closure |
| `scheduled`, `open`, `overdue`, `escalated` | `waived` | A waiver is approved, or the pack waives nil duty for a dormant registration | |

Because time moves are a pure function of the stored facts, two readers on the same day agree without either writing, and every persisted move has one history row and one cause.

### The single request shape

Every maker-checker Filing decision uses one `request` table and one state machine (roadmap section 3.6): extensions, group extensions, extension overrides, amendment reviews, rejection reviews, officer revisions, cancellations, re-attributions, waivers, deemed assessments, intake corrections and electronic filing waivers. A request records its kind, subject kind, subject reference and revision, state, proposer, office, payload, pinned approval schedule, reason and revision. A partial unique index allows one open request per kind and subject. The request states are `draft`, `proposed`, `approved`, `rejected`, `sent_back`, `withdrawn` and `auto_rejected`.

| From | To | Cause | Guard |
| --- | --- | --- | --- |
| (none) | `draft` | A deemed assessment is saved before it is sent | Deemed assessments only |
| (none), `draft` | `proposed` | The maker sends it | Approval chain pinned from the pack; subject revision pinned |
| `proposed` | `proposed` | A vote that does not complete the chain | The voter holds the level's role, is in scope and is not a contributor |
| `proposed` | `approved` | The vote that completes the chain | The effect commits in the same transaction |
| `proposed` | `rejected` | Any level rejects with a reason | |
| `proposed` | `sent_back` | A level returns it with comments | |
| `sent_back` | `proposed` | The maker changes and resends it | Earlier votes no longer count |
| `draft`, `proposed`, `sent_back` | `withdrawn` | The maker withdraws it | |
| `draft`, `proposed`, `sent_back` | `auto_rejected` | The taxpayer files an actual return | Deemed assessments only |

Votes live in `request_vote`; a database trigger rejects a voter who proposed or contributed. The shared approval evaluator in `internal/approval` selects the pack chain, and each vote rechecks live role, scope and revision. The final vote commits the state change, the effect and the history together. The subject revision check refuses a changed subject with `409 request_changed` rather than approving stale content. A generic read, withdrawal and decision surface serves every kind, with kind-specific payload validation.

### Classification of the eight simulated Filing tables

Roadmap section 1.2 lists eight existing tables that carry simulated Filing data. They are not all Filing's:

| Table (migration) | Classification | Reason and plan |
| --- | --- | --- |
| `filing_instruction` (`00036`) | Stays with Registry | Registry's own record of a pause it sent, with foreign keys to `suspension_case`, `type_registration` and `taxpayer` |
| `deregistration_filing_instruction` (`00039`) | Stays with Registry | Registry's record of a truncate or restore it sent; Registry reads the payload back to build a restore |
| `filing_frequency_instruction` (`00072`) | Stays with Registry | Registry's own frequency history; `closureFrequency` and `projectFrequencyAt` read it |
| `filing_signal` (`00067`) | Stays with Registry | Registry's record of an exemption signal |
| `year_end_filing_instruction` (`00042`) | Moves with the simulation (F0m) | Filing's receipt of a year-end change; foreign key to the registry outbox is dropped |
| `filing_registration_start` (`00057`) | Moves with the simulation (F0m) | Filing's receipt of a start; foreign key to the registry outbox is dropped |
| `filing_back_period` (`00069`) | Moves with the simulation (F0m) | Filing's derived back periods |
| `filing_schedule_projection` (`00048`) | Moves with the simulation (F0m); Registry read becomes a port (F0n) | Filing's projection of resumed periods; `applyFrequency` reads it today |

The four simulated tables move under `internal/simulated/filing` and are dropped by F3n when real Filing becomes the default. Real Filing never reads them and never imports them; only `internal/wiring` connects the simulation as a test double. Registry's read of the schedule projection becomes a port. No table crosses the module boundary and no foreign key leaves or enters a module's schema.

### The shadow comparison

The registry publishes version 1 Filing instructions today (`start`, `pause`, `filing_resumption`, `truncate`, `restore`, `year_end_change`, `stub_period`). Filing accepts each as a published contract. For each instruction, Filing also derives its own answer from the underlying registry fact in its local view. It records both answers and whether they agree (`agree` or `differ`) in `derivation_comparison`, and keeps one `derivation_authority` row per instruction kind, initially `instruction` (D33). Where they differ, officers can list the disagreement.

Once a kind's comparisons agree across the full test suite, that kind's authority changes to `fact` (F3m). From then on Filing applies its own derivation and uses the instruction only to compare; a later disagreement is an officer-visible finding, not a change to Filing's answer. A production configuration with real Filing selected refuses to start while any kind remains on `instruction`. The authority switch is per kind, so Registry instructions are retired gradually and Filing never needs a synchronous call to Registry on the submission path.

### Reasons for the Filing decisions

- **D7 (obligation state through one clock function).** A statutory state depends on the day, so deriving time moves purely lets reads be correct without writing, commands persist before acting, and the daily job owns publication with no double transition.
- **D8 (a draft is not a version).** Keeping the editable draft separate from immutable submitted versions means content, digest and filing instant of a filed document can never be altered or confused with an unfiled edit.
- **D9 (the standing pointer).** The version that legally stands is separate from its immutable content and from Accounting's acknowledgement, so the pointer can move atomically with the handoff and no old version needs an in-place status rewrite.
- **D10 (reversal and replacement travel together).** One atomic handoff carrying reverse then post prevents a receiver from ever seeing a moment with no liability or with two, matching Accounting's all-or-nothing and reverse-once rules.
- **D22 (a deemed assessment is a request producing a `deemed` version).** Approval follows the common maker-checker request shape, the duty to file remains, and an actual return replaces the deemed version through the same pointer and handoff path and automatically rejects any open deemed request.
- **D33 (shadow comparison).** Comparing Filing's derivation with the registry's instruction before switching authority per kind proves the new derivation matches on real facts and allows a gradual cutover rather than a single risky switch.

## Consequences

- **Benefits.** The duty, the filed document and the liability can each change on its own schedule without corrupting the others. An auditor can reconstruct what was filed, what stood at a time, and what Accounting was asked to post. Reversals, restorations and amendments reuse Accounting's append-only journal and unique business references, and read paths do not need to write.
- **Costs.** More rows and joins: drafts, versions, pointer history, handoff entries and request votes are separate. The pointer and handoff must be committed together, and acknowledgement handling needs idempotent event consumption and refusal retry. Shadow comparison adds one comparison record per instruction kind until the instruction source is retired.
- **Alternative considered: one mutable return row with statuses.** It would overwrite what was filed and conflate legal standing with posting acknowledgement, and it cannot reconstruct prior versions or fit Accounting's append-only ledger.
- **Alternative considered: Filing keeps the liability balance.** It would duplicate Accounting's journal and create two writers, contrary to [ADR 0004](0004-ledger.md).
- **Alternative considered: derive obligations from registry instructions directly.** It would couple Filing's period calendar to Registry and contradict [ADR 0001](0001-module-boundaries-and-event-contracts.md); the shadow comparison proves the derivation instead.

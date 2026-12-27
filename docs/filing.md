# Filing in the running service

Filing answers three different questions. An **obligation** says what is due.
A **return version** records what was submitted. A **posting** says what
Accounting accepted. For example, a taxpayer can have a receipt and no
outstanding duty for a period while the registry still sees an unposted return.

See the [API walkthrough](../api/guide.md#filing-a-return) for client calls,
[ADR 0006](adr/0006-filing-model.md) for design decisions and the
[Filing event catalogue](../api/asyncapi-filing.yaml) for payloads.

## How registration becomes a duty

The arrows below show information flow inside one Go service, not network
calls between deployments. The shared dispatcher delivers events from each
module's outbox using that module's store.

```mermaid
flowchart LR
    R[Registry] -->|Registration and mandate events| F[Filing inbox]
    R -->|Dated snapshot| V[Registration view]
    F --> V
    F --> M[Mandate view]
    V --> D[Obligations]
    P[Country pack and statutory calendar] --> D
    D --> S[Return submission]
    M -->|Agent scope| S
    S -->|return_submitted| R
    S --> A[Assessment]
    A -->|Liability handoff| C[Accounting ledger]
    C -->|Acknowledgement| F
    D -->|Non-filer case request| E[Simulated Enforcement]
    E -->|Relief hold facts| F
```

Filing records the incoming `(source, event_id)` in `filing.inbox_event`
in the same transaction as its effects. A rollback leaves the event eligible
for retry. A revision gap makes the registration view stale. The repair job
uses the registry snapshot, not a cross-schema join; an older snapshot
cannot clear the stale flag. [Obligation reads](../api/guide.md#obligations)
can show stale data, but submission needs a ready view.

Filing derives periods from registration facts, including frequency, year end
and changes such as suspension or cessation. The [comparison endpoint](../api/guide.md#derivation-comparisons)
shows differences from legacy instructions; it is not a second queue of
duties. The registry still publishes those legacy instructions beside the
facts Filing derives from (decision D33 in the
[Filing roadmap](../specs/roadmap-filing-v1.md)), so the comparison has both
sides, and nothing retires them yet. In the other direction, the registry
records each accepted version's event once in `registry.filing_return_activity` and uses qualifying activity
for dormancy without reading Filing tables. Non-nil submissions count;
nil submissions count when the pack keeps duties during dormancy.

### Which answers does the registry use?

The registry reads [outstanding returns and drafts](../internal/wiring/filing_ports.go)
and [prepares obligations](../internal/wiring/filing_prepare.go) against real
Filing tables. The opened-period query also uses Filing. The in-memory
simulation is only a test double for registry unit tests and is not wired into
production.

Preparation creates missing obligations through the requested day and fails on
a stale or bootstrapping view. A query error is not clearance. Read the three
results separately:

| Registry question | What Filing counts |
| --- | --- |
| Outstanding? | Due through the cutoff, using the extension if present, otherwise the effective due date. Excludes filed, cancelled and waived duties. |
| Draft? | A saved draft for the taxpayer and tax type. |
| Unposted? | Versions in `submitted`, `awaiting_prior`, `awaiting_approval`, `assessed` or `handed_over`. |

## What a receipt proves

This is the first electronic filing without a correction. Arrows to Accounting
represent outbox delivery, not synchronous calls during the HTTP request.

```mermaid
sequenceDiagram
    participant User as API client
    participant F as Filing
    participant DB as PostgreSQL
    participant A as Accounting ledger
    User->>F: Submit saved draft with idempotency key
    F->>DB: Commit version, receipt, filed duty, draft removal and event
    F->>DB: Attempt assessment, standing update and handoff separately
    F-->>User: Accepted version and signed receipt
    opt Assessment still pending
        F->>DB: Sweep submitted versions and retry
    end
    F-->>A: Deliver handoff with stable entry references
    A-->>F: Acknowledge with journal and entry references
    F->>DB: Record posting and release assessment notice
```

- **Acceptance** fixes the content, digest and filing time. A failed assessment
  attempt does not undo it. A later version can wait in `awaiting_prior` while
  the earlier one is in flight.
- **Assessment** stores integer minor units and pins the form, pack checksum
  and edition, engine version, rate rows and input digest for replay. An
  arithmetic correction replaces the original with an `auto_correction`
  version rather than rewriting submitted boxes.
- **Handoff** carries lateness facts. A credit above the pack's verification
  threshold triggers `refund_claim_flagged` and `refund_verify_hold`; that
  flag does not block posting. Replacing a posted version sends the reversal
  and new posting together. Stable business references protect against retry.
- **Acknowledgement** moves the version from `handed_over` to `posted` and
  releases the assessment notice. Delivery of the request alone does neither.

## PostgreSQL record map

The diagram shows selected relationships within the
[Filing migrations](../internal/filing/migrations). The electronic receipt
and counter receipt use the same table but have different targets.

```mermaid
erDiagram
    obligation ||--o{ obligation_history : records
    obligation ||--o| tax_return : identifies
    obligation ||--o{ paper_document : receives
    paper_document o|--|| filing_receipt : uses
    tax_return ||--o| return_draft : holds
    tax_return ||--o{ return_version : numbers
    return_version ||--o{ return_version_history : records
    return_version o|--o| filing_receipt : electronic
    return_version ||--o| assessment : pins
    tax_return ||--o{ liability_handoff : requests
    liability_handoff ||--o{ liability_handoff_entry : orders
```

- **Period:** `(registration_reference, return_type, period_start)` is unique.
  The obligation has at most one return; an amendment adds a version under
  the same reference, not another original.
- **Version:** use `("return", version_no)` for the assessment and electronic
  receipt. At the counter, `paper_document.receipt` instead names a
  `fact_of_filing` receipt with both version columns null. The stamp date
  establishes the filing day before any amounts are captured.
- **Liability:** follow `liability_handoff.reference` to entries ordered by
  `sequence`. Each `business_reference` is unique; a reversal names the
  earlier entry in `reverses`. See [handoff storage](../internal/filing/migrations/00030_liability_handoff.sql).

## Daily processing

The [daily runner](../internal/filing/daily.go) uses the pack's statutory
local day. Reads can show time-based transitions before the jobs persist them.

1. Extend the horizon, open windows, mark overdue duties and issue reminders.
2. Escalate long-overdue duties and request non-filer cases. A stale relief
   hold view prevents case requests. Recalculate due dates.
3. Process submission batches, sweep pending assessments and run post-filing
   checks, including employee TIN checks against the registry.
4. Build [performance snapshots](../api/guide.md#filing-performance-report).
   A report read never starts a build.

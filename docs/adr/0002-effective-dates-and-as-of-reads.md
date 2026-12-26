# ADR 0002. Effective dates and as-of reads

Status: Accepted

Date: 2026-12-22

## Context

REG-020 in the Registry PRD v1.2 (private, held outside this repository) requires historical reconstruction. The [history service](../../internal/registration/taxpayer_history_service.go) already accepts a day and a recording cutoff. Its [queries](../../internal/registration/taxpayer_history_store.go) share a repeatable-read snapshot, but still join registration details directly. [Membership](../../internal/registration/type_service.go) and [effective permissions](../../internal/registration/parent_service.go) take a day alone. A backdated registration can change the answer for March without changing what an officer knew in April.

## Decision

### Use two times for correctable business facts

Use bitemporal reads for taxpayer attributes, ownership, parent and registration states, type details, exemptions and cadence. Apply the same rule to return amendments and ledger postings when those modules arrive. Keep current rows for live work. In the same transaction append immutable revisions with identity, effective interval, recording instant, reason and any superseded revision. Preserve unaffected intervals. Reuse [history](../../internal/audit/history.go) where it contains these facts.

- `date` is a calendar day in the pack zone. Use inclusive start and exclusive end, with an open end allowed. Same-day activation and closure leave history but no membership. Convert inclusive last days at the boundary. The [reference validator](../../internal/countrypack/validate.go) accepts UTC and includes the pack's final day.
- `recorded_at` is an inclusive RFC 3339 cutoff, normalised to UTC at microsecond precision. Read the [injected clock](../../internal/clock/clock.go) once for defaults. Use that instant for an omitted cutoff and its pack-local day for an omitted date. Return both resolved values. Never backdate the recording instant.
- In one repeatable-read snapshot, discard revisions recorded after the cutoff, then select the version covering the day per fact. Apply supersessions only within their effective span. The last committed transition wins a same-day tie. Serialise revisions per record and order transitions within each revision. A correction recorded on 16 April effective 1 March is invisible at the 15 April cutoff and visible at its own instant.

Use effective dates alone within an immutable [pack edition](0003-shared-core.md). Keep operational leases, delivery attempts and read audits on recorded time alone.

### Before Filing

Publish the Registry read contract in [E16](../../specs/roadmap-v1.2.md#epic-e16--publish-the-registrys-cross-module-contract). Authorise and audit at request time. Distinguish historical eligibility from permission to act today. Missing evidence or an unreadable source blocks a decision. Never fill a gap with current state.

Require a scoped snapshot and ordered [facts](0001-module-boundaries-and-event-contracts.md) carrying both times and revision links. Subscribe before taking the snapshot, discard covered revisions and resynchronise on a gap. Prove a rebuilt view matches the owner across a late correction. Filing must specify how amendments supersede returns and how accepted VAT filing reaches Registry for [dormancy checks](../../specs/registry-build-pack.md#r9--lifecycle).

## Consequences

- **Benefits.** An auditor can reproduce a prior decision and separately see its corrected basis.
- **Costs.** Owners retain old versions, index both times and track projection progress. A wall-clock cutoff alone cannot establish delivery order.

## Alternatives considered

- **Effective dates alone.** Late evidence would silently change earlier answers.
- **Two times on every table.** Operational records would acquire a second time with no business meaning.

# ADR 0003. A small shared core

Status: Accepted

Date: 2026-12-22

## Context

[Decimal](../../internal/domain/decimal.go) preserves nonnegative input. [Pack parsing](../../internal/countrypack/money.go) converts amounts to minor units. [Separation checks](../../internal/auth/auth.go) compare a decider with contributors, while [frequency review](../../internal/registration/frequency_service.go) checks roles and prior participants. Independent implementations of rounding, policy selection or quorum could produce different decisions for the same facts.

## Decision

Share four mechanisms. Keep transitions, eligibility, calculation formulas, evidence, persistence of decisions and [ledger posting](0004-ledger.md) with their owners.

1. **Money.** Add a signed value in `internal/domain` with currency, scale and exact integer minor units. Check bounds, use exact intermediates and reject mixed units, overflow and excess input precision. Preserve nonnegative input contracts. Keep rate precision separate. Round once at the rule's output boundary using pack policy (half up, ties away from zero in the example). Never use floats.
2. **Dated tables.** In `internal/countrypack`, validate unique row IDs and non-overlapping [intervals](0002-effective-dates-and-as-of-reads.md) per key. Reject gaps in required coverage. Select exactly one row on the rule's named business date. Refuse the decision if policy is missing. Archive each used [checksummed edition](../../internal/countrypack/pack_checksum.go) unchanged. Pin the edition, checksum, rule, row IDs, date and inputs with the decision. Replay those versions. A new determination appends fresh evidence.
3. **Approvals.** Use one pure evaluator in `internal/approval`. Pin the schedule and amount at submission. Select one lower-inclusive, upper-exclusive amount band or an explicit non-monetary chain. Each ordered level names a role and minimum distinct approvers. Reject unknown roles, missing makers, contributors, repeat signers across the chain and out-of-order votes. Never shorten an unreadable schedule. Recheck live scope, role and revision on each vote. The owner enforces uniqueness in storage and commits the final vote, transition and history together. Changed proposals require fresh votes.
4. **Claimed jobs.** Share leases, checkpoints and retry control in `internal/jobs` under [ADR 0005](0005-peak-load-and-reporting.md). Modules supply item handlers and own their job rows.

### Keep dependencies one-way

Extend [depguard](../../.golangci.yml) with each new package. Keep `domain` standard-library only. Allow `approval` to import only the standard library and `domain`. Translate pack data to evaluator inputs at the caller. Jobs may use clock, store and pgx. Deny imports of slices, server or stubs from shared packages. Wire ports in `cmd/civiclevy`. No shared business tables or imports between slices.

Before Filing, prove Registry reuse and validate dated rate tables, bracket continuity and event-date selection against the pinned edition. Require [expert review](../../CONTRIBUTING.md#tax-rule-review) before adopting policy.

## Consequences

- **Benefits.** A single set of boundary and concurrency cases protects all callers.
- **Costs.** Owners must translate inputs, retain editions and migrate existing callers without changing established outcomes.

## Alternatives considered

- **Copy helpers per slice.** Fixes to separation or precision would have to reach every copy.
- **General workflow engine.** It would move domain transitions out of their explicit state machines.

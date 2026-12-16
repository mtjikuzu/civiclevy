# Roadmap: PRD v1.2 onto the build

The product reference is [PRD v1.2](prd/prd-v1.2.md) ([PDF](prd/prd-v1.2.pdf)), which defines REG-001 to REG-050.
The build contract is [the registry build pack](registry-build-pack.md) (R1 to R14) plus [ARCHITECTURE.md](../ARCHITECTURE.md).
This file maps one onto the other and defines the extended backlog (E1 to E11) that follows R14.

## Precedence

1. ARCHITECTURE.md and the build pack win on architecture, data model and scope for R1 to R14.
2. The PRD defines behaviour for the extended backlog; each E item names the REG ids it implements.
3. Every Given/When/Then case under a named REG id becomes at least one automated test.
4. Where the PRD names a mechanism the build does not use (for example bitemporal tables, the canonical 24-table schema or a specific HTTP status), implement the behaviour on the existing design and record the difference in the item's pull request.

## Decisions

- **Country.** The working country pack stays the fictional Republic of Example, so nothing claims to be legally current.
  The PRD's 16-state SADC cohort (section 7.2) is a later goal; any pack built from it is labelled illustrative and is not part of this backlog.
- **Pack format.** Packs stay JSON, validated and checksummed at startup as today; the PRD's YAML is a representation choice that needs no new dependency now.
- **Rule language.** Most jurisdiction rules are typed tables in the pack: thresholds, segmentation bands, filing frequencies, risk tiers.
  A small expression language is used only where a table cannot express the rule, mainly transition guards and eligibility conditions.
  That language is CEL ([cel-expr/cel-go](https://github.com/cel-expr/cel-go)): expressions are type-checked when the pack loads, have no I/O, and run under a cost limit.
  CEL is added once, in E0, and is the only new dependency this backlog allows.

## R1 to R14 coverage

| Build item | PRD requirements |
| --- | --- |
| R1 foundation | infrastructure for all |
| R2 country pack | core and pack separation (sections 1.4, 7.1), partly |
| R3 parties and self-service | REG-003, REG-015 (part) |
| R4 permanent TIN | REG-001, REG-002 |
| R5 duplicate prevention | REG-010, feeds REG-024 |
| R6 registration decisions | REG-017 (maker-checker part), REG-024, REG-025 (part) |
| R7 tax-type registration | REG-012, REG-027 |
| R8 segmentation | REG-013 |
| R9 lifecycle | REG-038 to REG-045 (states and dormancy) |
| R10 light traders | REG-006 (part) |
| R11 third-party validation | REG-004, REG-009 |
| R12 joint risk and customs | REG-018, REG-050 (part) |
| R13 audit and access | REG-017, REG-020 (part) |
| R14 public contract and proof | REG-019, OpenAPI contract (section 8.1, part) |

## Extended backlog

Items run in order unless their dependencies allow otherwise.
Each item is one pull request that keeps main green: build, tests, lint and the SonarQube quality gate, with coverage of at least 85% per package and 90% for new packages.
Migrations are append-only.

### E0 · Rule engine | Depends on R14

Add CEL guard expressions to the country pack: an expression type, load-time type checking against a declared input schema, a per-evaluation cost limit, and pack checksum coverage.
Move one existing hard rule that is a genuine condition (not a threshold) onto it as the first user.
- Given a pack with a guard that fails type checking, when the service starts, then startup fails naming the guard.
- Given a guard that exceeds the cost limit, when evaluated, then evaluation stops with a refusal and no state changes.

### E1 · Lifecycle events and outbox | REG-049, REG-014 | Depends on R14

Lifecycle state-change events (REG-014) through a transactional outbox for registry events and cross-module tasks (REG-049), written in the same transaction as the change it announces, with at-least-once delivery and idempotent consumers.

### E2 · Profile maintenance | REG-032 to REG-037, REG-021 | Depends on E0, E1

Maintenance requests with one open request per taxpayer (REG-032), field-level diffs (REG-033), legal-form and identity-document guards (REG-034, REG-035), representatives and shared bank accounts (REG-036), downstream cascades through the outbox (REG-037), and risk-tiered verification of profile changes (REG-021).

### E3 · Suspension and reactivation | REG-038 to REG-041 | Depends on E2

Suspension pipeline, notices and reactivation monitors, completing R9's lifecycle states.

### E4 · Deregistration and archival | REG-042 to REG-045 | Depends on E3

Clearance checks, deregistration decisions and archival, completing R9.

### E5 · Transfers | REG-046, REG-047 | Depends on E2

Inter-office and segment transfer with independent approval and full history.

### E6 · Officer-initiated and migrated records | REG-026, REG-023, REG-011 | Depends on E2

Ex-officio registration (REG-026), quarantine for migrated records (REG-023) and bulk register cleansing (REG-011).

### E7 · Structures and ownership | REG-031, REG-005 | Depends on E2

Branches, trade names and parent-subsidiary links (REG-031); beneficial ownership graph (REG-005).

### E8 · Tax agents and mandates | REG-016 | Depends on E2

Agent registration, scoped mandates, expiry and revocation.

### E9 · Verifiable certificates | REG-048 | Depends on E1

Registration certificates as signed verifiable credentials with QR verification and revocation status.

### E10 · Special taxpayers and filing frequency | REG-007, REG-029, REG-030, REG-028 | Depends on E0

Diplomatic and international-organisation taxpayers and refund certificates (REG-007, REG-029, REG-030); filing-frequency escalation driven by pack rules (REG-028).

### E11 · Exchange and open data | REG-008, REG-022 | Depends on E1

Exchange-of-information and CRS metadata (REG-008) and open data with the migration toolkit (REG-022).

### E12 · Bring the early build up to v1.2 | REG-002, REG-003, REG-010, REG-024, REG-025 | Depends on E0

R1 to R6 were built from the build pack before v1.2 arrived; this item closes the gaps v1.2 adds to them.
- Full taxpayer taxonomy with subtype-specific mandatory fields and ISO 20275 legal-form codes (REG-003); today only individual and organisation exist.
- More exact duplicate keys (company registration number, bank account, LEI) and scored fuzzy name matching with pack-configured block and advisory thresholds, replacing the one-edit name rule (REG-010).
- A send-back disposition for duplicate review (REG-024) and a legal-advice hold with its own clock (REG-025).
- An optional 1:1 linked customs trader id (REG-002).

## Not in this backlog

The 16 SADC country packs, machine-learning risk scoring (the deterministic part of REG-018 is in R12), and anything outside the Taxpayer Registry module.

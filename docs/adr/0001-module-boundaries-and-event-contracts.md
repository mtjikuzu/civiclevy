# ADR 0001. Module boundaries and event contracts

Status: Accepted

Date: 2026-12-22

## Context

CivicLevy runs as one Go service backed by PostgreSQL. The [import rules](../../ARCHITECTURE.md#import-rules-enforced-by-depguard) and [depguard configuration](../../.golangci.yml) restrict dependencies between domain slices. Go import checks alone cannot prevent one module from reading another's tables or deciding its business rules.

Registry already has two ways to record work in the transaction that approves a change. For example, [amendment follow-ups](../../internal/registration/followup.go) can both enqueue a destination-specific Filing request in [internal/outbound](../../internal/outbound/outbound.go) and append a year-end notice to the [transactional CloudEvents 1.0 outbox](../../internal/outbox/outbox.go). For external exchanges, [internal/external](../../internal/external/dispatch.go) gates delivery through a receiver port with a [local test stub](../../internal/external/dispatch_test.go).

[Registry's deregistration model](../../internal/registration/deregistration_filing_model.go) calculates final period dates and defines Filing instructions. The [roadmap](../../specs/roadmap-v1.2.md) covers ordered truncation and restoration for simulated Filing, including rollback safety (E14s), and lifecycle routing through the subscription dispatcher (E14u). Before building Filing, we need to decide who owns period calculations and specify what consumers can rely on.

## Decision

### Give each module its own data and rules

Keep one deployment as a modular monolith. Retain the import rules and give each module its own PostgreSQL schema and database role. Only the owning module may read or write its tables. Modules communicate exclusively through published, versioned events and a small set of published, versioned query APIs.

For new cross-module work, publish facts. For example, Registry reports that a VAT registration was deregistered effective 18 June or that its filing frequency changed to quarterly from 1 July. Filing derives the affected periods, including any truncation, restoration or short stub period. Where a provisional change matters, publish the case opening and subsequent withdrawal or rejection so Filing can reverse its own decision.

Each consumer maintains a local projection of the Registry data it needs. Filing builds its registration view from events and uses it for routine checks without calling Registry each time. Existing outbound instructions remain in place until a roadmap item explicitly migrates them.

### Establish the contracts before building Filing

Use [Epic E16](../../specs/roadmap-v1.2.md#epic-e16--publish-the-registrys-cross-module-contract) to define the boundary.

- Track resumptions by registration and month (E16a). Standardise identifiers, business keys and duplicate rules (E16b).
- Publish logical channels, events, instructions and task messages in the planned `api/asyncapi.yaml` with JSON Schemas (E16c). CI must check producers and subscriptions against the catalogue, including pack templates.
- Give payloads explicit schema identifiers and versions. Define compatible changes, require a new version for breaking changes and check current and legacy fixtures against real builders and receivers (E16d).

Every message has a stable identity across retries and a separate ordering key, the canonical registration ID or taxpayer ID for the record. Preserve order per key. Delivery is at least once. Each consumer must apply a message idempotently, for example by recording its identity in the same transaction as the local update.

### Keep transport replaceable

Write facts to the outbox in the Registry transaction. Relay only committed events through a broker-neutral publisher interface backed initially by in-process dispatch. Filing, Customs, Refunds and Compliance subscribe independently. Adding a subscriber requires no change to Registry business code.

When separate deployments, independent scaling or replay justify a broker, connect the relay to Kafka or a lighter option such as NATS JetStream. Publish to one topic per record kind. Use the canonical ordering key as the Kafka partition key and enforce contract compatibility in a schema registry. The contracts and ownership rules apply with either transport.

## Consequences

- **Benefits.** Filing can change its calendar rules independently. Local views avoid repeated synchronous calls. A retained Kafka log would let new consumers rebuild views and support audit and analytics.
- **Costs.** Each module must manage schema permissions, projection lag, retries and recovery. Teams must maintain compatibility checks and support legacy instructions during migration. A broker would add retention, monitoring and operational costs.

## Alternatives considered

- **Adopt Kafka now.** Replay is useful, but operating a cluster for one deployment would still leave data ownership and payload compatibility unresolved. Defer that expense until consumers need it.
- **Keep Registry-computed Filing instructions.** This fits the simulated receiver today, but every new cadence or final-period rule would require Registry changes. Filing should own those decisions.

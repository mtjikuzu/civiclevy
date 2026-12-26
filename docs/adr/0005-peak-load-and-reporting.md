# ADR 0005. Peak load, background work and reporting

Status: Accepted

Date: 2026-12-22

## Context

The [daily scheduler](../../cmd/civiclevy/scheduler.go) starts catch-up and timed work. [Registry's daily pass](../../internal/registration/daily_service.go) locks its run row across several stages in one transaction. [Delivery](../../internal/delivery/store.go) already uses expiring leases. [Statistics](../../internal/statistics/service.go) runs an [aggregate query](../../internal/statistics/store.go) on the store [wired for requests](../../cmd/civiclevy/main.go). A full scan or a backlog of notices can compete with a deadline surge.

## Decision

### Reserve capacity for interactive work

Keep one deployment. The owning service commits the decision, evidence and [outbox facts](../../internal/outbox/outbox.go) together in [one transaction](../../internal/store/store.go). Relay after commit. Give interactive requests, workers and reports separate bounded connection pools and timeouts within the database limit. Reserve capacity for interactive traffic and time-critical delivery. Cap worker concurrency and page sizes. At saturation, throttle bulk work first and retain its backlog durably.

### Claim work before processing it

Use the [shared runner](0003-shared-core.md) for new batches. A timer, catch-up or manual request for the same job, scope and business window must converge on one durable run. Commit a unique claim before processing. For asynchronous HTTP submissions return 202 and a scoped status link. Renew leases in separate short transactions. Reclaim only expired work and change the token. Check ownership under lock in every commit so a displaced worker cannot write.

Freeze the input cutoff. Page by stable key. Commit each item with its deduplication key, effects, history, outbox and progress. Record failures separately after rollback. Retry transient failures with bounded backoff, isolate exhausted items and report partial completion. Preserve required stage order and [per-key delivery order](0001-module-boundaries-and-event-contracts.md).

### Serve bounded reports

Build owner-scoped snapshots off the request path. Publish only complete versions with their cutoff and measure lag. Use authorised event projections for cross-module reports. Rebuild and compare totals at a common cutoff before switching versions. If the freshness requirement cannot be met, report unavailability. Never fall back to a live scan or use a report for clearance.

### Before Filing

Rehearse deadline submissions alongside catch-up, bulk notices and report refresh. Include a penalty run before enabling that workload. Measure latency, errors, pool waits, oldest queued item, retries, projection lag and drain time through worker loss and recovery. Check the targets in section 10 of the Registry PRD v1.2 (private, held outside this repository) under load, including 2,000 registration and lookup requests per second and public lookup p99 at or below 150 ms. Set and demonstrate Filing throughput, latency and recovery budgets before launch.

## Consequences

- **Benefits.** Work can resume after interruption while live requests retain capacity.
- **Costs.** Pools share CPU and storage. Operators must tune limits, monitor lag and recover failed items.

## Alternatives considered

- **Run batches inline.** A slow recipient or scan would hold request resources.
- **Split deployments immediately.** Separate processes still need durable claims and database budgets. Scale out when measurements justify it.

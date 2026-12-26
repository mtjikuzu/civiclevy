# ADR 0004. Ledger ownership and corrections

Status: Accepted

Date: 2026-12-22

## Context

Registry checks balances through a [read port and local adapter](../../internal/registration/suspension_adapters.go). The adapter keys fixtures by tax type and returns zero for an absent fixture. The [closure simulation](../../internal/registration/deregistration_clearance_service.go) requires a separate Accounting confirmation matching the case, registration and refund request. Delivery acknowledges receipt only. The simulation does not post money or supply a ledger snapshot for clearance under REG-044 in the Registry PRD v1.2 (private, held outside this repository).

## Decision

### Keep Registry a reader

Request a dated snapshot for the canonical registration and currency. Return the cutoff, source revision, debit and credit components, net amount, reserved and available credit, and any active plan. Distinguish explicit zero from unavailable, incomplete or stale evidence. Block mandatory checks on the latter and recheck before finalisation. Task receipt proves delivery only. Require a matching business confirmation for settlement.

### Before Accounting

Specify and test the following invariants against synthetic journals before accepting postings.

- Accounting owns the journal. Register exactly one authorised source and one posting handler for each movement kind. Reject unknown kinds and competing routes. For example, Filing supplies the assessed liability and the settlement owner supplies payment evidence. Neither writes balances.
- Post balanced debit and credit lines per currency with positive [money](0003-shared-core.md) amounts and explicit sides. On the taxpayer account, debit increases debt and credit reduces it. An assessment debits, a settled payment credits and a paid refund debits. Refunding 30 from 100 of credit leaves 70 of credit. Reserve spendable credit under lock so it cannot also fund another payment.
- Serialise competing allocations per account. Enforce uniqueness on `(source, kind, business reference)` at journal level, independent of delivery ID. Identical retries return the original result. Changed content conflicts. Commit all lines, evidence, [effective and recording times](0002-effective-dates-and-as-of-reads.md), history and outbox in one transaction. Downstream books apply each journal once under the [event contract](0001-module-boundaries-and-event-contracts.md).
- Forbid updates and deletes in storage. Correct by appending a linked, reasoned journal with opposite sides once, then a replacement if required. Preserve the original period and record any adjustment in an allowed posting period. Derive statements and balances from the journal. Reconcile rebuilt totals by currency, account and source against control accounts and settlement evidence.

Prove direction, competing refunds, concurrent duplicate delivery, rollback, reversal replay and historical reconstruction. Resolve posting rights on suspended accounts and closed-period policy in the Accounting specification.

## Consequences

- **Benefits.** Every change has an attributable source and a reproducible balance effect.
- **Costs.** Corrections add rows. Contended accounts need serialisation and projections need reconciliation.

## Alternatives considered

- **Mutable balances with audit logs.** A correction could erase its original accounting effect.
- **Posting in every producer.** Two routes could book the same movement independently.

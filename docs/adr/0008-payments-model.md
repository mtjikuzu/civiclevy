# ADR 0008. The Payments model

Status: Accepted

Date: 2026-12-28

## Context

[ADR 0004](0004-ledger.md) gives Accounting sole responsibility for postings. [ADR 0007](0007-accounting-model.md) leaves settlement outside the ledger: until Release 4 a simulated sender supplies cleared-payment, refund and plan evidence, and Accounting only consumes it. The Payments & Refunds Module PRD v1.0 requires a real module that captures and manages money in and money out. See [the Payments PRD reference](../../specs/prd/payments-prd-README.md) for the requirement range.

This ADR records where the Payments module sits, what it owns and how it reaches the ledger.

## Decision

### One module, its own store and source

Payments is a module in the existing service. It owns the `payments` schema, its own runtime role and migration set, and the outbox source `urn:civiclevy:payments`. It publishes versioned events under [ADR 0001](0001-module-boundaries-and-event-contracts.md) and its own catalogue.

Payments holds no foreign keys to, and has no read or write privilege on, the Accounting schema. It asks for ledger facts through a published query port and reads published events. No cross-module table access is needed.

Payments owns settlement as a business process: payment orders, recorded payments and receipts, refund claims and their payouts, instalment plans, and payout accounts and batches. Accounting still owns every posting, every journal and every balance. Payments changes no balance and never writes a journal or a ledger line.

### Instruct the ledger by event

Payments tells Accounting what happened by sending versioned instructions from `urn:civiclevy:payments`: cleared payment evidence, problem reports, refund reservation and payout instructions, delay interest, tourist refunds, and plan activation and termination. Accounting answers each instruction with one published reply or `instruction_refused`, deduplicated on the instruction reference. A retry reuses the same reference and returns the original result; changed content under one reference conflicts.

Accounting owns the effects. It holds credit first, allocates in pack order, reserves credit under the account lock, applies the mandatory set-off before a refund, raises the refund payable, books and unwinds plan markers and posts every entry. Payments records the outcome only from the reply and never assumes one before it arrives.

### Orders, payments and receipts

Payments builds one payment order per open liability from Accounting's `liability_settlement_changed` event and from nothing else. An order carries the open amount by component, the due date and a payment reference number with a check digit. A later event for the same liability replaces the amounts and keeps the number. A settled or void liability closes its order.

A recorded payment carries its channel, bank day, amount, bank reference and payment reference number, and stays pending until it clears. Only a cleared payment publishes `payment_cleared`, once. A channel and bank reference reused with different content is refused. A cleared payment that matches no order is still sent on, so Accounting can hold the money in suspense. Receipts are built from Accounting's allocation or suspense answers; a receipt for money in suspense names no taxpayer account. Problem instruments, including dishonoured cheques, are reported to Accounting as problem payments and follow its verification and reversal.

### Refund claims

A refund claim applies to an account's refundable credit for a tax type the pack marks refundable, at or above the pack payout floor, and only to a payout account the registry reports as verified. An accepted claim asks Accounting to reserve the credit for the claim reference. Submission for approval is refused while a verification hold is active. Approval uses the shared evaluator with pack bands by amount, and a maker cannot approve their own claim.

On the final approval Payments sends `refund_approved`. Accounting posts the mandatory set-off and raises the payable for the residual. Payments records the set-offs and closes the claim with no payout when the residual is zero. A confirmed payout sends `refund_disbursed`; a failed or recalled payout sends the matching instruction so Accounting returns the money to the taxpayer's credit. Delay interest is instructed to Accounting, which calculates and posts it.

Tourist refund claims follow the same pattern: capture, the pack's checks, inspection when required, and a payout instruction that makes Accounting post the tourist refund.

### Instalment plans

A plan is simulated and approved under the shared evaluator with the pack's floors, down payment, term, methods, interest and default rules. It becomes active once its down payment clears and Accounting returns `plan_booked` with the instalment liabilities. A payment that targets the plan is allocated by Accounting to instalments in due order.

A missed instalment after the grace period, or an officer's proposal, opens termination. Approved termination sends `plan_terminated`, and Accounting unwinds the plan and raises any accelerated liability. Accounting's `plan_settled` completes the plan. Payments publishes completion, default and termination for Enforcement and never computes those postings itself.

### Payout accounts and batches

Payments owns payout accounts, their verification status, payout batches and disbursement records. A payout account must be verified before a refund or tourist claim can use it. A batch groups approved payouts, carries its own states and records each attempt. A batch result only causes the per-refund instruction Accounting expects; a batch itself moves no balance.

### One bank file intake

The service has one bank file intake: Accounting's statement intake and its parsers, which load `bank_statement` and `bank_statement_line` after checking the sequence, opening balance, totals and duplicate entries. Payments does not add a second upload path. It reads the imported lines as evidence to find and clear payments and to raise problem payments. A statement line alone never creates a receipt and never changes a balance; only cleared payment evidence sent to Accounting can do that.

### Message families and the simulated sender

The simulated Payments sender currently publishes to `urn:civiclevy:payments` from its own outbox while `CIVICLEVY_PAYMENTS_MODE` is `simulated`. The real module takes that source over one message family at a time as each family is built: payment clearing and problem reports, refund instructions, plan instructions and tourist refunds. For each family, the real and simulated builders share one contract and must produce equal messages on the shared fixtures before the family is switched.

When the mode is not `simulated`, the simulated intake route is refused. A payment reference already used under the source cannot be reused with different content, because the ledger's identity is the source and reference. The simulated sender remains as a test double after the takeover.

## Consequences

Payments can grow its own workflows, approvals, payout accounts and batches without touching the ledger's schema or balance logic. Every settlement fact still reaches balances through one versioned contract, so the modules can be replayed and compared. The cost is that Payments must handle asynchronous replies and refuse to act on unconfirmed ledger outcomes, and a lost or delayed instruction leaves the business record waiting rather than guessing.

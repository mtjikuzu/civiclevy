# Payments

Payments owns money coming in and money going out. It is the settlement owner that [ADR 0004](adr/0004-ledger.md) leaves outside the ledger and the model recorded in [ADR 0008](adr/0008-payments-model.md). The [roadmap](../ROADMAP.md) places the real module in Release 4. Today a simulated sender stands in so Accounting can consume cleared-payment, refund and plan evidence.

## What Payments owns

- **Payment orders** for open liabilities, with payment reference numbers, built only from Accounting's `liability_settlement_changed` event.
- **Recorded payments and receipts.** A payment moves from pending to cleared before it publishes `payment_cleared`; receipts are built from Accounting's allocation or suspense answers.
- **Problem payments**, including dishonoured instruments, reported to Accounting for verification and reversal.
- **Refund claims** and their approval, summary cover of set-offs, payout, failure and recall.
- **Instalment plans** with their simulations, approvals, down payments, termination and completion.
- **Tourist refunds** with capture, pack checks, inspection and payout.
- **Payout accounts and batches**, their verification and disbursement attempts.

## Payout accounts

The taxpayer owner registers an account online with the account identifier,
holder name and a step-up proof. A proof is a one-time code the owner received
on a contact channel on file. Payments checks it through the `StepUp` port and
never accepts the registration stub that accepts any non-blank text. Online
registration of a holder that is not the taxpayer is refused. A payments
officer at a branch may record such an account with a pack basis and evidence
digest; it needs two officer approvals from the pack's `third_party_account`
schedule before verification.

The pack's `payments.payoutAccounts` scheme validates the identifier. Payments
seals the full identifier with `protected.Seal`, indexes it with
`protected.BlindIndex` and keeps no copy in clear. Reads show only the last four
characters. Reading the identifier in clear is a protected read with an audit
record. Verification is a separate step, so a new account starts `unverified`.

## What stays with Accounting

Accounting owns every posting, journal, balance, allocation, reservation and plan marker. Payments changes no balance and has no privilege on the Accounting schema. It asks for ledger facts through a published query port and instructs Accounting with versioned events from `urn:civiclevy:payments`. Accounting answers each instruction with one published reply or `instruction_refused`. A retry reuses the instruction reference; a changed payload under the same reference conflicts. See [ADR 0007](adr/0007-accounting-model.md) for the ledger side.

## One bank file intake

Bank statement files enter the service once, through Accounting's statement intake and parsers. Payments does not add a second upload path. It reads the imported statement lines as evidence to find and clear payments and to raise problem payments. A statement line alone never creates a receipt and never changes a balance. See [the Accounting overview](accounting.md) for the intake.

## Current state: the simulated sender

Until the real module is built, a simulated Payments sender publishes from `urn:civiclevy:payments` through its outbox. Only a `service` principal can `POST /api/v1/simulated-payments/messages`, and only while `CIVICLEVY_PAYMENTS_MODE=simulated`; any other mode returns `403 simulated_sender_disabled`. The sender accepts clearance evidence, problem reports, refund instructions and plan instructions. It never captures or posts money. See the [API guide's Simulated Payments section](../api/guide.md#simulated-payments) for the request shape and examples.

## Taking over the simulated sender

The real Payments module takes the source over one message family at a time as each family is built. For each family, the real and simulated builders share one contract and must build equal messages on the shared fixtures before it is switched. The simulated sender stays as a test double afterwards. [ADR 0008](adr/0008-payments-model.md#message-families-and-the-simulated-sender) records the decision.

## Where to read next

- [ADR 0008](adr/0008-payments-model.md) for the module boundary and decisions.
- [Payments PRD reference](../specs/prd/payments-prd-README.md) for the private specification's title, version and requirement range.
- [Accounting](accounting.md) for the ledger that consumes Payments evidence and instructions.

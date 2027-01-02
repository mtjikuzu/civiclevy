# Payments

Payments owns money coming in and money going out. It is the settlement owner that [ADR 0004](adr/0004-ledger.md) leaves outside the ledger and the model recorded in [ADR 0008](adr/0008-payments-model.md). The [roadmap](../ROADMAP.md) places the real module in Release 4. The simulated sender remains as a test double; each message family can be switched to the real module so it alone publishes that family's evidence.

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

## The simulated sender

A simulated Payments sender publishes from `urn:civiclevy:payments` through its
outbox. It stays as a test double after a family moves to the real module. Only
a `service` principal can `POST /api/v1/simulated-payments/messages`, and only
while `CIVICLEVY_PAYMENTS_MODE=simulated`; any other mode returns `403
simulated_sender_disabled`. A message whose sender family is already `real`
returns `403 family_switched` and appends nothing. The sender accepts clearance
evidence, problem reports, refund instructions, plan instructions and tourist
refund payouts. It never captures or posts money. See the [API guide's Simulated
Payments section](../api/guide.md#simulated-payments) for the request shape and
examples.

## Taking over the simulated sender

The real Payments module takes the source over one message family at a time as each family is built. For each family, the real and simulated builders share one contract and must build equal messages on the shared fixtures before it is switched. The simulated sender stays as a test double afterwards. [ADR 0008](adr/0008-payments-model.md#message-families-and-the-simulated-sender) records the decision.

There are four families: `clearing` (cleared payment evidence and problem
reports), `refund` (refund instructions), `plan` (plan instructions) and
`tourist_refund` (tourist refund payouts). Each family starts `simulated` and
moves to `real` once. `GET /api/v1/payment-sender-families` lists the families,
their state and the ledger work still open for each family.

The steps for one family are:

1. The simulated intake reads the family's row under a shared row lock in the
   same transaction that appends its message. If the family is `real`, the
   intake answers `403 family_switched` and appends nothing.
2. Check `GET /api/v1/payment-sender-families`. While Accounting holds open
   work in flight for the family, the takeover route answers `409
   work_in_flight` and lists the references. Settle or release that work before
   taking over. A family that is already `real` answers `409
   family_already_real`. Active plan markers and open refund work are the
   exception: the plan and refund families take them over through adoption,
   described below.
3. When no work is in flight, `POST
   /api/v1/payment-sender-families/{family}/takeover` locks the family's row
   exclusively and switches it to `real` in the same transaction. No message of
   that family can be appended beside the takeover: a simulated message either
   appends before the switch or is refused with `family_switched`.
4. After the switch, `POST /api/v1/payment-sender-families/{family}/adoptions`
   creates the Payments record around an existing reference. This real route
   refuses a family that is still `simulated` with `409 family_not_switched`.
   Adoption wraps the supplied reference; it does not mint a new one.

### The plan family

The `plan` family carries `plan_activated` and `plan_terminated`. Switching it
to `real` hands the module every plan the simulated sender left in the ledger.
Active plan markers do not refuse the takeover; adoption below carries each
one into Payments.

Adopting a plan reference does more than wrap it. Payments reads the ledger's
plan position and its whole instalment list through the published plan facts
query, in schedule order. When Payments has no plan record for that reference,
it creates one from those facts: the account, registration, taxpayer, tax type
and currency come from the ledger, and every instalment keeps its number, due
day, liability reference and amount. An active ledger plan becomes `active`
and keeps its booked liability references. A plan the ledger has already
settled becomes `completed`. Adopting the same reference again returns the
existing record and does not rewrite the plan. If Payments already holds a
record for that reference, adoption brings its state and booked instalment
references into line with the ledger without replacing the saved schedule.

The real module then follows the plan in the ledger. A payment that targets
the plan settles instalments in due order, and when the last instalment is
paid the ledger marks its plan marker settled and publishes one
`plan_settled`. The module consumes that event, moves the plan to `completed`
once, records the completion history and publishes `plan_completed`.
Redelivery of the settled event changes nothing.

Once the family is `real`, the simulated route answers `403
family_switched` and appends nothing for `plan_activated` and
`plan_terminated`.

### The clearing family

The `clearing` family carries `payment_cleared` and `payment_problem_reported`.
Before it moves to `real`, one `liability_backfill` run must have finished.
The run walks open liabilities through Accounting's published query and
writes the same liability facts and payment orders as a live settlement event,
so liabilities that existed before the module are payable through it. Open
liabilities and their payment orders do not block takeover; until a backfill
run is finished, takeover answers `409 backfill_incomplete`.

Takeover also answers `409 work_in_flight` while Accounting holds an
outstanding problem payment on a receipt from this source. A problem in
`reported`, `verified` or `reversed` state is outstanding and its problem
reference appears in the conflict detail. Verify or close the report before
taking over; a closed problem no longer blocks the switch.

Once the family is `real`, the simulated route refuses `payment_cleared` and
`payment_problem_reported` with `403 family_switched` and appends nothing. The
real module records a payment and sends one `payment_cleared` per cleared part
under the same contract. Adopting a clearing reference records the existing
reference in Payments without minting a new reference or ledger receipt. The
same six payments sent on the configured channels through the simulated sender
and through the module leave equal ledger receipts, allocations and balances.

A receipt exists only after cleared evidence reaches Accounting. A taxpayer
whose payment is recorded or cleared in the module but whose evidence has not
yet reached the ledger still shows the assessed tax as owed, so the registry's
deregistration balance gate does not pass. Once the ledger posts the receipt
and settles the account, the gate reads the ledger balance and passes with
`zero_balance`. The registry keeps no balance of its own.

### The tourist_refund family

The `tourist_refund` family carries `tourist_refund_paid`, the instruction that
makes Accounting post a paid tourist claim on the general ledger. Takeover has
no backfill step and no ledger work in flight of its own, so the family moves
to `real` through the general steps above. Once it is `real`, the simulated
route refuses `tourist_refund_paid` with `403 family_switched` and appends
nothing.

The claim reference is the instruction reference Accounting deduplicates on.
When the simulated sender has already paid a claim reference, Accounting holds
one general posting for that reference. A later real payout for the same claim
reference with different money or paying account is refused with
`instruction_reference_conflict` and posts nothing, while a repeat of the same
content still returns the original answer. The real module records the claim
payout as `paid`, publishes `tourist_claim_paid` and sends `tourist_refund_paid`
under the same contract as the simulated sender.

### The refund family

The `refund` family carries every refund instruction: reservations, reductions,
hold releases, cancellations, approval, disbursement, agency offsets, failures,
recalls, delay interest and verification deposits. Takeover has no backfill
step and open refund work does not refuse it. Adoption carries the work the
simulated sender left in the ledger into Payments.

Adopting a refund reference wraps that same reference as a Payments refund
claim without minting a new one. Payments reads the ledger's refund facts and
takes the account, taxpayer, registration, tax type and currency from them,
then selects the taxpayer's verified payout account. A reference the ledger
holds as an active reservation becomes a `reserved` claim for the reserved
amount. A reference the ledger has already approved with a raised payable
becomes an `awaiting_funding` claim that keeps its set-offs, net residual and
voucher number. Adoption requires a verified payout account and refuses a
taxpayer that already has another open claim. Adopting the same reference
again returns the existing record and does not rewrite the claim, and a
reference the ledger does not hold answers `404`.

The adopted claim then follows the real module's ordinary path. A refund
officer recommends it and an approver in the pinned band decides it. Final
approval sends `refund_approved` for the claim reference; the module records
the ledger's set-offs and residual from `refund_ready`. Funding moves the claim
to `queued`, a prepared and released payout batch sends `refund_disbursed` when
the bank status file settles the instruction, and Accounting posts one refund
settlement for the reference. Redelivery of the answer changes nothing; the
claim moves to `paid` once and the ledger keeps one settlement.

Once the family is `real`, the simulated route answers every refund message
with `403 family_switched` and appends nothing. In particular a simulated
`refund_disbursed` receives `403 family_switched` and releases no second
settlement.

All four families can now be switched to `real`. The simulated Payments sender
stays only as a test double in simulation mode and refuses every message of a
`real` family.

## Scale rehearsal

`cmd/civiclevy-rehearse` measures Payments latency and scale against an
isolated, migrated and seeded copy of the deployment database. It is an
operator tool and does not run in CI. Point it at a disposable copy because it
creates payment records, a statement and its lines.

```sh
export DATABASE_URL='postgres://.../isolated_copy'
export CIVICLEVY_PAYMENT_PROVIDER_CALLBACK_KEYS='{"example_bank":"secret"}'
go run ./cmd/civiclevy-rehearse -schema /path/to/pain.001.001.09.xsd
```

The database must hold at least one issued payment order. The command measures
the public reference lookup, a fresh signed provider callback acknowledgement
and risk scoring at the 99th percentile. It then loads a 100,000-line CSV
statement through Accounting's statement intake with automatic matching
enabled, builds a 25,000-instruction payout file, and validates that generated
file against the operator's ISO 20022 schema with `xmllint`. The sample and
size flags exist for a short smoke run; the defaults use the full figures.
Every measure is printed beside its target and the command exits non-zero when
a target is missed or validation fails.

| Measure | Target |
| --- | --- |
| Reference lookup, 99th percentile | at most 200 ms |
| Provider callback acknowledgement, 99th percentile | at most 500 ms |
| Risk scoring, 99th percentile | at most 50 ms |
| Statement intake and matching | 100,000 lines within 5 minutes |
| Payout file build | 25,000 instructions within 60 seconds |
| Payout file schema validation | passes against the supplied schema |

### Last result

Recorded on 31 December 2026 from a disposable seeded local copy with a
structural schema stand-in. Repeat the schema check with the operator's
official schema before launch.

| Measure | Last result |
| --- | --- |
| Reference lookup, 99th percentile | 1.35 ms |
| Provider callback acknowledgement, 99th percentile | 12.91 ms |
| Risk scoring, 99th percentile | 18 µs |
| Statement intake and matching | 100,000 lines, 0 matched, 41.29 s |
| Payout file build | 25,000 instructions, 201.15 ms |
| Payout file schema validation | passed |

### Deployment notes

Replication and recovery are deployment properties rather than command
measures. Run PostgreSQL with synchronous streaming replication to at least
one standby in a separate failure domain, plus encrypted base backups and WAL
archiving for point-in-time recovery. The recovery point target is no lost
committed payment, receipt, ledger fact or outbox event. The recovery time
target is a ready service within 15 minutes. Rehearse restoration on an
isolated copy with the same pack edition, deployment settings and migration
version before launch.

## Upgrading a database with a duplicate card receipt

A card payout reserves its receipt when it is recorded, and migration
`00211` enforces that with a unique index on the receipt digest. A database
that ran an older build can already hold two card payouts with the same
`evidence_sha256`, for example when a desk officer pasted one receipt for two
claims. The index cannot be built over them, so the upgrade is refused before
any Payments migration runs. A new installation is not affected.

**Check before upgrading.** With the new build and the database's
`DATABASE_URL`, run:

```sh
civiclevy upgrade-preflight
```

The command only reads. It exits 0 and prints `no blockers found` when the
upgrade can proceed. It exits 1 and lists every receipt digest recorded on
more than one card payout, with each claim, amount, state, recording officer
and time, when it cannot. Payouts by cash desk are not affected.

**What a blocked start looks like.** The service keeps listening, `/healthz`
answers 200 and `/readyz` answers 503. The start-up log carries `database
initialisation failed` with `payments upgrade blocked` and the first receipts
and claims. Payments stays at its earlier migration version and no data has
changed, so nothing needs to be rolled back.

**Reconcile each receipt.** Compare the listed payouts with the card
processor's records and decide which claim the receipt really belongs to. Every
other payout on that digest needs its own genuine receipt digest, the SHA-256
of the receipt the processor issued for it, in lowercase hexadecimal. Take a
database backup, then run this as the schema owner (`civiclevy_owner` or a
superuser), one payout at a time. The service's own role has no right to change
this column, by design:

```sql
BEGIN;
UPDATE payments.tourist_payout
   SET evidence_sha256 = '<the payout''s own 64-digit receipt digest>'
 WHERE claim = '<claim reference>'
   AND mode = 'card'
   AND evidence_sha256 = '<the shared digest>';
COMMIT;
```

The statement must change exactly one row. It does not touch the claim, the
amount or the ledger. Record the correction, who made it and the processor
evidence in your change log. Do not invent a digest, and do not delete a
payout. If a payout has no receipt of its own, for example because the card was
never charged for it or was charged twice, settle that with the finance owner
and the processor first. The upgrade stays blocked until every card payout
holds a digest of its own.

**Finish.** Run `civiclevy upgrade-preflight` again until it exits 0, then
restart the service. Migrations `00211` to `00213` apply, `/readyz` answers 200
and Payments reports its new migration version.

## Where to read next

- [ADR 0008](adr/0008-payments-model.md) for the module boundary and decisions.
- [Payments PRD reference](../specs/prd/payments-prd-README.md) for the private specification's title, version and requirement range.
- [Accounting](accounting.md) for the ledger that consumes Payments evidence and instructions.

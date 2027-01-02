# CivicLevy API guide

This is the readable API reference for CivicLevy, the taxpayer registry and tax
administration core. It describes the same API as the machine-readable OpenAPI
3.1 document [`openapi.yaml`](./openapi.yaml) in this folder. Where prose and
code disagree, the code is authoritative; `openapi.yaml` is checked against the
running router, Go DTOs and status constants by automated drift tests.

Every name, identifier, email address, token, date and reference in this guide
is synthetic and illustrative. Nothing here is a real person, real taxpayer, real
credential or production secret.

## Running the documented surface

The service is one Go binary backed by PostgreSQL. Protected routes are mounted
behind one authentication middleware, one request-id middleware and one panic
recoverer. The public `/healthz` and `/readyz` probes are operational endpoints,
not business operations, and are deliberately excluded from the API reference.

A checker or auditor assigned to the taxpayer can request
`GET /api/v1/taxpayers/{tin}/history?date=2024-06-30&recorded_at=2026-12-15T12:00:00Z`.
Keep `date` fixed and move the inclusive `recorded_at` cutoff to compare what was
known before and after a correction. The response masks protected values and
identifies the profile, bank, direct ownership and tax registration versions.
Both successful and refused reads are audited.

A service assigned to the current office and segment can request
`GET /api/v1/registrations/{registration_reference}/snapshot` with the same
`date` and `recorded_at` parameters. Use the canonical type registration
reference. The reply gives the parent and type revisions, declaration version,
frequency and historical eligibility for that registration. The registration
ends on the exclusive `effective_end`. The declaration includes `details_end`.
Treat `missing_evidence` as an undecided result. Only `eligible` confirms
eligibility on the requested day. Optional facts identify the taxpayer
(`taxpayer_reference`, `tin`), the party reference (`party_reference`), the
office and segment assigned at the cutoff (`office`, `segment`), the owner
principal (`owner_principal`) and, for income
tax types, the taxpayer's fiscal year end (`fiscal_year_end`). Old readers
ignore them, and missing evidence may omit them.

The registry reads each registration's balance from the Accounting ledger at
the evaluation instant. A suspension or closure balance gate, an office transfer
and a succession all take the ledger's answer at their own cutoff, so nothing
is posted to the registry. A registration with no ledger account reports
`balance_unavailable`, and a ledger whose import or reconciliation is unfinished
reports `balance_incomplete`.

When a closure case finds a net credit, the registry asks Accounting for a
refund with a `registry.tpn.refund_clearance` task. Delivering that task does
not clear the balance gate. Once Accounting has paid the refund, it confirms
with `POST /api/v1/registrations/{registration_reference}/refund-settlements`,
sending the task's `case_reference` and `refund_reference`. Repeating a matching
confirmation returns the confirmed refund unchanged. The next daily
recheck then passes the balance gate. A settlement that does not match a task
the registry sent returns 404.

Evidence uploads require local ClamAV with `/usr/bin/clamscan` and
current signatures. The service sends file bytes on standard input. If the
scanner or evidence store is unavailable, the upload returns 503.

Use `GET /api/v1/public/validity?number=...` without signing in. Supply one
TIN or VAT FIN. Individual TINs return only `valid` and `status`. Business TINs
and VAT numbers also show the registered business or trade `name` where available,
`effective_date` and any `cessation_date`. Only `active` is valid. Other public
statuses are `suspended`, `deregistered` and `inactive`. Unknown numbers return
`inactive`. Invalid input returns 422. Both client and overall rolling limits
apply. On 429 wait the number of seconds in `Retry-After`. An unavailable
disclosure grant returns 503.

Published business and VAT answers include a UTC `answer_time` and a fresh
`consultation_reference`. Verify the compact JWS with the trusted pack credential
public key for `kid`, requiring Ed25519 (`alg` of `EdDSA`) and `typ` of
`civiclevy-consultation+jws`. Check the signed `number` against the canonical
TIN or VAT FIN and `answer_time` against the response. The signed `result` must
match all remaining response fields after removing the time and reference.
A random `nonce` distinguishes simultaneous checks. The proof records the
answer at that instant. Individual TINs and inactive replies carry no proof.

The public issuer resource at `/credentials/status` returns a signed Bitstring
Status List 1.0 as `application/vc+jwt`. Fetch the shared list without a principal
or serial. Verify the list signature and issuer before reading the bit at the
certificate's signed `credentialStatus.statusListIndex`. A set bit means revoked.
An unavailable list leaves current status unknown. The endpoint exposes no
taxpayer records.

A certificate carries a public HTTPS link such as
`https://registry.example/v/CLREG-0123456789ABCDEF`. The QR uses version 4,
error correction M, mask 4 and a four-module quiet zone. The registry uses the
status list origin and rejects packs whose links exceed 62 bytes.

GET the link without a principal. The response contains only
`{"signature_valid":true,"current":false}` for an authentic revoked certificate.
Require both flags to be true to accept a certificate. The signature check binds
the issuer and serial to the signed payload. Current status comes directly from
the registry. An unknown or unsigned serial returns 404. A 503 means the check
is unavailable. Responses use `Cache-Control: no-store`.

Completing a profile amendment does not issue another registration credential.
The certificate replacement event handles reissue.

An electronic filing receipt is checked anonymously at
`GET /api/v1/filing-receipts/{reference}/verification`. The reply carries only
its `reference`, `status` (`valid` or `revoked`) and signed filing facts:
`taxpayer_reference`, `return_type`, `period_start`, `period_end`, `version`,
`filed_at`, `filed_on` and `digest`. It never returns a taxpayer name or any
amounts. An explicit revocation or a cancelled, withdrawn or rejected version
reports `revoked`. A counter receipt has no version and returns `404` here. An
unknown and a malformed reference answer the same `404`. The public lookup's
per-client and overall rolling limits apply; on `429` wait `Retry-After`
seconds. Responses use `Cache-Control: no-store`.

For local evaluation, synthetic authentication can be enabled:

```sh
DATABASE_URL="postgres:///civiclevy?host=/var/run/postgresql" \
CIVICLEVY_ADDR=":8080" \
CIVICLEVY_SYNTHETIC_PRINCIPALS=enabled \
go run ./cmd/civiclevy
```

With `CIVICLEVY_SYNTHETIC_PRINCIPALS=enabled`, the service maps trusted opaque
synthetic tokens in the `X-Synthetic-Principal` request header to principals.
When the switch is absent or has any other value, every business route answers
`401`. Callers never supply roles or offices themselves; unknown or missing
tokens answer `401`. A token whose active office is not assigned inside its
allowed offices answers `403`.

These are the synthetic tokens and identities the local demo resolver exposes
(all are fictional fixtures, not credentials):

| Token | Principal ID | Roles | Office | Offices |
| --- | --- | --- | --- | --- |
| applicant-1 | principal-applicant-1 | applicant | - | - |
| applicant-2 | principal-applicant-2 | applicant | - | - |
| accounting-a | principal-accounting-a | accounting_officer | A | A |
| accounting-supervisor-a | principal-accounting-supervisor-a | accounting_supervisor | A | A |
| maker-a | principal-maker-a | maker | A | A |
| maker-b | principal-maker-b | maker | B | B |
| supervisor-a | principal-supervisor-a | supervisor | A | A |
| supervisor-b | principal-supervisor-b | supervisor | B | B |
| commissioner-a | principal-commissioner-a | commissioner | A | A |
| checker-a | principal-checker-a | checker | A | A |
| checker-b | principal-checker-b | checker | B | B |
| auditor-a | principal-auditor-a | auditor | A | A |
| legal-officer | principal-legal-officer | legal_officer | A | A |
| fiu | investigator | financial_intelligence | - | - |
| service | principal-service | service | A | A |
| maker-unassigned | principal-maker-unassigned | maker | C | A |

`maker-unassigned` demonstrates the office check: its active office `C` is not
inside its allowed offices `A`, so the middleware answers `403`. The local
demo resolver also gives `checker-a`, `checker-b` and `auditor-a` the reviewer
field scope `/profile`, which allows them to read protected profile amendment
changes.
Health and readiness remain public and ignore the header.

Every response echoes a safe `X-Request-Id` header. If the caller supplies a
safe value of up to 128 letters, digits, `-`, `_` or `.`, it is echoed; otherwise
the service generates one. The same value appears as `instance` in problem
bodies and as `correlation_reference` on history entries.

## Access model

Protected routes require a principal resolved by the shared authentication
middleware; a principal without an assigned active office in scope receives
`403` with an `errors` issue at `/office` and reason `office_scope`. Above
that, each operation enforces a domain policy recorded in the
OpenAPI `x-access-policy` extension:

- **Applicant** (`applicant`): creates self-service drafts owned by its
  principal ID, reads and revises its own applications, and presents or
  converts its own pass. It never sees other applicants' records; non-owned
  lookups normally answer `404` to avoid disclosing existence.
- **Maker** (`maker`): creates assisted drafts and acts only in its active,
  pack-configured office; it can request pass revocation, propose taxpayer or
  type status changes, and raise tax type requests for a party in that office.
- **Checker** (`checker`): decides submitted, held or proposed work only in the
  matching serving office and only when not a contributor to the work
  (separation of duties enforced in the service and in the database). The
  review queue lists the checker's own office.
  Independent checkers and supervisors can POST `revision` and `reason` to `/api/v1/registrations/{id}/escalate`. This releases the claim and moves the work to `GET /api/v1/registrations/senior-queue`. Only an independent `senior_approver` can then approve, return or reject it. The example pack requires two different senior approvals for full registrations and profile amendments. A partial approval keeps the same revision held.
- **Auditor** (`auditor`): reads the timeline scoped to its active office;
  target filters must match that office.
- **Service** (`service`): runs daily due work and completes due type
  activations.
- **Owner or staff**: ordinary reads of drafts, applications, profiles, tax
  type memberships, segmentation, status and effective permissions allow the
  owner as well as a maker, checker or auditor in the serving office. Tax type
  requests, withdrawals, owner suspension or reactivation requests and
  application writes allow the owner or a maker in that office. Pass use and
  conversion are owner-only.

## Payload shapes

- A **Profile** carries identity document (`card` or `passport` with issuing
  jurisdiction and optional date-only expiry), synthetic evidence reference,
  addresses (`physical` and optional `postal`), contact, residence status and
  country, economic activity, sector, optional money string fields, employee
  count and trade intent. Money is an exact decimal string with at most 14
  whole digits and the pack's fractional digits (2 in the reference pack).
  Profile validation returns 422 problems with JSON Pointer field issues.
- An **Application** returns its reference, kind, purpose (`full`, `light`,
  `profile_amendment` or `conversion`), state, revision, owner, source, maker,
  office, pinned `pack_version`, lineage, `holds`, profile, selections,
  eligibility, timestamps, history, decisions and (for scoped staff)
  `candidates`, plus `pass`, `taxpayer`, `risk`, `risk_delivery` and
  `type_registrations` when those bindings exist. Hold reason codes include
  `possible_match`, `possible_match_confirmed`, `checks_pending` and provider
  verification pending/exhausted codes such as `civil_verification_pending`.
- A **digital_vat** submission enters independent review immediately. The
  reference pack allows 48 active hours. Applicant evidence and legal advice
  pause the same clock until all outstanding material arrives. Supervisors
  receive a warning if the deadline falls by the next scheduled daily run.
  Approval returns a single TIN with `simplified_vat_only: true`. Its `vat`
  registration permits simplified returns only. Filing signals suppress all
  other types, and later requests for those types are refused.
- A **Draft** carries the same reference, kind, purpose, revision, ownership,
  source, maker, office, pack version, profile, selections and history with
  state `draft`. A completeness result lists `missing` and `invalid` issues
  with pointers, reasons and safe details.
- A **TypeRegistration** carries its reference, taxpayer, type code, state,
  requested start date, requester, request time, voluntary flag, pack version,
  revision and effective `effective_start`/`effective_end` date-only days when
  activated (plus VAT filing frequency and first period start). Dated
  membership and effective-permission reads derive the state as of the
  requested date from append-only history.
  Each pending request follows the ordered `reviewChain` pinned from its tax
  type at submission. The reference pack uses `taxes.defaultReviewChain`
  with one checker. For `["checker", "supervisor"]`, the first approval
  keeps the request pending. A different supervisor completes approval.
  For a compulsory request with a single checker tier, an independent
  supervisor in the serving office may also approve. Only the current tier
  can reject, including on compulsory requests. Later status changes always
  require an independent checker, regardless of how the type was registered.
  A same-office supervisor can POST a
  question and revision to the request's `legal-referrals` route. The legal
  queue identifies the request by `registration`. A verified opinion clears
  that hold and notifies the referring supervisor.
- A **TaxpayerStatusView** shows the parent status, revision, dated effective
  permissions, reasoned status requests, history, activity dates, inactive
  days and outstanding local requests that block deregistration. A
  **TimelinePage** shows business changes with keyset pagination;
  **ProgressView** is the applicant-safe projection omitting actor, office and
  internal detail. Every error is the RFC 9457 problem shape above.

## Checking an identity before submission

An applicant or maker can POST to `/api/v1/parties/identity-checks` while
entering a document. For example:

```json
{"kind":"individual","issuing_country":"HOME","document_kind":"card","document_number":"000000001"}
```

For an organisation, use the incorporation country and omit `document_kind`.
An incomplete key returns `complete: false`. A match against a pending, active
or archived record in any office returns `409` without identifying the holder.
This check neither creates a draft nor reserves the key. You can still save
the draft. Submission checks again and routes exact matches to review.

## Application evidence

After saving the profile, POST to `/api/v1/parties/drafts/{id}/evidence` with
`revision`, an alphanumeric `reference`, `media_type` and base64 `content`.
Include `issued_on` and `expires_on` for dated proof. The example pack accepts
PDF, PNG and JPEG up to 5 MiB. GET the draft to see verified SHA-256 digests.
To replace a clean file on a draft, include its current file version as
`replaces`. The old version remains available to authorised officers. Upload
proof again for a new application revision.

A clean scan sets `verified` for integrity and starts officer review at
`review_state: attached`. POST the application `revision`, file `version` and
`action` to `/api/v1/parties/drafts/{id}/evidence/{reference}`. An independent
checker can `verify`, `reject` with a `reason`, or record a paper `receipt`.
Approval requires verified proof for every mandatory catalogue entry. A paper
receipt never changes the decision. The registration checklist reports
rejections first, then missing mandatory evidence, pending review and completion.

A scoped maker or checker can use the `link` action and GET the returned
`url` as the same officer before `expires_at`. The service audits downloads
and refusals.

## Clearance task notices

A service, maker or checker with an assigned active office in scope can
read `GET /api/v1/task-notices/{id}`. Use the positive numeric notice ID,
not the case reference. Check `deadline`, `acknowledgement_state` and
`escalation_state`. The daily job escalates overdue unacknowledged tasks.

POST to `/api/v1/task-notices/{id}/acknowledge` without a body to acknowledge
receipt. The same roles and office check apply to both operations. A refused
acknowledgement leaves the notice eligible for escalation. Repeating an
authorised acknowledgement keeps the original acknowledgement time.
If you use `Idempotency-Key`, use a separate key for each notice. Reusing
a key for another notice returns `409`. If the first call is still running,
the `409` includes `Retry-After`; wait before retrying the same request.
Acknowledgement does not confirm payment of a refund.

## Closure review

For a taxpayer or a single tax type, pass the current `review_revision` as
`revision` to the review action. It starts at 1. An independent checker can
`send-back` a pending case with a reason. Its maker can `hold` a pending or
returned case with a reason while waiting for the applicant. Both states
keep the reservation and gates. The maker uses `resubmit` to resume daily
processing and recheck clearance immediately. For an owner declaration,
the latest confirming officer handles maker actions. All confirming officers
are excluded from checker actions.

In the proposal's `verification` object, `ground: duplicate_record` requires
`surviving_tin` and `ground: administrative_closure` requires
`decision_reference`. Neither ground calls the external register.

To withdraw a pending taxpayer status request, the owner or a scoped maker
POSTs a `reason` to `/api/v1/taxpayers/{tin}/status-requests/{request}/withdraw`.
If you send `revision`, use the taxpayer status revision, not `review_revision`.
Withdrawal releases the lock. For terminal deregistration it also queues a
restoration instruction to Filing. Replaying the withdrawal does not queue another.

## Opening a transfer

Opening a transfer reserves the taxpayer without changing the home office.
Choose one of three requests:

- The owner, or a scoped maker, POSTs a physical `address` and a `reason` to
  `/api/v1/taxpayers/{tin}/transfers/relocation`. The destination must fall
  inside the pack district polygon or, for an organisation, be confirmed by the
  simulated business register. A destination in the current office is refused;
  use an ordinary address amendment instead.
- A scoped maker or checker POSTs `to_office`, `to_segment`, `promote`, a
  verified `address` and a `reason` to
  `/api/v1/taxpayers/{tin}/transfers/authority` for a promotion or demotion.
- A scoped maker or checker POSTs a target `segment`, an optional `office` and a
  `reason` to `/api/v1/taxpayers/{tin}/transfers/segment-change`.

Each opened case reserves the taxpayer, so a second request answers `409` until
the case closes. A refused request opens nothing and takes no reservation. The
daily run also opens one case for each approved strategic-sector amendment,
routed to the pack's large-taxpayer office and segment, and reports it as an
`open_promotion_transfers` step. A promotion that meets an existing reservation
waits for a later run. The sending office's supervisor reads pending cases at
`/api/v1/transfers/supervisor-queue`, and the owner or scoped staff read a
taxpayer's cases and reservation holder at `/api/v1/taxpayers/{tin}/transfers`.

## Handing over and accepting a transfer

```text
pending (sending office)
  |-- withdraw or reject --> withdrawn or rejected
  |-- approval blocked --> still pending
  `-- approve --> transferred (destination can read the dossier)
                    |-- reject --> rejected
                    `-- accept --> accepted (home office changes)
```

A supervisor in the sending office who did not request the transfer POSTs the
case `revision` they reviewed to `/api/v1/transfers/{reference}/approve`. A
stale revision answers `409`. An open case, an unposted return or an
overdue unfiled period answers `409`, and each blocker is named in the
problem's `errors` (`/open_cases`, `/unposted_returns`, `/overdue_periods`).
The case stays pending and the destination office cannot read the dossier.
Once nothing blocks, the case becomes `transferred`: the destination office
can read the dossier and its evidence. Only supervisors can list
`/api/v1/transfers/acceptance-tasks`. Each sees incoming tasks for their
active office, or an empty list if none are pending. Accepting a specific
transfer outside the destination office returns `404` for a supervisor.
Draft returns, non-zero balances and unavailable warning sources come back
as `warnings` on the case and the task.

The destination supervisor then POSTs to `/api/v1/transfers/{reference}/accept`.
This moves the home office, releases the reservation, applies a verified
relocation address as a new profile revision and queues one replacement
certificate. The former office loses access to the dossier. When the pack
tracks paper archives, the destination supervisor can record the archive
barcode at `/api/v1/transfers/{reference}/archive-receipt`; acceptance never
waits for it. Before acceptance, the requester or a scoped maker can withdraw a
pending case, a sending supervisor can reject it, and after handover only a
destination supervisor can reject it.

## Dates, timestamps, revisions and retries

- **Date-only fields** are documented with `format: date` and use
  `YYYY-MM-DD` UTC calendar days with no time zone offset. `validFrom` through
  `validUntil` are inclusive pack validity days. A trading pass is valid from
  its inclusive `starts` day through the day before its exclusive `ends` day.
  Effective intervals use inclusive `effective_start` and exclusive
  `effective_end`. Audit timeline `from` is inclusive and `to` is exclusive;
  both accept a date-only day or an RFC 3339 instant.
- **Instants** are documented with `format: date-time` and are RFC 3339
  timestamps in UTC (for example `2026-12-15T12:00:00Z`).
- **Expected revision**: mutating application, draft, pass, type and status
  operations carry an integer `revision`. The caller sends the current expected
  revision; a mismatch answers `409` with the problem envelope. A new draft or
  application revision increments the revision as documented on each operation.
- Staff reads use the current office, district and assigned segment. A principal
  without explicit grants inherits the active office district and the pack's
  regional segments. A transfer changes the assignment on acceptance.
  Identity numbers, phones and bank references show at most four trailing
  characters. Names show the first name and initials. Emails show one character
  and the domain. To see one full field, POST a field and purpose to
  `/api/v1/taxpayers/{tin}/reveal`. This audited read requires the field's
  configured role, rejects idempotency keys and returns only the requested value.
- A supervisor with current dossier access can POST to
  `/api/v1/taxpayers/{tin}/emergency-grants` with another officer's principal ID,
  action `read`, a purpose, justification and an `expires_at` within the pack limit.
  On GET of that dossier, send the reference in `Emergency-Grant` and the
  matching purpose in `Emergency-Purpose`. Each request checks the exclusive
  expiry. Security receives an alert at issuance and on each successful use.
  Masking, field reveals and write permissions remain unchanged.
- **Retries**: Mutating POST and PUT operations on the party and registration surfaces
  accept an optional `Idempotency-Key` header. The key is scoped to the
  authenticated principal and to the request's method, path, query and body.
  Repeating the same key and content returns the stored response without
  running the command again. Reusing a key with different content answers
  `409`. A reservation still in progress answers `409` with
  `Retry-After: 1`. After a lost response, retry with the same key and content.
  The database commits the command and its replay response together. A retry
  can take over an abandoned reservation after one second. An active database
  transaction keeps ownership until it ends. A `5xx` response rolls back the
  command and allows a retry. GET and HEAD are
  safe and repeatable. Decision POSTs without an idempotency key are not
  repeatable after success: retrying with the old revision returns `409`.
- If PostgreSQL aborts a transaction because of a deadlock or serialization
  failure, the API returns `503` with `Retry-After: 1` and
  `errors[0].reason` set to `transaction_retry`. Wait at least one second
  before repeating the same request with its original key. The server does
  not automatically repeat the command.
- **Errors**: every non-2xx response is `application/problem+json` (RFC 9457)
  with `type`, `title`, `status`, optional `detail`, `instance` (request id)
  and, for validation failures, conflicts and forbidden refusals that name a
  rule, `errors` entries carrying a JSON Pointer `pointer`, stable machine
  `reason` and safe `detail`. A plain forbidden refusal has no `errors`.
  Domain codes map to `bad_request` 400, `unauthorized` 401, `forbidden` 403,
  `not_found` 404, `conflict` 409, `invalid` 422 and `unavailable` 503. Malformed JSON, unknown
  fields or multiple JSON values are 400. A body over 1 MiB is 413 except for
  evidence uploads, which allow a larger base64 envelope, and bank statement
  uploads, which use the configured statement upload limit (64 MiB by default). Panics
  become a safe 500. Example validation problem:

```json
{
  "type": "about:blank",
  "title": "Unprocessable Entity",
  "status": 422,
  "detail": "validation failed",
  "instance": "req-example-1",
  "errors": [
    {
      "pointer": "/profile/birth_date",
      "reason": "future_date",
      "detail": "must not be in the future"
    }
  ]
}
```

- **Conflict problems**: every `409 Conflict` keeps `status: 409` and
  `detail: "conflict"` and adds `errors` with one entry. `pointer` is a JSON
  Pointer where a field applies (`/revision` for a stale optimistic-concurrency
  revision, for example) or the resource concerned otherwise. `reason` is one
  of the stable machine codes below, carried by the domain error at its source.
  `detail` is safe text and never carries internal or other-party data. Example:

```json
{
  "type": "about:blank",
  "title": "Conflict",
  "status": 409,
  "detail": "conflict",
  "instance": "req-example-1",
  "errors": [
    {
      "pointer": "/revision",
      "reason": "stale_revision",
      "detail": "revision does not match current application revision"
    }
  ]
}
```

Conflict reason codes (the same list is the `ConflictReason` enum in
`openapi.yaml`):

- `conflict`
- `stale_revision`
- `revision_conflict`
- `profile_superseded`
- `invalid_state`
- `already_voted`
- `budget_not_approved`
- `budget_version_stale`
- `credit_reserved`
- `mode_sunset`
- `till_already_open`
- `cashier_has_open_till`
- `till_not_open`
- `cheque_blocked`
- `till_not_reconciled`
- `deposit_receipt_missing`
- `operator_licence_expired`
- `operator_bond_expired`
- `batch_already_loaded`
- `exit_not_validated`
- `cash_cap_exceeded`
- `claim_already_paid`
- `payment_reference_expired`
- `order_closed`
- `channel_not_in_effect`
- `work_in_flight`
- `family_already_real`
- `family_not_switched`
- `payment_reference_conflict`
- `payment_already_cleared`
- `payment_not_cleared`
- `receipt_not_ready`
- `batch_already_released`
- `digest_mismatch`
- `status_file_already_loaded`
- `payout_already_settled`
- `backfill_incomplete`
- `journal_lock_active`
- `statement_already_loaded`
- `statement_sequence_incomplete`
- `unexplained_difference`
- `reconciliation_locked`
- `suspense_not_unallocated`
- `entry_already_reversed`
- `not_allowed`
- `already_resolved`
- `taxpayer_not_active`
- `taxpayer_not_full`
- `application_not_active`
- `application_held`
- `application_already_open`
- `application_state_refused`
- `draft_kind_mismatch`
- `draft_state_not_editable`
- `pack_edition_not_effective`
- `pack_edition_outside_validity`
- `idempotency_key_conflict`
- `idempotency_in_progress`
- `ERR_TIN_REUSE_FORBIDDEN`
- `review_already_claimed`
- `review_not_claimed`
- `review_claim_mismatch`
- `step_up_required`
- `invoice_already_claimed`
- `claim_already_open`
- `information_outstanding`
- `refund_hold_active`
- `credit_not_posted`
- `breaker_active`
- `interest_pending`
- `payout_account_unverified`
- `payout_account_cooling_off`
- `third_party_not_allowed`
- `verification_attempts_exhausted`
- `verification_expired`
- `one_time_code_invalid`
- `tier_route_missing`
- `tier_route_mismatch`
- `tier_already_cleared`
- `independent_review_required`
- `supporting_evidence_required`
- `bank_verification_required`
- `automated_match_not_allowed`
- `duplicate_identity`
- `resolution_not_allowed`
- `reservation_conflict`
- `maintenance_request_open`
- `bank_confirmation_required`
- `account_reference_sequence_exhausted`
- `account_suspended`
- `closure_already_pending`
- `confirmation_required`
- `closure_paused`
- `closure_review_state_refused`
- `closure_already_decided`
- `taxpayer_status_refused`
- `missing_proof`
- `deregistration_refund_rejected`
- `ground_verification_not_terminal`
- `outstanding_local_request`
- `tax_type_already_reserved`
- `type_status_already_pending`
- `type_activation_blocked`
- `type_not_due_for_activation`
- `type_start_prevents_closure`
- `type_outside_pack_validity`
- `type_state_refused`
- `type_status_refused`
- `type_status_paused`
- `suspension_clearance_required`
- `suspension_locked`
- `suspension_checks_stale`
- `suspension_case_closed`
- `suspension_state_refused`
- `clearance_blocked`
- `check_not_exhausted`
- `check_stale`
- `check_result_conflict`
- `ownership_state_refused`
- `representative_role_already_registered`
- `role_change_already_pending`
- `role_change_refused`
- `mandate_cap_reached`
- `mandate_state_refused`
- `mandate_expired`
- `mandate_already_exists`
- `mandate_kind_not_configured`
- `client_kind_cap`
- `role_not_verified`
- `kind_not_configured`
- `walk_in_authority_missing`
- `walk_in_authority_incomplete`
- `transfer_state_refused`
- `open_case`
- `unposted_return`
- `overdue_unfiled_period`
- `pending`
- `rejected`
- `blocked_missing_proof`
- `transfer_segment_unchanged`
- `relocation_address_missing`
- `replacement_duplicate_review`
- `replacement_already_pending`
- `replacement_document_missing`
- `replacement_verification_failed`
- `replacement_document_changed`
- `replacement_candidate_changed`
- `replacement_state_refused`
- `frequency_conflict`
- `change_set_conflict`
- `programme_conflict`
- `programme_state_refused`
- `evidence_catalogue_conflict`
- `customs_code_conflict`
- `customs_code_already_linked`
- `taxpayer_already_has_customs_code`
- `customs_party_state_refused`
- `accreditation_status_conflict`
- `accreditation_programme_conflict`
- `legal_referral_conflict`
- `legal_advice_required`
- `secondary_identifier_conflict`
- `refund_state_refused`
- `lane_not_lower`
- `arrears_below_plan_floor`
- `arrears_above_plan_ceiling`
- `returns_outstanding`
- `plan_already_active`
- `plan_not_active`
- `down_payment_not_cleared`
- `prior_default`
- `pass_state_refused`
- `compulsory_registration_state_refused`
- `succession_state_refused`
- `succession_already_applied`
- `notice_delivery_state_refused`
- `credential_already_exists`
- `credential_state_transition_invalid`
- `tin_range_exhausted`
- `protected_read_replay_forbidden`
- `evidence_conflict`
- `field_packet_conflict`
- `bank_account_in_use`
- `duplicate_hold`
- `registration_not_eligible`
- `registration_view_not_ready`
- `rule_missing`
- `obligation_cancelled`
- `obligation_not_open`
- `obligation_waived`
- `return_already_exists`
- `extension_already_open`
- `liability_settled`
- `liability_not_open`
- `plan_not_payable`
- `liability_under_hold`
- `write_off_extinguished`
- `write_off_already_reinstated`
- `extension_limit_reached`
- `handoff_not_refused`
- `extension_already_pending`
- `obligation_already_filed`
- `request_already_open`
- `request_changed`
- `draft_missing`
- `draft_not_valid`
- `batch_not_complete`
- `channel_not_allowed`
- `electronic_filing_required`
- `authority_initiated_not_cancellable`
- `version_in_flight`
- `target_not_same_taxpayer`
- `target_obligation_missing`
- `version_not_withdrawable`
- `return_already_filed`
- `nothing_changed`
- `deemed_not_eligible`
- `actual_return_exists`
- `count_mismatch`
- `discard_requires_other_version`
- `replay_unavailable`
- `report_not_ready`
- `capture_started`
- `capture_already_complete`
- `capture_not_allocated`
- `capture_pass_taken`
- `already_issued`
- `obligation_filed`
- `upload_in_progress`
- `job_running`
- `totals_not_current`
- `periods_not_closed`
- `year_not_ended`
- `year_close_not_open`
- `period_not_ended`
- `previous_period_open`
- `difference_open`
- `bank_reconciliation_missing`
- `suspense_unreviewed`
- `trial_balance_unbalanced`
- `departure_outside_window`
- `inspection_pending`
- `residency_rule_failed`

Forbidden refusals that name a rule carry `errors` with a JSON Pointer, a
stable machine reason and a safe detail. Forbidden reason codes (the same list
is the `ForbiddenReason` enum in `openapi.yaml`):

- `mandate_action_missing`
- `mandate_scope_missing`
- `office_scope`
- `role_missing`
- `owner_only`
- `maker_is_approver`
- `approver_is_funder`
- `role_not_in_band`
- `approval_level_missing`
- `simulated_sender_disabled`
- `family_switched`
- `separation_of_duties`
- `supervisor_is_cashier`
- `operator_cannot_validate`
- `not_claim_operator`
- `preparer_is_approver`
- `preparer_is_releaser`
- `approver_is_releaser`
- `signature_invalid`
- `callback_replayed`

## Operations

Each row below matches one operation in `openapi.yaml` (method, path template and
operationId). Path parameters use `{name}`. The OpenAPI document also records
each operation's `x-access-policy` roles, ownership, office scoping,
separation-of-duties rule, request/response schemas and synthetic examples.
A true `separation_of_duties` flag includes conditional identity checks.
For example, the officer who completed the first blind capture pass cannot
open the second. A treasury officer may list fundings but cannot fund a
claim they made or approved, or sign a batch containing that claim.

| Method | Path | operationId |
| --- | --- | --- |
| GET | `/api/v1/suspense-items` | `get_api_v1_suspense_items` |
| GET | `/api/v1/suspense-items/{item}` | `get_api_v1_suspense_items_item` |
| POST | `/api/v1/suspense-items/{item}/clearances` | `post_api_v1_suspense_items_item_clearances` |
| GET | `/api/v1/registrations/{registration_reference}/taxpayer-accounts` | `get_api_v1_registrations_registration_reference_taxpayer_accounts` |
| GET | `/api/v1/taxpayer-accounts/{account}` | `get_api_v1_taxpayer_accounts_account` |
| GET | `/api/v1/taxpayer-accounts/{account}/liabilities` | `get_api_v1_taxpayer_accounts_account_liabilities` |
| GET | `/api/v1/taxpayer-accounts/{account}/receipts` | `get_api_v1_taxpayer_accounts_account_receipts` |
| GET | `/api/v1/receipts/{receipt}` | `get_api_v1_receipts_receipt` |
| GET | `/api/v1/taxpayer-accounts/{account}/credits` | `get_api_v1_taxpayer_accounts_account_credits` |
| GET | `/api/v1/liabilities/{liability}` | `get_api_v1_liabilities_liability` |
| GET | `/api/v1/taxpayer-accounts/{account}/statement` | `get_api_v1_taxpayer_accounts_account_statement` |
| GET | `/api/v1/account-chains/{account}/verification` | `get_api_v1_account_chains_account_verification` |
| GET | `/api/v1/journals/{journal_reference}` | `get_api_v1_journals_journal_reference` |
| POST | `/api/v1/journals/{journal_reference}/reversals` | `post_api_v1_journals_journal_reference_reversals` |
| GET | `/api/v1/ledger-accounts` | `get_api_v1_ledger_accounts` |
| GET | `/api/v1/ledger-accounts/{code}` | `get_api_v1_ledger_accounts_code` |
| GET | `/api/v1/ledger-accounts/{code}/ledger` | `get_api_v1_ledger_accounts_code_ledger` |
| GET | `/api/v1/cash-journals/{bank_account}` | `get_api_v1_cash_journals_bank_account` |
| POST | `/api/v1/cash-lines/{line}/bank-reference` | `post_api_v1_cash_lines_line_bank_reference` |
| POST | `/api/v1/bank-reconciliations` | `post_api_v1_bank_reconciliations` |
| GET | `/api/v1/bank-reconciliations/{reconciliation}` | `get_api_v1_bank_reconciliations_reconciliation` |
| POST | `/api/v1/bank-statements` | `post_api_v1_bank_statements` |
| GET | `/api/v1/bank-statements/{statement}` | `get_api_v1_bank_statements_statement` |
| POST | `/api/v1/bank-statement-lines/{line}/match` | `post_api_v1_bank_statement_lines_line_match` |
| DELETE | `/api/v1/bank-statement-lines/{line}/match` | `delete_api_v1_bank_statement_lines_line_match` |
| POST | `/api/v1/bank-statement-lines/{line}/explanation` | `post_api_v1_bank_statement_lines_line_explanation` |
| GET | `/api/v1/register/quality` | `get_api_v1_register_quality` |
| GET | `/api/v1/register/statistics` | `get_api_v1_register_statistics` |
| GET | `/api/v1/public/validity` | `getPublicValidity` |
| GET | `/api/v1/filing-receipts/{reference}/verification` | `get_api_v1_filing_receipts_reference_verification` |
| GET | `/api/v1/pack` | `get_api_v1_pack` |
| HEAD | `/api/v1/pack` | `head_api_v1_pack` |
| GET | `/api/v1/filing-derivation-comparisons` | `get_api_v1_filing_derivation_comparisons` |
| GET | `/api/v1/reports/filing-performance` | `get_api_v1_reports_filing_performance` |
| GET | `/api/v1/return-definitions` | `get_api_v1_return_definitions` |
| GET | `/api/v1/return-definitions/{return_type}` | `get_api_v1_return_definitions_return_type` |
| POST | `/api/v1/return-submission-batches` | `post_api_v1_return_submission_batches` |
| GET | `/api/v1/return-submission-batches/{batch}` | `get_api_v1_return_submission_batches_batch` |
| GET | `/api/v1/return-submission-batches/{batch}/items` | `get_api_v1_return_submission_batches_batch_items` |
| GET | `/api/v1/obligations/{obligation}` | `get_api_v1_obligations_obligation` |
| GET | `/api/v1/obligations/{obligation}/deemed-baseline` | `get_api_v1_obligations_obligation_deemed_baseline` |
| POST | `/api/v1/obligations/{obligation}/extension-requests` | `post_api_v1_obligations_obligation_extension_requests` |
| POST | `/api/v1/group-extension-requests` | `post_api_v1_group_extension_requests` |
| POST | `/api/v1/obligations/{obligation}/waiver-requests` | `post_api_v1_obligations_obligation_waiver_requests` |
| POST | `/api/v1/electronic-filing-waiver-requests` | `post_api_v1_electronic_filing_waiver_requests` |
| POST | `/api/v1/capture-discrepancies/{id}/resolution` | `post_api_v1_capture_discrepancies_id_resolution` |
| POST | `/api/v1/deemed-assessments` | `post_api_v1_deemed_assessments` |
| PUT | `/api/v1/deemed-assessments/{id}` | `put_api_v1_deemed_assessments_id` |
| POST | `/api/v1/deemed-assessments/{id}/submission` | `post_api_v1_deemed_assessments_id_submission` |
| GET | `/api/v1/filing-requests/{request}` | `get_api_v1_filing_requests_request` |
| GET | `/api/v1/filing-requests/{request}/members` | `get_api_v1_filing_requests_request_members` |
| POST | `/api/v1/filing-requests/{request}/decision` | `post_api_v1_filing_requests_request_decision` |
| POST | `/api/v1/filing-requests/{request}/withdrawal` | `post_api_v1_filing_requests_request_withdrawal` |
| GET | `/api/v1/filing-work` | `get_api_v1_filing_work` |
| GET | `/api/v1/liability-handoffs/{handoff}` | `get_api_v1_liability_handoffs_handoff` |
| POST | `/api/v1/liability-handoffs/{handoff}/retry` | `post_api_v1_liability_handoffs_handoff_retry` |
| POST | `/api/v1/filing-receipts/{reference}/prints` | `post_api_v1_filing_receipts_reference_prints` |
| GET | `/api/v1/registrations/{registration_reference}/obligations` | `get_api_v1_registrations_registration_reference_obligations` |
| GET | `/api/v1/taxpayers/{tin}/obligations` | `get_api_v1_taxpayers_tin_obligations` |
| POST | `/api/v1/obligations/{obligation}/nil-return` | `post_api_v1_obligations_obligation_nil_return` |
| POST | `/api/v1/obligations/{obligation}/review-clearances` | `post_api_v1_obligations_obligation_review_clearances` |
| POST | `/api/v1/obligations/{obligation}/returns` | `post_api_v1_obligations_obligation_returns` |
| GET | `/api/v1/returns/{return}` | `get_api_v1_returns_return` |
| POST | `/api/v1/returns/{return}/amendments` | `post_api_v1_returns_return_amendments` |
| POST | `/api/v1/returns/{return}/cancellation-requests` | `post_api_v1_returns_return_cancellation_requests` |
| PUT | `/api/v1/returns/{return}/draft` | `put_api_v1_returns_return_draft` |
| DELETE | `/api/v1/returns/{return}/draft` | `delete_api_v1_returns_return_draft` |
| POST | `/api/v1/returns/{return}/draft-imports` | `post_api_v1_returns_return_draft_imports` |
| POST | `/api/v1/returns/{return}/reattribution-requests` | `post_api_v1_returns_return_reattribution_requests` |
| POST | `/api/v1/returns/{return}/review-clearances` | `post_api_v1_returns_return_review_clearances` |
| POST | `/api/v1/returns/{return}/revision-requests` | `post_api_v1_returns_return_revision_requests` |
| POST | `/api/v1/returns/{return}/schedule-uploads` | `post_api_v1_returns_return_schedule_uploads` |
| GET | `/api/v1/schedule-uploads/{upload}` | `get_api_v1_schedule_uploads_upload` |
| POST | `/api/v1/returns/{return}/submission` | `post_api_v1_returns_return_submission` |
| POST | `/api/v1/returns/{return}/validation` | `post_api_v1_returns_return_validation` |
| GET | `/api/v1/returns/{return}/versions` | `get_api_v1_returns_return_versions` |
| GET | `/api/v1/returns/{return}/versions/{n}` | `get_api_v1_returns_return_versions_n` |
| GET | `/api/v1/returns/{return}/versions/{n}/assessment` | `get_api_v1_returns_return_versions_n_assessment` |
| GET | `/api/v1/returns/{return}/versions/{n}/comparison` | `get_api_v1_returns_return_versions_n_comparison` |
| GET | `/api/v1/returns/{return}/versions/{n}/corrections` | `get_api_v1_returns_return_versions_n_corrections` |
| GET | `/api/v1/returns/{return}/versions/{n}/receipt` | `get_api_v1_returns_return_versions_n_receipt` |
| POST | `/api/v1/returns/{return}/versions/{n}/withdrawal` | `post_api_v1_returns_return_versions_n_withdrawal` |
| POST | `/api/v1/paper-barcodes/decoding` | `post_api_v1_paper_barcodes_decoding` |
| POST | `/api/v1/paper-receipts` | `post_api_v1_paper_receipts` |
| GET | `/api/v1/paper-documents/{document}` | `get_api_v1_paper_documents_document` |
| POST | `/api/v1/paper-documents/{document}/capture-attempts` | `post_api_v1_paper_documents_document_capture_attempts` |
| GET | `/api/v1/paper-documents/{document}/discrepancies` | `get_api_v1_paper_documents_document_discrepancies` |
| POST | `/api/v1/paper-documents/{document}/discard` | `post_api_v1_paper_documents_document_discard` |
| POST | `/api/v1/paper-documents/{document}/intake-corrections` | `post_api_v1_paper_documents_document_intake_corrections` |
| POST | `/api/v1/paper-batches` | `post_api_v1_paper_batches` |
| GET | `/api/v1/paper-batches/{batch}` | `get_api_v1_paper_batches_batch` |
| POST | `/api/v1/paper-batches/{batch}/allocation-rejections` | `post_api_v1_paper_batches_batch_allocation_rejections` |
| POST | `/api/v1/paper-batches/{batch}/confirmation` | `post_api_v1_paper_batches_batch_confirmation` |
| POST | `/api/v1/paper-batches/{batch}/dispatch` | `post_api_v1_paper_batches_batch_dispatch` |
| POST | `/api/v1/paper-batches/{batch}/receipt` | `post_api_v1_paper_batches_batch_receipt` |
| POST | `/api/v1/obligations/{obligation}/prepopulated-returns` | `post_api_v1_obligations_obligation_prepopulated_returns` |
| POST | `/api/v1/prepopulated-returns/{id}/prints` | `post_api_v1_prepopulated_returns_id_prints` |
| POST | `/api/v1/parties/account-binding` | `post_api_v1_parties_account_binding` |
| POST | `/api/v1/parties/field-packets` | `post_api_v1_parties_field_packets` |
| POST | `/api/v1/parties/drafts` | `post_api_v1_parties_drafts` |
| POST | `/api/v1/parties/identity-checks` | `post_api_v1_parties_identity_checks` |
| GET | `/api/v1/parties/drafts/{id}` | `get_api_v1_parties_drafts_id` |
| PUT | `/api/v1/parties/drafts/{id}` | `put_api_v1_parties_drafts_id` |
| GET | `/api/v1/parties/drafts/{id}/completeness` | `get_api_v1_parties_drafts_id_completeness` |
| POST | `/api/v1/parties/drafts/{id}/evidence` | `post_api_v1_parties_drafts_id_evidence` |
| POST | `/api/v1/parties/drafts/{id}/evidence/{reference}` | `reviewEvidence` |
| GET | `/api/v1/parties/drafts/{id}/evidence/{reference}` | `downloadEvidence` |
| POST | `/api/v1/liabilities/{liability}/payment-extensions` | `post_api_v1_liabilities_liability_payment_extensions` |
| POST | `/api/v1/revenue-budgets` | `post_api_v1_revenue_budgets` |
| GET | `/api/v1/revenue-budgets/{budget}` | `get_api_v1_revenue_budgets_budget` |
| GET | `/api/v1/budget-execution` | `get_api_v1_budget_execution` |
| POST | `/api/v1/ledger-vouchers` | `post_api_v1_ledger_vouchers` |
| POST | `/api/v1/receipts/{receipt}/problem-reports` | `post_api_v1_receipts_receipt_problem_reports` |
| GET | `/api/v1/problem-payments/{problem}` | `get_api_v1_problem_payments_problem` |
| POST | `/api/v1/problem-payments/{problem}/verification` | `post_api_v1_problem_payments_problem_verification` |
| POST | `/api/v1/liabilities/{liability}/penalties` | `post_api_v1_liabilities_liability_penalties` |
| POST | `/api/v1/liabilities/{liability}/waivers` | `post_api_v1_liabilities_liability_waivers` |
| POST | `/api/v1/liabilities/{liability}/write-offs` | `post_api_v1_liabilities_liability_write_offs` |
| POST | `/api/v1/write-offs/{write_off}/reinstatements` | `post_api_v1_write_offs_write_off_reinstatements` |
| POST | `/api/v1/taxpayer-accounts/{account}/credit-reallocations` | `post_api_v1_taxpayer_accounts_account_credit_reallocations` |
| POST | `/api/v1/taxpayer-accounts/{account}/adjustments` | `post_api_v1_taxpayer_accounts_account_adjustments` |
| GET | `/api/v1/accounting-requests/{request}` | `get_api_v1_accounting_requests_request` |
| POST | `/api/v1/accounting-requests/{request}/submission` | `post_api_v1_accounting_requests_request_submission` |
| POST | `/api/v1/accounting-requests/{request}/decision` | `post_api_v1_accounting_requests_request_decision` |
| POST | `/api/v1/accounting-requests/{request}/cancellation` | `post_api_v1_accounting_requests_request_cancellation` |
| GET | `/api/v1/accounting-work` | `get_api_v1_accounting_work` |
| GET | `/api/v1/taxpayers/{taxpayer_reference}/account-balance` | `get_api_v1_taxpayers_taxpayer_reference_account_balance` |
| GET | `/api/v1/refundable-balances` | `get_api_v1_refundable_balances` |
| GET | `/api/v1/taxpayers/{taxpayer_reference}/account-statement` | `get_api_v1_taxpayers_taxpayer_reference_account_statement` |
| POST | `/api/v1/statement-issues` | `post_api_v1_statement_issues` |
| GET | `/api/v1/statement-issues/{issue}` | `get_api_v1_statement_issues_issue` |
| GET | `/api/v1/statement-issues/{issue}/verification` | `get_api_v1_statement_issues_issue_verification` |
| GET | `/api/v1/fiscal-years/{year}` | `get_api_v1_fiscal_years_year` |
| GET | `/api/v1/fiscal-years/{year}/financial-statements` | `get_api_v1_fiscal_years_year_financial_statements` |
| POST | `/api/v1/fiscal-years/{year}/closes` | `post_api_v1_fiscal_years_year_closes` |
| GET | `/api/v1/accounting-periods/{period}` | `get_api_v1_accounting_periods_period` |
| POST | `/api/v1/accounting-periods/{period}/closes` | `post_api_v1_accounting_periods_period_closes` |
| GET | `/api/v1/accounting-periods/{period}/trial-balance` | `get_api_v1_accounting_periods_period_trial_balance` |
| GET | `/api/v1/accounting-jobs` | `get_api_v1_accounting_jobs` |
| GET | `/api/v1/accounting-jobs/{run}` | `get_api_v1_accounting_jobs_run` |
| GET | `/api/v1/payment-jobs/{run}` | `get_api_v1_payment_jobs_run` |
| POST | `/api/v1/cash-office/payments` | `post_api_v1_cash_office_payments` |
| POST | `/api/v1/counter-payments` | `post_api_v1_counter_payments` |
| GET | `/api/v1/cheques` | `get_api_v1_cheques` |
| GET | `/api/v1/cheques/{cheque}` | `get_api_v1_cheques_cheque` |
| POST | `/api/v1/cheques/{cheque}/dishonour` | `post_api_v1_cheques_cheque_dishonour` |
| POST | `/api/v1/taxpayer-accounts/{account}/refund-claims` | `post_api_v1_taxpayer_accounts_account_refund_claims` |
| GET | `/api/v1/refund-claims/{claim}` | `get_api_v1_refund_claims_claim` |
| GET | `/api/v1/refund-claims/{claim}/risk-score` | `get_api_v1_refund_claims_claim_risk_score` |
| POST | `/api/v1/enrichment-answers/{request}` | `post_api_v1_enrichment_answers_request` |
| POST | `/api/v1/refund-claims/{claim}/withdrawal` | `post_api_v1_refund_claims_claim_withdrawal` |
| POST | `/api/v1/refund-claims/{claim}/information-requests` | `post_api_v1_refund_claims_claim_information_requests` |
| POST | `/api/v1/refund-claims/{claim}/information-requests/{number}/response` | `post_api_v1_refund_claims_claim_information_requests_number_response` |
| GET | `/api/v1/taxpayers/{taxpayer_reference}/refund-claims` | `get_api_v1_taxpayers_taxpayer_reference_refund_claims` |
| POST | `/api/v1/refund-claims/{claim}/verification-outcome` | `post_api_v1_refund_claims_claim_verification_outcome` |
| POST | `/api/v1/refund-claims/{claim}/lane-override` | `post_api_v1_refund_claims_claim_lane_override` |
| POST | `/api/v1/refund-claims/{claim}/recommendation` | `post_api_v1_refund_claims_claim_recommendation` |
| POST | `/api/v1/refund-claims/{claim}/decision` | `post_api_v1_refund_claims_claim_decision` |
| POST | `/api/v1/refund-fundings` | `post_api_v1_refund_fundings` |
| GET | `/api/v1/refund-fundings` | `get_api_v1_refund_fundings` |
| GET | `/api/v1/refund-interest-statements` | `get_api_v1_refund_interest_statements` |
| GET | `/api/v1/payout-batches` | `get_api_v1_payout_batches` |
| POST | `/api/v1/payout-batches` | `post_api_v1_payout_batches` |
| GET | `/api/v1/payout-batches/{batch}` | `get_api_v1_payout_batches_batch` |
| GET | `/api/v1/payout-batches/{batch}/file` | `get_api_v1_payout_batches_batch_file` |
| POST | `/api/v1/payout-batches/{batch}/withdrawal` | `post_api_v1_payout_batches_batch_withdrawal` |
| POST | `/api/v1/payout-batches/{batch}/signature` | `post_api_v1_payout_batches_batch_signature` |
| POST | `/api/v1/payout-batches/{batch}/cancellation` | `post_api_v1_payout_batches_batch_cancellation` |
| POST | `/api/v1/payout-status-files` | `post_api_v1_payout_status_files` |
| POST | `/api/v1/payout-instructions/{instruction}/outcome` | `post_api_v1_payout_instructions_instruction_outcome` |
| POST | `/api/v1/refund-circuit-breakers` | `post_api_v1_refund_circuit_breakers` |
| GET | `/api/v1/refund-circuit-breakers` | `get_api_v1_refund_circuit_breakers` |
| POST | `/api/v1/refund-circuit-breakers/{breaker}/lift` | `post_api_v1_refund_circuit_breakers_breaker_lift` |
| POST | `/api/v1/refund-circuit-breakers/{breaker}/lift/decision` | `post_api_v1_refund_circuit_breakers_breaker_lift_decision` |
| GET | `/api/v1/refund-verifications/{verification}` | `get_api_v1_refund_verifications_verification` |
| POST | `/api/v1/refund-verifications/{verification}/decision` | `post_api_v1_refund_verifications_verification_decision` |
| POST | `/api/v1/tourist-claims` | `post_api_v1_tourist_claims` |
| GET | `/api/v1/tourist-claims/{claim}` | `get_api_v1_tourist_claims_claim` |
| POST | `/api/v1/tourist-claims/{claim}/exit-checks` | `post_api_v1_tourist_claims_claim_exit_checks` |
| POST | `/api/v1/tourist-claims/{claim}/inspection` | `post_api_v1_tourist_claims_claim_inspection` |
| POST | `/api/v1/tourist-claims/{claim}/payout` | `post_api_v1_tourist_claims_claim_payout` |
| POST | `/api/v1/tourist-claim-batches` | `post_api_v1_tourist_claim_batches` |
| GET | `/api/v1/tourist-claim-batches/{batch}` | `get_api_v1_tourist_claim_batches_batch` |
| POST | `/api/v1/operator-reimbursements` | `post_api_v1_operator_reimbursements` |
| GET | `/api/v1/operator-reimbursements/{reimbursement}` | `get_api_v1_operator_reimbursements_reimbursement` |
| POST | `/api/v1/operator-reimbursements/{reimbursement}/closure` | `post_api_v1_operator_reimbursements_reimbursement_closure` |
| POST | `/api/v1/agency-claims` | `post_api_v1_agency_claims` |
| GET | `/api/v1/agency-claims/{agency_claim}` | `get_api_v1_agency_claims_agency_claim` |
| POST | `/api/v1/agency-claims/{agency_claim}/decision` | `post_api_v1_agency_claims_agency_claim_decision` |
| POST | `/api/v1/payout-accounts` | `post_api_v1_payout_accounts` |
| GET | `/api/v1/payout-accounts/{account}` | `get_api_v1_payout_accounts_account` |
| POST | `/api/v1/payout-accounts/{account}/dispute` | `post_api_v1_payout_accounts_account_dispute` |
| POST | `/api/v1/payout-accounts/{account}/suspension-lift` | `post_api_v1_payout_accounts_account_suspension_lift` |
| POST | `/api/v1/payout-accounts/{account}/verification` | `post_api_v1_payout_accounts_account_verification` |
| POST | `/api/v1/payout-accounts/{account}/third-party-approval` | `post_api_v1_payout_accounts_account_third_party_approval` |
| POST | `/api/v1/payout-account-links` | `post_api_v1_payout_account_links` |
| POST | `/api/v1/payout-account-links/{link}/approval` | `post_api_v1_payout_account_links_link_approval` |
| GET | `/api/v1/taxpayers/{taxpayer_reference}/payout-accounts` | `get_api_v1_taxpayers_taxpayer_reference_payout_accounts` |
| POST | `/api/v1/taxpayer-accounts/{account}/plan-simulations` | `post_api_v1_taxpayer_accounts_account_plan_simulations` |
| POST | `/api/v1/refund-operators` | `post_api_v1_refund_operators` |
| GET | `/api/v1/refund-operators/{operator}` | `get_api_v1_refund_operators_operator` |
| POST | `/api/v1/taxpayer-accounts/{account}/plans` | `post_api_v1_taxpayer_accounts_account_plans` |
| GET | `/api/v1/taxpayers/{taxpayer_reference}/plans` | `get_api_v1_taxpayers_taxpayer_reference_plans` |
| GET | `/api/v1/plans/{plan}` | `get_api_v1_plans_plan` |
| POST | `/api/v1/plans/{plan}/submission` | `post_api_v1_plans_plan_submission` |
| POST | `/api/v1/plans/{plan}/decision` | `post_api_v1_plans_plan_decision` |
| POST | `/api/v1/plans/{plan}/withdrawal` | `post_api_v1_plans_plan_withdrawal` |
| POST | `/api/v1/plans/{plan}/terminations` | `post_api_v1_plans_plan_terminations` |
| POST | `/api/v1/plan-terminations/{termination}/decision` | `post_api_v1_plan_terminations_termination_decision` |
| GET | `/api/v1/payment-reports/{kind}` | `get_api_v1_payment_reports_kind` |
| GET | `/api/v1/payment-health` | `get_api_v1_payment_health` |
| GET | `/api/v1/payment-instructions` | `get_api_v1_payment_instructions` |
| GET | `/api/v1/payment-channels` | `get_api_v1_payment_channels` |
| POST | `/api/v1/payment-orders` | `post_api_v1_payment_orders` |
| GET | `/api/v1/payment-orders/{order}` | `get_api_v1_payment_orders_order` |
| POST | `/api/v1/payment-orders/{order}/initiations` | `post_api_v1_payment_orders_order_initiations` |
| POST | `/api/v1/payment-orders/{order}/payment` | `post_api_v1_payment_orders_order_payment` |
| POST | `/api/v1/payment-orders/{order}/cancellation` | `post_api_v1_payment_orders_order_cancellation` |
| GET | `/api/v1/payment-parity-checks/{day}` | `get_api_v1_payment_parity_checks_day` |
| GET | `/api/v1/payments/{payment}` | `get_api_v1_payments_payment` |
| POST | `/api/v1/payments/{payment}/cancellation` | `post_api_v1_payments_payment_cancellation` |
| POST | `/api/v1/payments/{payment}/problem-reports` | `post_api_v1_payments_payment_problem_reports` |
| GET | `/api/v1/payment-receipts/{receipt}` | `get_api_v1_payment_receipts_receipt` |
| POST | `/api/v1/payment-receipts/{receipt}/copies` | `post_api_v1_payment_receipts_receipt_copies` |
| GET | `/api/v1/payment-receipts/{receipt}/verification` | `get_api_v1_payment_receipts_receipt_verification` |
| GET | `/api/v1/unmatched-bank-lines` | `get_api_v1_unmatched_bank_lines` |
| GET | `/api/v1/taxpayer-accounts/{account}/payment-orders` | `get_api_v1_taxpayer_accounts_account_payment_orders` |
| GET | `/api/v1/payment-references/{reference}` | `get_api_v1_payment_references_reference` |
| POST | `/api/v1/tills` | `post_api_v1_tills` |
| POST | `/api/v1/tills/{till}/sessions` | `post_api_v1_tills_till_sessions` |
| POST | `/api/v1/till-sessions/{session}/opening` | `post_api_v1_till_sessions_session_opening` |
| POST | `/api/v1/till-sessions/{session}/suspension` | `post_api_v1_till_sessions_session_suspension` |
| POST | `/api/v1/till-sessions/{session}/resumption` | `post_api_v1_till_sessions_session_resumption` |
| POST | `/api/v1/till-sessions/{session}/close` | `post_api_v1_till_sessions_session_close` |
| POST | `/api/v1/till-sessions/{session}/reconciliation` | `post_api_v1_till_sessions_session_reconciliation` |
| GET | `/api/v1/till-sessions/{session}` | `get_api_v1_till_sessions_session` |
| POST | `/api/v1/deposit-slips` | `post_api_v1_deposit_slips` |
| POST | `/api/v1/deposit-slips/{slip}/decision` | `post_api_v1_deposit_slips_slip_decision` |
| POST | `/api/v1/deposit-slips/{slip}/bank-receipt` | `post_api_v1_deposit_slips_slip_bank_receipt` |
| POST | `/api/v1/cash-offices/{office}/days/{day}/close` | `post_api_v1_cash_offices_office_days_day_close` |
| GET | `/api/v1/payment-sender-families` | `get_api_v1_payment_sender_families` |
| POST | `/api/v1/payment-sender-families/{family}/adoptions` | `post_api_v1_payment_sender_families_family_adoptions` |
| POST | `/api/v1/payment-sender-families/{family}/takeover` | `post_api_v1_payment_sender_families_family_takeover` |
| POST | `/api/v1/payment-providers/{provider}/callbacks` | `post_api_v1_payment_providers_provider_callbacks` |
| GET | `/api/v1/accounting-reports/{kind}` | `get_api_v1_accounting_reports_kind` |
| GET | `/api/v1/accounting-import` | `get_api_v1_accounting_import` |
| GET | `/api/v1/reconciliation-runs/{run}` | `get_api_v1_reconciliation_runs_run` |
| POST | `/api/v1/credit-sweeps` | `post_api_v1_credit_sweeps` |
| GET | `/api/v1/credit-sweeps/{run}` | `get_api_v1_credit_sweeps_run` |
| GET | `/api/v1/charge-runs/{run}` | `get_api_v1_charge_runs_run` |
| GET | `/api/v1/deliveries` | `get_api_v1_deliveries` |
| POST | `/api/v1/deliveries/dead-letters/{id}/requeue` | `post_api_v1_deliveries_dead_letters_id_requeue` |
| GET | `/api/v1/audit/timeline` | `get_api_v1_audit_timeline` |
| GET | `/api/v1/audit/progress` | `get_api_v1_audit_progress` |
| POST | `/api/v1/registrations/light` | `post_api_v1_registrations_light` |
| GET | `/api/v1/registrations/{id}` | `get_api_v1_registrations_id` |
| GET | `/api/v1/registrations/{id}/risk-assessments` | `reviewRegistrationRisk` |
| GET | `/api/v1/registrations/{id}/changes` | `get_api_v1_registrations_id_changes` |
| GET | `/api/v1/registrations/overdue-reviews` | `get_api_v1_registrations_overdue_reviews` |
| GET | `/api/v1/registrations/controller-queue` | `get_api_v1_registrations_controller_queue` |
| GET | `/api/v1/registrations/senior-queue` | `get_api_v1_registrations_senior_queue` |
| GET | `/api/v1/registrations/review-queue` | `get_api_v1_registrations_review_queue` |
| GET | `/api/v1/registrations/shared-contacts` | `get_api_v1_registrations_shared_contacts` |
| POST | `/api/v1/registrations/{id}/submit` | `post_api_v1_registrations_id_submit` |
| POST | `/api/v1/registrations/{id}/receipt/reprint` | `post_api_v1_registrations_id_receipt_reprint` |
| POST | `/api/v1/registrations/{id}/withdraw` | `post_api_v1_registrations_id_withdraw` |
| POST | `/api/v1/registrations/{id}/documentary-review` | `post_api_v1_registrations_id_documentary_review` |
| POST | `/api/v1/registrations/{id}/verification-cycles` | `post_api_v1_registrations_id_verification_cycles` |
| POST | `/api/v1/registrations/{id}/verification-results` | `post_api_v1_registrations_id_verification_results` |
| POST | `/api/v1/registrations/{id}/escalate` | `post_api_v1_registrations_id_escalate` |
| POST | `/api/v1/registrations/{id}/return` | `post_api_v1_registrations_id_return` |
| POST | `/api/v1/registrations/{id}/reject` | `post_api_v1_registrations_id_reject` |
| POST | `/api/v1/registrations/{id}/revise` | `post_api_v1_registrations_id_revise` |
| POST | `/api/v1/registrations/{id}/claim` | `post_api_v1_registrations_id_claim` |
| POST | `/api/v1/registrations/{id}/release` | `post_api_v1_registrations_id_release` |
| POST | `/api/v1/registrations/{id}/reassign` | `post_api_v1_registrations_id_reassign` |
| GET | `/api/v1/registrations/{id}/approval-policy` | `get_api_v1_registrations_id_approval_policy` |
| POST | `/api/v1/registrations/{id}/approve` | `post_api_v1_registrations_id_approve` |
| POST | `/api/v1/registrations/{id}/candidates/{candidate}/resolve` | `post_api_v1_registrations_id_candidates_candidate_resolve` |
| POST | `/api/v1/registrations/{id}/legal-referrals` | `post_api_v1_registrations_id_legal_referrals` |
| GET | `/api/v1/legal-referrals/review-queue` | `get_api_v1_legal_referrals_review_queue` |
| POST | `/api/v1/legal-referrals/{reference}/opinion` | `post_api_v1_legal_referrals_reference_opinion` |
| POST | `/api/v1/legal-referrals/{reference}/withdraw` | `post_api_v1_legal_referrals_reference_withdraw` |
| POST | `/api/v1/registrations/{id}/selections/evaluate` | `post_api_v1_registrations_id_selections_evaluate` |
| POST | `/api/v1/registrations/{id}/pass/convert` | `post_api_v1_registrations_id_pass_convert` |
| POST | `/api/v1/registrations/{id}/pass/use` | `post_api_v1_registrations_id_pass_use` |
| POST | `/api/v1/registrations/{id}/pass/revocation` | `post_api_v1_registrations_id_pass_revocation` |
| POST | `/api/v1/registrations/{id}/pass/revocation/approve` | `post_api_v1_registrations_id_pass_revocation_approve` |
| POST | `/api/v1/taxpayers/{tin}/emergency-grants` | `post_api_v1_taxpayers_tin_emergency_grants` |
| POST | `/api/v1/taxpayers/{tin}/reveal` | `post_api_v1_taxpayers_tin_reveal` |
| GET | `/api/v1/taxpayers/{tin}` | `get_api_v1_taxpayers_tin` |
| GET | `/api/v1/taxpayers/{tin}/tax-types` | `get_api_v1_taxpayers_tin_tax_types` |
| POST | `/api/v1/taxpayers/{tin}/tax-types` | `post_api_v1_taxpayers_tin_tax_types` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/evaluate` | `post_api_v1_taxpayers_tin_tax_types_evaluate` |
| GET | `/api/v1/taxpayers/{tin}/tax-types/membership` | `get_api_v1_taxpayers_tin_tax_types_membership` |
| GET | `/api/v1/taxpayers/{tin}/membership` | `get_api_v1_taxpayers_tin_membership` |
| GET | `/api/v1/taxpayers/{tin}/memberships` | `get_api_v1_taxpayers_tin_memberships` |
| GET | `/api/v1/taxpayers/{tin}/memberships/{date}` | `get_api_v1_taxpayers_tin_memberships_date` |
| GET | `/api/v1/taxpayers/{tin}/exchange-extracts/{recipient}` | `get_api_v1_taxpayers_tin_exchange_extracts_recipient` |
| GET | `/api/v1/taxpayers/{tin}/relationships` | `get_api_v1_taxpayers_tin_relationships` |
| GET | `/api/v1/taxpayers/{tin}/segmentation` | `get_api_v1_taxpayers_tin_segmentation` |
| GET | `/api/v1/taxpayers/{tin}/segmentation/{revision}` | `get_api_v1_taxpayers_tin_segmentation_revision` |
| GET | `/api/v1/registrations/{registration_reference}/snapshot` | `getRegistrationSnapshotV1` |
| POST | `/api/v1/registrations/{registration_reference}/refund-settlements` | `postRegistrationRefundSettlement` |
| GET | `/api/v1/taxpayers/{tin}/history` | `getTaxpayerHistory` |
| GET | `/api/v1/taxpayers/{tin}/status` | `get_api_v1_taxpayers_tin_status` |
| POST | `/api/v1/civil-death-notifications` | `post_api_v1_civil_death_notifications` |
| GET | `/api/v1/taxpayers/{tin}/closure-requests` | `get_api_v1_taxpayers_tin_closure_requests` |
| POST | `/api/v1/taxpayers/{tin}/closure-requests` | `post_api_v1_taxpayers_tin_closure_requests` |
| POST | `/api/v1/taxpayers/{tin}/closure-requests/{request}/withdraw` | `post_api_v1_taxpayers_tin_closure_requests_request_withdraw` |
| GET | `/api/v1/taxpayers/{tin}/status-requests` | `get_api_v1_taxpayers_tin_status_requests` |
| POST | `/api/v1/taxpayers/{tin}/status-requests` | `post_api_v1_taxpayers_tin_status_requests` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/approve` | `post_api_v1_taxpayers_tin_status_requests_request_approve` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/reject` | `post_api_v1_taxpayers_tin_status_requests_request_reject` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/withdraw` | `post_api_v1_taxpayers_tin_status_requests_request_withdraw` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/send-back` | `post_api_v1_taxpayers_tin_status_requests_request_send_back` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/hold` | `post_api_v1_taxpayers_tin_status_requests_request_hold` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/resubmit` | `post_api_v1_taxpayers_tin_status_requests_request_resubmit` |
| GET | `/api/v1/taxpayers/{tin}/status-requests/{request}/verification` | `get_api_v1_taxpayers_tin_status_requests_request_verification` |
| POST | `/api/v1/taxpayers/{tin}/status-requests/{request}/verification` | `post_api_v1_taxpayers_tin_status_requests_request_verification` |
| GET | `/api/v1/taxpayers/{tin}/document-replacements` | `get_api_v1_taxpayers_tin_document_replacements` |
| POST | `/api/v1/taxpayers/{tin}/document-replacements` | `post_api_v1_taxpayers_tin_document_replacements` |
| POST | `/api/v1/taxpayers/{tin}/document-replacements/{request}/approve` | `post_api_v1_taxpayers_tin_document_replacements_request_approve` |
| POST | `/api/v1/taxpayers/{tin}/document-replacements/{request}/reject` | `post_api_v1_taxpayers_tin_document_replacements_request_reject` |
| GET | `/api/v1/taxpayers/{tin}/permissions` | `get_api_v1_taxpayers_tin_permissions` |
| GET | `/api/v1/taxpayers/{tin}/effective-permissions` | `get_api_v1_taxpayers_tin_effective_permissions` |
| POST | `/api/v1/taxpayer-status-requests/{request}/approve` | `post_api_v1_taxpayer_status_requests_request_approve` |
| POST | `/api/v1/taxpayer-status-requests/{request}/reject` | `post_api_v1_taxpayer_status_requests_request_reject` |
| POST | `/api/v1/parent-status-requests/{request}/approve` | `post_api_v1_parent_status_requests_request_approve` |
| POST | `/api/v1/parent-status-requests/{request}/reject` | `post_api_v1_parent_status_requests_request_reject` |
| GET | `/api/v1/programme-applications` | `get_api_v1_programme_applications` |
| POST | `/api/v1/programme-applications/{reference}/submit` | `post_api_v1_programme_applications_reference_submit` |
| POST | `/api/v1/programme-applications/{reference}/review` | `post_api_v1_programme_applications_reference_review` |
| POST | `/api/v1/programme-applications/{reference}/approve` | `post_api_v1_programme_applications_reference_approve` |
| GET | `/api/v1/accreditations/expiring` | `get_api_v1_accreditations_expiring` |
| GET | `/api/v1/accreditations/{reference}/status` | `get_api_v1_accreditations_reference_status` |
| POST | `/api/v1/accreditations/{reference}/refund-certificates` | `post_api_v1_accreditations_reference_refund_certificates` |
| POST | `/api/v1/accreditations/{reference}/refund-certificates/{request}/approve` | `post_api_v1_accreditations_reference_refund_certificates_request_approve` |
| GET | `/api/v1/refunds/certificates/{serial}` | `get_api_v1_refunds_certificates_serial` |
| POST | `/api/v1/accreditations/{reference}/status-requests` | `post_api_v1_accreditations_reference_status_requests` |
| POST | `/api/v1/accreditations/{reference}/status-requests/{request}/approve` | `post_api_v1_accreditations_reference_status_requests_request_approve` |
| POST | `/api/v1/taxpayers/{tin}/successions` | `post_api_v1_taxpayers_tin_successions` |
| POST | `/api/v1/taxpayers/{tin}/successions/{reference}/approve` | `post_api_v1_taxpayers_tin_successions_reference_approve` |
| GET | `/api/v1/taxpayers/{tin}/secondary-identifiers` | `get_api_v1_taxpayers_tin_secondary_identifiers` |
| POST | `/api/v1/taxpayers/{tin}/secondary-identifiers` | `post_api_v1_taxpayers_tin_secondary_identifiers` |
| POST | `/api/v1/taxpayers/{tin}/secondary-identifiers/{request}/approve` | `post_api_v1_taxpayers_tin_secondary_identifiers_request_approve` |
| POST | `/api/v1/taxpayers/{tin}/secondary-identifiers/{request}/reject` | `post_api_v1_taxpayers_tin_secondary_identifiers_request_reject` |
| POST | `/api/v1/taxpayers/secondary-lookup` | `post_api_v1_taxpayers_secondary_lookup` |
| POST | `/api/v1/taxpayers/{tin}/customs-codes` | `post_api_v1_taxpayers_tin_customs_codes` |
| POST | `/api/v1/taxpayers/{tin}/representative-agents` | `post_api_v1_taxpayers_tin_representative_agents` |
| POST | `/api/v1/taxpayers/{tin}/representative-agents/{agent}/status-requests` | `post_api_v1_taxpayers_tin_representative_agents_agent_status_requests` |
| POST | `/api/v1/taxpayers/{tin}/representative-agents/{agent}/status-requests/{request}/approve` | `post_api_v1_taxpayers_tin_representative_agents_agent_status_requests_request_approve` |
| POST | `/api/v1/taxpayers/{tin}/representative-agents/{agent}/status-requests/{request}/reject` | `post_api_v1_taxpayers_tin_representative_agents_agent_status_requests_request_reject` |
| POST | `/api/v1/taxpayers/{tin}/ownership-declarations` | `post_api_v1_taxpayers_tin_ownership_declarations` |
| POST | `/api/v1/taxpayers/{tin}/ownership-declarations/{reference}/approve` | `post_api_v1_taxpayers_tin_ownership_declarations_reference_approve` |
| GET | `/api/v1/taxpayers/{tin}/ownership-export` | `get_api_v1_taxpayers_tin_ownership_export` |
| GET | `/api/v1/taxpayers/{tin}/effective-ownership` | `get_api_v1_taxpayers_tin_effective_ownership` |
| GET | `/api/v1/taxpayers/{tin}/mandates` | `get_api_v1_taxpayers_tin_mandates` |
| POST | `/api/v1/taxpayers/{tin}/mandates` | `post_api_v1_taxpayers_tin_mandates` |
| GET | `/api/v1/taxpayers/{tin}/mandates/{mandate}` | `get_api_v1_taxpayers_tin_mandates_mandate` |
| GET | `/api/v1/taxpayers/{tin}/mandates/{mandate}/tax-types/{type}` | `readDelegatedType` |
| GET | `/api/v1/taxpayers/{tin}/mandates/{mandate}/tax-types/{type}/history` | `readDelegatedHistory` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/tax-types` | `requestDelegatedTypes` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/tax-types/{reference}/withdraw` | `withdrawDelegatedType` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/profile-amendments` | `proposeDelegatedAmendment` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/accept` | `post_api_v1_taxpayers_tin_mandates_mandate_accept` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/decline` | `post_api_v1_taxpayers_tin_mandates_mandate_decline` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/withdraw` | `post_api_v1_taxpayers_tin_mandates_mandate_withdraw` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/revoke` | `post_api_v1_taxpayers_tin_mandates_mandate_revoke` |
| POST | `/api/v1/taxpayers/{tin}/mandates/{mandate}/renounce` | `post_api_v1_taxpayers_tin_mandates_mandate_renounce` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/details` | `proposeDetailVersion` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/details/approve` | `approveDetailVersion` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/legal-referrals` | `post_api_v1_taxpayers_tin_tax_types_reference_legal_referrals` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/approve` | `post_api_v1_taxpayers_tin_tax_types_reference_approve` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/reject` | `post_api_v1_taxpayers_tin_tax_types_reference_reject` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/withdraw` | `post_api_v1_taxpayers_tin_tax_types_reference_withdraw` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/cancel` | `post_api_v1_taxpayers_tin_tax_types_reference_cancel` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/activate` | `post_api_v1_taxpayers_tin_tax_types_reference_activate` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/approve` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_approve` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/reject` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_reject` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/withdraw` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_withdraw` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/cancel` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_cancel` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/send-back` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_send_back` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/hold` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_hold` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/resubmit` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_resubmit` |
| GET | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/verification` | `get_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_verification` |
| POST | `/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/verification` | `post_api_v1_taxpayers_tin_tax_types_reference_status_requests_request_verification` |
| POST | `/api/v1/type-registrations/{reference}/approve` | `post_api_v1_type_registrations_reference_approve` |
| POST | `/api/v1/type-registrations/{reference}/reject` | `post_api_v1_type_registrations_reference_reject` |
| POST | `/api/v1/type-registrations/{reference}/withdraw` | `post_api_v1_type_registrations_reference_withdraw` |
| POST | `/api/v1/type-registrations/{reference}/cancel` | `post_api_v1_type_registrations_reference_cancel` |
| POST | `/api/v1/type-registrations/{reference}/activate` | `post_api_v1_type_registrations_reference_activate` |
| POST | `/api/v1/type-registrations/{reference}/status-requests` | `post_api_v1_type_registrations_reference_status_requests` |
| POST | `/api/v1/type-registrations/{reference}/status-requests/{request}/approve` | `post_api_v1_type_registrations_reference_status_requests_request_approve` |
| POST | `/api/v1/type-registrations/{reference}/status-requests/{request}/reject` | `post_api_v1_type_registrations_reference_status_requests_request_reject` |
| POST | `/api/v1/type-registrations/{reference}/status-requests/{request}/withdraw` | `post_api_v1_type_registrations_reference_status_requests_request_withdraw` |
| POST | `/api/v1/type-registrations/{reference}/status-requests/{request}/cancel` | `post_api_v1_type_registrations_reference_status_requests_request_cancel` |
| POST | `/api/v1/type-status-requests/{request}/approve` | `post_api_v1_type_status_requests_request_approve` |
| POST | `/api/v1/type-status-requests/{request}/reject` | `post_api_v1_type_status_requests_request_reject` |
| POST | `/api/v1/type-status-requests/{request}/withdraw` | `post_api_v1_type_status_requests_request_withdraw` |
| POST | `/api/v1/type-status-requests/{request}/cancel` | `post_api_v1_type_status_requests_request_cancel` |
| GET | `/api/v1/suspension-cases/{reference}` | `get_api_v1_suspension_cases_reference` |
| POST | `/api/v1/suspension-cases/{reference}/checks/open_cases` | `post_api_v1_suspension_cases_reference_checks_open_cases` |
| POST | `/api/v1/suspension-cases/{reference}/checks/unposted_returns` | `post_api_v1_suspension_cases_reference_checks_unposted_returns` |
| POST | `/api/v1/suspension-cases/{reference}/checks/balances` | `post_api_v1_suspension_cases_reference_checks_balances` |
| POST | `/api/v1/suspension-cases/{reference}/approve` | `post_api_v1_suspension_cases_reference_approve` |
| POST | `/api/v1/suspension-cases/{reference}/reject` | `post_api_v1_suspension_cases_reference_reject` |
| POST | `/api/v1/suspension-cases/{reference}/withdraw` | `post_api_v1_suspension_cases_reference_withdraw` |
| GET | `/api/v1/suspension-cases/review-queue` | `get_api_v1_suspension_cases_review_queue` |
| POST | `/api/v1/suspension-cases/{reference}/extensions` | `post_api_v1_suspension_cases_reference_extensions` |
| POST | `/api/v1/suspension-cases/{reference}/referrals` | `post_api_v1_suspension_cases_reference_referrals` |
| POST | `/api/v1/due-work` | `post_api_v1_due_work` |
| POST | `/api/v1/due-work/run` | `post_api_v1_due_work_run` |
| POST | `/api/v1/due-work/complete` | `post_api_v1_due_work_complete` |
| POST | `/api/v1/registrations/due-work` | `post_api_v1_registrations_due_work` |
| POST | `/api/v1/registrations/due-work/run` | `post_api_v1_registrations_due_work_run` |
| POST | `/api/v1/registrations/due` | `post_api_v1_registrations_due` |
| POST | `/api/v1/taxpayers/due-work` | `post_api_v1_taxpayers_due_work` |
| POST | `/api/v1/taxpayers/due-work/run` | `post_api_v1_taxpayers_due_work_run` |
| POST | `/api/v1/taxpayers/due` | `post_api_v1_taxpayers_due` |
| POST | `/api/v1/daily-run` | `post_api_v1_daily_run` |
| POST | `/api/v1/daily-run/run` | `post_api_v1_daily_run_run` |
| POST | `/api/v1/daily-work` | `post_api_v1_daily_work` |
| POST | `/api/v1/daily-work/run` | `post_api_v1_daily_work_run` |
| POST | `/api/v1/scheduler/run` | `post_api_v1_scheduler_run` |
| POST | `/api/v1/customs/parties/{tin}/changes` | `post_api_v1_customs_parties_tin_changes` |
| GET | `/api/v1/customs/parties/{tin}` | `get_api_v1_customs_parties_tin` |
| GET | `/api/v1/trader-enquiries` | `get_api_v1_trader_enquiries` |
| GET | `/api/v1/trader-enquiries/{recipient}/{tin}` | `get_api_v1_trader_enquiries_recipient_tin` |
| GET | `/api/v1/enquiries` | `get_api_v1_enquiries` |
| GET | `/api/v1/enquiries/{recipient}/{tin}` | `get_api_v1_enquiries_recipient_tin` |
| GET | `/api/v1/taxpayers/{tin}/enquiries/{recipient}` | `get_api_v1_taxpayers_tin_enquiries_recipient` |
| GET | `/api/v1/taxpayers/{tin}/enquiry/{recipient}` | `get_api_v1_taxpayers_tin_enquiry_recipient` |
| GET | `/api/v1/profile` | `get_api_v1_profile` |
| GET | `/api/v1/profile/closures/{request}/notice` | `get_api_v1_profile_closures_request_notice` |
| GET | `/api/v1/profile/refund-certificates/{serial}` | `get_api_v1_profile_refund_certificates_serial` |
| GET | `/api/v1/profile/closures/{request}/certificate` | `get_api_v1_profile_closures_request_certificate` |
| GET | `/api/v1/profile/certificate` | `get_api_v1_profile_certificate` |
| GET | `/api/v1/taxpayers/{tin}/transfers` | `get_api_v1_taxpayers_tin_transfers` |
| POST | `/api/v1/taxpayers/{tin}/transfers/relocation` | `post_api_v1_taxpayers_tin_transfers_relocation` |
| POST | `/api/v1/taxpayers/{tin}/transfers/authority` | `post_api_v1_taxpayers_tin_transfers_authority` |
| POST | `/api/v1/taxpayers/{tin}/transfers/segment-change` | `post_api_v1_taxpayers_tin_transfers_segment_change` |
| GET | `/api/v1/transfers/supervisor-queue` | `get_api_v1_transfers_supervisor_queue` |
| GET | `/api/v1/transfers/acceptance-tasks` | `get_api_v1_transfers_acceptance_tasks` |
| POST | `/api/v1/transfers/{reference}/approve` | `post_api_v1_transfers_reference_approve` |
| POST | `/api/v1/transfers/{reference}/accept` | `post_api_v1_transfers_reference_accept` |
| GET | `/api/v1/print-queue` | `listPrintQueue` |
| GET | `/api/v1/print-queue/{reference}` | `downloadLetter` |
| POST | `/api/v1/print-queue/{reference}/printed` | `markLetterPrinted` |
| GET | `/api/v1/task-notices/{id}` | `getTaskNotice` |
| POST | `/api/v1/task-notices/{id}/acknowledge` | `acknowledgeTaskNotice` |
| GET | `/api/v1/owner-notices` | `listOwnerNotices` |
| POST | `/api/v1/owner-notices/{id}/retry` | `retryOwnerNotice` |
| POST | `/api/v1/owner-notices/{id}/callback` | `reportOwnerNotice` |
| POST | `/api/v1/simulated-audit/messages` | `sendSimulatedAudit` |
| POST | `/api/v1/simulated-payments/messages` | `sendSimulatedPayment` |
| GET | `/api/v1/frequency-changes` | `listFrequencyChanges` |
| POST | `/api/v1/frequency-changes` | `proposeFrequencyChange` |
| GET | `/api/v1/frequency-changes/{reference}` | `getFrequencyChange` |
| POST | `/api/v1/frequency-changes/{reference}/actions` | `actOnFrequencyChange` |
| POST | `/api/v1/transfers/{reference}/withdraw` | `post_api_v1_transfers_reference_withdraw` |
| POST | `/api/v1/transfers/{reference}/reject` | `post_api_v1_transfers_reference_reject` |
| POST | `/api/v1/transfers/{reference}/archive-receipt` | `post_api_v1_transfers_reference_archive_receipt` |
| POST | `/api/v1/migrations/import` | `post_api_v1_migrations_import` |
| POST | `/api/v1/migrations/reconcile` | `post_api_v1_migrations_reconcile` |
| POST | `/api/v1/migrations/resolve` | `post_api_v1_migrations_resolve` |
| POST | `/api/v1/migrations/preview` | `post_api_v1_migrations_preview` |
| POST | `/api/v1/migrations/screen` | `post_api_v1_migrations_screen` |
| POST | `/api/v1/migrations/release` | `post_api_v1_migrations_release` |
| POST | `/api/v1/migrations/screen-operators` | `post_api_v1_migrations_screen_operators` |

Operation families:

- **Pack**: `GET/HEAD /api/v1/pack` returns the safe public choices of the active
  country pack (edition, validity days, languages, party kinds, residence
  statuses, legal forms, sectors, document kinds and enabled tax types). It is
  still mounted behind authentication, despite being public self-service data.
- **Account binding**. POST the TIN and principal-bound `eid_assertion` handle
  to `/api/v1/parties/account-binding`. When `bound` is false, repeat with the
  delivered `code` and a new idempotency key. Only the latest code works.
  Configure `CIVICLEVY_EID_DIR` for trusted assertions and `CIVICLEVY_SMS_DIR`
  for a separate private SMS pickup directory. The local delivery agent must
  send each JSON file's `code` to its `phone` and remove the file promptly.
  Without a configured spool, binding fails closed. Migration rows may supply
  an existing `phone`. Binding never accepts a replacement contact.
- **Party drafts**: `POST /api/v1/parties/drafts` captures a draft owned by an
  applicant or assisted by a maker in its active office. `GET` and `PUT` read or
  revise a draft with optimistic revision matching; `GET .../completeness`
  lists missing/invalid fields without issuing an identity. Money fields in
  profiles are exact decimal strings, never floats.
  Each applicant may have one open full application (draft, submitted, held or
  returned). A `409` response names the open reference. The example pack permits
  five creates per rolling hour, including applications later closed. A `429`
  response gives the retry time in the `Retry-After` header. Assisted and
  amendment drafts are exempt.
- **Registration**: a draft application is submitted at
  `POST /api/v1/registrations/{id}/submit`. Completeness, pack edition, identity
  reservation, possible-match screening and verification checks run in one
  transaction. The submitted state is `submitted`, or `held` with `holds` such
  as `possible_match`, `possible_match_confirmed`, `checks_pending` or a
  provider hold. The first committed submission includes a signed `receipt`,
  even when held. Retry with the same `Idempotency-Key` to recover that original.
  For an explicit reprint, the owner or authorised maker posts the current
  `revision` to `/api/v1/registrations/{id}/receipt/reprint` with a new key.
  History records the requester. The signed `DUPLICATE COPY` watermark
  identifies a copy of the first submission even after a correction.
  An independent checker resolves candidates at
  `.../candidates/{candidate}/resolve`, returns (`/return`), rejects (`/reject`)
  or approves (`/approve`). An independent supervisor in the serving office
  may also approve a compulsory application. This exception does not cover
  returns, rejections, documentary review or new verification cycles.
  Contributors cannot decide. Owners or same-office makers withdraw
  (`/withdraw`) and revise (`/revise`). `GET /api/v1/registrations/{id}` is owner-or-scoped-staff;
  `GET /api/v1/registrations/review-queue` lists the checker's own office.
  Independent checkers and supervisors can POST `revision` and `reason` to `/api/v1/registrations/{id}/escalate`. This releases the claim and moves the work to `GET /api/v1/registrations/senior-queue`. Only an independent `senior_approver` can then approve, return or reject it. The example pack requires two different senior approvals for full registrations and profile amendments. A partial approval keeps the same revision held.
  During a provider outage, an independent checker can use
  `POST /api/v1/registrations/{id}/documentary-review` with the submitted
  `revision`, `provider`, `reason`, a protected documentary reference in
  `evidence` and an `outcome` of `passed` or `failed`. A pass clears only
  that provider hold. A failure keeps approval blocked. The decision stops
  retries for that check and late replies remain in history.
  Without a documentary decision, the service retries a failed or timed-out
  check on its own at the pack's retry delays. After the last attempt of a
  cycle the hold changes from `<provider>_verification_pending` to
  `<provider>_verification_exhausted`. An independent checker then posts
  `revision`, a non-blank `reason` and optionally one `provider` to
  `/api/v1/registrations/{id}/verification-cycles` to start a new cycle.
  Unrelated holds, such as a possible duplicate, stay. The simulated provider
  gateway, signed in as the `service` principal, posts late verdicts to
  `/api/v1/registrations/{id}/verification-results` naming `revision`,
  `provider`, `cycle` and `attempt`. Only the current attempt can clear a
  hold; a result for an older revision or attempt is audited and refused
  with 409.
  Independent checkers use `GET /api/v1/registrations/controller-queue` for
  open blocking matches in that office. Each candidate pairs applicant and
  candidate values in `comparison` and retains scored pairs in `field_scores`.
  Read the `highlight` label for equality, differences, missing values or
  exact conflicts. Check `registration_status` and `next_step` before acting.
  Supervisors see advisory comparisons on application detail. Applicants see
  only the generic hold.
  Each claimed application shows its `claimant`. The `X-Submitted-Count` and
  `X-Held-Count` headers count the two states in that response.
  An independent checker posts the current `revision` to
  `/api/v1/registrations/{id}/claim`. A second claim returns `409`.
  Only the claimant may decide while the claim stands. A same-office supervisor
  can post the revision to `.../release` or include a `checker` principal ID
  and a nonblank `reason` at `.../reassign`. The new checker must be independent
  and in the same office. Leaving the queue ends the claim.
  Supervisors use `GET /api/v1/registrations/overdue-reviews` for their office’s
  current review breaches. The daily run escalates review, correction and legal
  opinion deadlines separately. Legal referrals pause the review clock until
  answered or withdrawn.
  `GET /api/v1/registrations/shared-contacts` groups current primary email and phone values shared by multiple parties in the checker’s office and field scope.
  Supervisors use `GET /api/v1/registrations/{id}/risk-assessments` within
  their current assignment to review registration and high-risk amendment
  decisions. Append `?format=html` for the read-only view. Cite the application,
  revision and stage when contesting a decision. Approval appears before
  submission for each revision. Each score shows its original facts, weights,
  rule, pack version and outcome, without identifying linked parties.
  `GET /api/v1/registrations/{id}/changes` returns a profile amendment's
  immutable before/after field changes for the requested `from_revision` and
  `to_revision` (or its captured pair by default), ordered by field path, with
  the evidence references recorded for each visible change. Only a field-scoped
  checker or auditor in the serving office receives differences; out-of-scope
  fields are omitted and callers without field scope receive the same `404` as
  an unknown proposal.
  Application states are `draft`, `submitted`, `held`, `returned`, `rejected`,
  `approved`, `completed` and `cancelled`.
- **Suspension start dates**. Owners and makers can set `event_date` to today
  or later when proposing `suspended` for one tax type. It defaults to today.
  The case exposes this date as `start_date`. After all three gates pass, an
  independent checker can approve through
  `POST /api/v1/suspension-cases/{reference}/approve` on or before that date.
  Same-day approval suspends immediately. For a future start, the case stays
  `cleared` with a final checker and the type stays active. The daily run
  rechecks the gates before suspending and sending Filing one pause. A failed
  gate blocks the case and leaves the type active. An independent checker can
  instead close an open case with a reason through
  `POST /api/v1/suspension-cases/{reference}/reject` or
  `POST /api/v1/suspension-cases/{reference}/withdraw`. Either leaves the type
  in its state, releases its lock and sends no owner notice or Filing pause.
- **Time-bound suspensions**. A suspension proposal can also carry a pack
  `reason_code` (such as `study_leave` or `seasonal_halt`), an `end_date` and
  `evidence_references`. The end date must fall after the start and within the
  reason's maximum duration, or the proposal is refused with `422`. A proposal
  without an `event_date` starts on the proposal day. Approval copies all three
  into the case. These fields are refused on any other proposed state.
- **Suspension expiry review**: `GET /api/v1/suspension-cases/review-queue` lists approved
  suspensions in the checker's office that are inside the pack warning lead window
  or flagged for review, exposing both reactivation and closure referral options.
  Extensions and referrals require a checker in the serving office who neither
  opened the suspension case nor contributed to the type registration.
  `POST /api/v1/suspension-cases/{reference}/extensions` records an evidenced
  extension with its reason and requested end date within the reason ceiling;
  `POST /api/v1/suspension-cases/{reference}/referrals` records an officer referral
  for reactivation or closure without auto-approving either outcome.
- **Trading passes**: `POST /api/v1/registrations/light` creates and submits a
  customs-only application for `pass_reason` `non_resident` or
  `occasional_trade`; it refuses domestic selections. Approval issues a `TEMP`
  identifier valid for the pack pass window (30 UTC calendar days including the
  issue day; `starts` inclusive, `ends` exclusive). The owner records
  presentations at `/pass/use`; a maker requests revocation at
  `/pass/revocation`; an independent checker approves revocation at
  `/pass/revocation/approve`. The owner converts a live or expired pass at
  `/pass/convert` (same party, kind and identity/evidence; the current pass
  revision is supplied). Conversion is a separate application for independent
  review; conversion approval assigns the permanent TIN to the existing party
  and retires the pass (state `converted`). Pass states are `live`, `expired`,
  `revoked`, `converted` and `not_started`.
- **Taxpayer and tax types**: `GET /api/v1/taxpayers/{tin}` is scoped staff
  lookup in the party's serving office. Tax type requests are created by the
  owner or a same-office maker (`POST /api/v1/taxpayers/{tin}/tax-types`) or
  carried from onboarding selections on full completion; each pending type
  request is approved or rejected by an independent checker, activated when due
  (service principal or independent checker), or withdrawn/cancelled by the
  owner or same-office maker. Dated membership reads (`/memberships`,
  `/memberships/{date}` and aliases) return only active memberships whose
  inclusive/exclusive effective interval covers the date-only day. Segmentation
  reads expose the immutable decision and its preserved history to scoped staff
  in the party's serving office. Type states are `pending`, `approved`,
  `rejected`, `active`, `suspended`, `closed`, `cancelled`; proposal states are
  `suspended`, `active` (reactivate), `closed`, `cancelled`.
- **Effective ownership**: `GET /api/v1/taxpayers/{tin}/effective-ownership` lets a
  checker or auditor in the party's serving office trace indirect beneficial
  ownership as of the selected date-only day. Shares multiply along each
  ownership path, distinct paths are aggregated per natural person and cycles
  are flagged without counting a stake twice. The day defaults to the clock's
  current UTC day. The `qualified` flag compares each person's exact total
  with the country pack threshold.
  Financial intelligence investigators can read this graph and the latest
  approved direct BODS 0.4 statements at `GET /api/v1/taxpayers/{tin}/ownership-export`
  with a current warrant or agreement. Trusted provisioning records the actor,
  taxpayer, instrument reference and validity interval in `ownership_authority`.
  Authority covers the graph rooted at that taxpayer. Querying a parent as a
  separate root requires its own grant. The service checks the request instant
  (inclusive start, exclusive end), even for historical graphs, and audits
  successful reads and refusals. An out-of-scope query returns 404.
- **Taxpayer status**: a maker proposes a reasoned parent status change at
  `POST /api/v1/taxpayers/{tin}/status-requests`; an independent checker
  approves or rejects it. Parent states are `active`, `dormant`, `suspended`,
  `deregistered`, `deceased`; proposals may target `suspended`, `deregistered`,
  `deceased`, or reactivation `active`. Reactivation and terminal proposals
  require a supporting reference and event date not in the future. Effective
  permissions (`/effective-permissions` and `/permissions`) combine parent and
  type histories and current eligibility, so neither history grants alone.
- **Due work**: the 14 POST aliases (`/api/v1/due-work` and its alias paths)
  run the same repeatable daily pipeline for an optional date-only day: expire
  passes, activate due type registrations, then check dormancy (365 inactive
  days in the reference pack). A service principal, valid maker or checker may
  run it. The result reports counts, activated registrations, dormant
  transitions, exceptions and the deterministic work order.
- **Customs Party**. A service assigned to the trader’s office and segment can
  read `GET /api/v1/customs/parties/{tin}` under the current publication grant.
  Customs activation publishes the master TIN, any linked code, roles, status,
  physical address and contact channels to the simulated receiver. Approved
  changes append a revision only when the granted projection changes.
  Send a positive, increasing `version` and a partial `party` with the matching
  `trader_id` to `POST /api/v1/customs/parties/{tin}/changes`. A supplied
  `customs_trader_id` must match the active link. Omitted fields stay intact.
  Submit the returned `application` through the normal profile amendment flow,
  including owner verification for contact changes. A `status_request` follows
  the Customs tax type review process. Older versions return `stale`, repeated
  versions return `duplicate` and conflicting reuse of the latest version returns
  409. A matching snapshot returns `unchanged` without publishing another receipt.
- **Trader enquiries**: `GET /api/v1/trader-enquiries` and aliases answer a
  recipient-shaped enquiry for a TIN or pass identifier. Recipients in the
  reference pack are `customs` and `single_window` (`single-window` alias).
  Eligibility is evaluated before fields are projected; only fields granted to
  the recipient are returned. Outcomes are `eligible`, `restricted`,
  `review_required` (and the constant `not_found`); restriction reasons include
  `expired_pass`, `pass_revoked`, `pass_converted`, `pass_not_started`,
  `pass_unusable`, `suspended_parent`, `parent_dormant`, `parent_inactive` and
  `missing_customs_membership`. When the pack enables separate customs codes a
  linked active customs trader code is returned as `customs_trader_id` beside
  the TIN `trader_id`.
- **Secondary identifiers** use the country pack's `secondaryIdentifiers` formats.
  A maker proposes a value, state and reason. A different checker approves
  or rejects that revision. Retire an active value as historical or revoked
  before linking its replacement. Retired values stay reserved permanently.
  Use the protected lookup with kind and value in the request body.
  A kind with `activationType` receives its own sequence when that tax type activates.
  Profile lookup accepts either the canonical TIN or the exact grouping from
  `tin.displayPattern`. Use `display_tin` for screens and `taxpayer.tin` for storage.
- **Customs trader codes**: `POST /api/v1/taxpayers/{tin}/customs-codes` links
  the first separate customs trader code to an active taxpayer when the pack enables
  separate customs codes. Replacements require independent review. The active link is one-to-one in both directions.
  The permanent TIN remains the default Trader ID otherwise.
- **Delivery status**. Auditors and supervisors can use
  `GET /api/v1/deliveries?subject=draft-one` with an application reference
  to see the status across subscribers in their active office. Use
  `destination=local` alone or alongside the subject to narrow the list.
  Each page contains up to 100 deliveries by default. Set `limit` from 1
  through 200 and start at `offset=0`. To continue, pass `next_offset` as
  `offset` with the same filters until the response omits `next_offset`.
  Invalid or repeated paging parameters return `422`. Results follow
  configured source order, then subject, revision, sequence, outbox ID and
  destination. Each request checks current access and data, so changes
  between requests can shift page boundaries.

  `total` and `counts` by state cover all matching deliveries across pages,
  including pending events awaiting dispatch. With a subject, `status`
  always covers all its visible subscribers, even with a destination filter.
  Only the selected page includes attempts and dead-letter handles.

  Registry's current assignment applies as soon as a transfer is accepted,
  even when the recorded event or account still shows the former office.
  An application without a taxpayer or registration uses its recorded office.
  The following sources supply the identity for status and recovery.

  | Source | Staff recovery authority |
  | --- | --- |
  | Registry | Taxpayer or registration, otherwise the event's own office |
  | Filing | Ready registration for returns, obligations, notices, flags and handoff requests |
  | Accounting | Account, liability, plan, refund payable or statement taxpayer. Handoff replies use the original Filing handoff. An acknowledgement must also match the posted journal. |
  | Payments | Payment target, plan, refund claim or explicit taxpayer or registration |
  | Simulated Enforcement and Audit | Trusted dispatcher only |

  Missing or conflicting links stay hidden. Unassigned events such as
  suspense items, generic instruction replies without taxpayer links and
  system messages can only be recovered through the trusted dispatcher.
  A supervisor can use the exact
  `dead_letter.handle` from status in a request such as
  `POST /api/v1/deliveries/dead-letters/accounting:7/requeue`, optionally
  with an `Idempotency-Key`. This returns the handle and `pending` state
  and puts the original event back at the head of its queue. The service
  checks the office again at recovery. A new failure after recovery has
  a new handle. Only Registry letters also have a numeric `id`, so existing
  requests like `POST /api/v1/deliveries/dead-letters/7/requeue` continue
  to select Registry and return `dead_letter_id` with the state.
- **Audit**: `GET /api/v1/audit/timeline` is auditor-only, scoped to the
  auditor's active office, keyset-paginated (`limit` default 50, capped 200) and
  excludes access/refusal evidence. `GET /api/v1/audit/progress` is the
  applicant-safe projection for one target, available to its owner or
  same-office staff.
- **Profile**: `GET /api/v1/profile` reads the completed party owned by the
  signed-in principal ID. `GET /api/v1/profile/certificate` downloads the current
  registration certificate as a tagged PDF. Each download records the requester
  and keeps the issued serial. The QR and text link contain only the public
  verification URL and serial. A missing or revoked certificate returns 404.
  For a VAT refund certificate, the maker chooses `quarterly` (default) or
  `annual` as the ceiling `period` on issue or renewal. The owner can download
  the tagged PDF at `GET /api/v1/profile/refund-certificates/{serial}` to see
  the signed validity dates, ceiling and period and scan for live status.
  After closure, the owner can download the signed deregistration certificate
  and notice at `GET /api/v1/profile/closures/{request}/certificate` and
  `GET /api/v1/profile/closures/{request}/notice`. Use the approved taxpayer or
  tax type status request reference. Each tagged PDF shows the closure scope
  and effective date. Downloads return 404 until issuance.
- **Migration preview**: `POST /api/v1/migrations/preview` dry-runs a migration
  batch supplied as `application/json` (`rows` of row objects) or `text/csv`
  with columns `row,tin,kind,issuer,document_kind,document_number,official_name`.
  It reports passed and failed rows with row numbers and safe reasons for
  missing required fields, malformed TINs, invalid identifiers, repeated
  identifiers within the batch and conflicts with the register. No business
  record is written.

## Consolidated account balance

`GET /api/v1/taxpayers/TP-1/account-balance?recorded_at=2026-03-06T12:00:00Z`
reads the taxpayer's accounts from the journal. Omit `recorded_at` for the
current instant. Each account uses the same inclusive recording cutoff and
its pack-local effective day. Access is checked today for every account.
The owner, an agent with a covering `read_account` mandate or an officer
with permission in the relevant office can read the total. Accounting checks
the current Registry office even for a historical balance. Once the receiving
office accepts a transfer, it can read the balance immediately and the former
office loses access. Officer reads and refusals are audited.

The signed `balance` is debits less credits. An unassigned credit can reduce
that balance to zero while `collectable_arrears` still includes an unpaid
period. `disputed_amount` shows the open amount excluded from collection
by dispute holds at that cutoff. `refundable_net_credit` is eligible unreserved credit less collectable
debt across all the taxpayer's accounts, never below zero; a credit lot is not
counted in both places. Each account shows its revision, unsigned net amount
and side, reserved and available credit, and any active plan reference. For an
overdue open debit, `payment_notice_date` records when the oldest such debit
was first raised. `not_yet_due` is assessed tax that is posted, unpaid and not yet
effective: it stays out of the debit, `amount` and `kind` until its due date,
and is zero once the tax is paid or reversed. `journal_lock_held` says whether the taxpayer holds an open
journal lock, and `journal_lock_request` names the open root request holding it.

Officers with `read_account` permission and an assigned office can search
accounts by refundable balance with
`GET /api/v1/refundable-balances?minimum=10000.00`. The `minimum` is a required
non-negative decimal at the pack scale; a missing, malformed, negative or
over-scale value returns 422 with `range_invalid` at `/minimum`. Each returned
account belongs to a taxpayer whose refundable net credit is at least the
minimum, and every account of that taxpayer must belong to the officer's
assigned office. Search results must match both the projected and current
Registry office, so a transferred taxpayer can be absent until delivery.

An empty account returns zero at revision 0. An unfinished import or queued
recalculation returns 503 with `balance_incomplete`. Unreadable evidence
returns 503 with `balance_unavailable`. Neither response supplies a partial
total. An unknown or out-of-scope taxpayer returns 404.

## Accounting periods

Officers with `read_account` permission and an assigned office can use
`GET /api/v1/accounting-periods/2026-03` to read the posting month.
The response contains `period`, `fiscal_year`, `state` and `revision`.
The fiscal year is named for its ending year. With an April start,
March 2026 belongs to fiscal year 2026 and April begins fiscal year 2027.

Use `YYYY-MM` in the pack time zone. A missing month returns `404`.
The `period_opening` job or the first journal opens the month.
Only `open` and `closing` periods accept entries. A journal uses its
recording day even when an entry has an earlier effective day.

### Trial balance

The same officers can read
`GET /api/v1/accounting-periods/2026-03/trial-balance`. The report includes
every chart leaf, even retired and unused accounts. It adds debits and credits
across all tax types and posting months through March. Compare `total_debit`
with `total_credit`. Amounts are decimal strings in the pack currency.

Each account shows its code, debit, credit and balance on its normal side.
For each taxpayer-level leaf, `control.taxpayer_balance` sums the individual
taxpayer balances from the journal. `control.matches` compares that sum with
the leaf balance. No individual taxpayer details appear in the report.

`complete_through_journal` names the last counted journal through the selected
month, or is empty if none has been counted. A provisional read can return
`totals_current: false`. Add `?final=true` to require all journals through the
month to have been counted. A lag returns `409` with `totals_not_current` at
`/period`. A final read leaves the period open if it was open.

### Close a month

After the last day in the pack time zone, an accounting supervisor with
`close_period` sends the period's current revision, for example
`{"revision":1}`, to `POST /api/v1/accounting-periods/2026-11/closes`.
A running month returns `409 period_not_ended`. The last month of a fiscal
year stays open for year end and returns `409 invalid_state` here.

The month moves to `closing`. The response identifies a submitted
`period_close` request. Use its reference and request revision for
`POST /api/v1/accounting-requests/{request}/decision`. The example pack
requires a different officer with the chief accountant role. Rejection or
cancellation after a send-back returns the month to `open`.

A refused approval records no vote and leaves the month in `closing`.
Correct the cause and retry the decision. The following conflicts return
`409` at `/period`.

| Reason | Required action |
| --- | --- |
| `previous_period_open` | Seal the preceding period. |
| `totals_not_current` | Wait for the totals job to catch up. |
| `trial_balance_unbalanced` | Check both sides and the taxpayer controls. |
| `difference_open` | Resolve outstanding reconciliation differences. |
| `bank_reconciliation_missing` | Obtain approved reconciliation covering month end for each configured bank account. |
| `suspense_unreviewed` | Review alerted items still awaiting allocation. |

Approval seals the ordered journals, closes the month and publishes
`period_closed` with the seal hash and monthly debit and credit totals by
treasury code. The first seal starts with 32 zero bytes. Each later seal
starts with the previous digest. A closed month cannot reopen. Post
corrections in the open month with the original effective date.

### Close the fiscal year

An accounting supervisor sends each stage to
`POST /api/v1/fiscal-years/2026/closes`. Use the year in which the fiscal
year ends. In the example pack the last day is 31 March.

1. Send `{"stage":"pre_close"}` to fix the pre-close trial balance. The
   response gives the close request reference and year revision. A running
   year returns `409 year_not_ended`. If an earlier period is still open,
   `409 periods_not_closed` names it. The last period must remain open.
2. Read `GET /api/v1/fiscal-years/2026` and check the balance. The same
   supervisor sends `{"stage":"adjusting","revision":1}` to accept it.
3. For a year-end adjustment, include the close request reference, for
   example `"year_end_adjustment":"AR-8"`, in the adjustment or ledger
   voucher draft. Submit and approve it as usual. The close must still be
   accepting adjustments at posting or the operation returns
   `409 year_close_not_open`. An adjustment recorded on 20 April posts to
   March and retains its April recording time. An ordinary payment recorded
   that day posts to April.
4. Once all adjustments have posted, send
   `{"stage":"adjusted","revision":2}`. The year read now includes both
   fixed trial balances and their SHA-256 digests. This leaves the final
   month open and the close request pending.
5. A different officer with the required approval role sends
   `{"revision":2,"decision":"approve"}` to
   `POST /api/v1/accounting-requests/{request}/decision` for a newly
   submitted request. Use the current request revision for each vote.
   Final approval checks the month-end conditions above and compares the
   current balance with the accepted snapshot. A mismatch returns
   `409 trial_balance_unbalanced` and leaves the vote unrecorded.

Final approval moves every revenue and expense balance to accumulated
surplus in one non-reversible `closing` journal dated the last day of the
fiscal year. It seals the final month and sets the year to `closed_locked`.
The `fiscal_year_closed` event carries that seal and the year's debit and
credit totals by treasury code, including the closing entries. The two
saved trial balances remain available unchanged.

Both snapshots require current totals, matching debit and credit totals
and agreement with taxpayer controls. If the totals job is behind,
wait for it to catch up and retry with a new idempotency key.

### Read the statement of financial performance

Use `GET /api/v1/fiscal-years/2026/financial-statements?kind=performance`
for the fiscal year ending in 2026. Append `&period=2026-02` for February
alone. A year or month with no matching accounting period returns 404.
A missing or unknown kind returns `422 statement_kind_unknown` at `/kind`.

The statement uses the trial balance movements through
`complete_through_journal`. This field is empty until the totals job
counts a journal in the selected range. The report is provisional until
the selected month closes or the selected year locks.

Revenue is net credits and expenses are net debits. Subtract expenses
from revenue to get the surplus. A negative surplus is a deficit.
Agency receipts held in suspense have no effect on revenue. Closing
entries are excluded, so the annual surplus remains visible after the
transfer to accumulated surplus.

Each figure lists the contributing leaf account codes. Use `lines` to
inspect the amounts at each chart level. Parent lines include the
amounts of their children, so adding every level would count them twice.

### Read the statement of financial position

Use `GET /api/v1/fiscal-years/2026/financial-statements?kind=position`
for the locked year ending in 2026. Append `&period=2026-02` for the
position at the end of a closed February. The response gives the cutoff
month in `period`. An open month or unlocked year returns
`409 periods_not_closed`. A missing year or a month outside that year
returns 404.

Balances include earlier years and all postings through the cutoff.
`complete_through_journal` includes the year-end transfer even while
the totals job catches up. A write-off posted in the next year leaves
this statement unchanged.

Subtract `impairment_allowance` from `gross_receivables` to obtain
`net_receivables`. Cash sums the ledger balances of the accounts with
approved bank reconciliations covering the cutoff. Each account counts
once. Total assets equal liabilities plus `net_assets`.

Compare `change_in_net_assets` with the performance surplus for the
same year or month. Adding that change to `opening_net_assets` gives
the closing balance. Before year end, net assets include the surplus
that has yet to transfer to accumulated surplus.

### Read the direct-method cash flow statement

Use `GET /api/v1/fiscal-years/2026/financial-statements?kind=cash_flow`
for the locked year ending in 2026. Append `&period=2026-03` for March
alone. The cutoff, bank approvals and errors follow the position statement.

Each cash debit increases cash and each cash credit reduces it. The report
groups `receipts` by `tax_type` in code order. An empty code means the
payment had no assigned tax type when posted. Paid refunds appear as negative
amounts in `refunds_paid` or `tourist_refunds`. Raising a payable leaves cash unchanged.
Reversals offset the original category. `other_cash_vouchers` includes
the remaining cash movements, including exchange differences. Transfers
between cash accounts cancel out.

Add the receipts and the three other signed categories to get `net_flows`.
For example, receipts of 8.00, refunds of -4.00, tourist refunds of -2.00
and other vouchers of 5.00 give net flows of 7.00. With `opening_cash` of
12.34, `closing_cash` is 19.34 and equals `cash` in the position statement
for the same cutoff.

## Accounting job progress

Use `GET /api/v1/accounting-jobs?kind=example` to list runs of one kind.
Omit `kind` for all kinds. The response is an array of up to 100 runs in
descending ID order. To continue, pass the last ID as `before`.
Use `GET /api/v1/accounting-jobs/7` to inspect a single run. An unknown
ID returns `404`. Both reads require `accounting_officer`,
`accounting_supervisor`, `chief_accountant` or `treasury_officer`.
Other authenticated callers receive `403` with `role_missing`.

A `claimed` or `running` run prevents another start of that kind
(`409` with `job_running`). A `stopped` run resumes after its last
committed checkpoint with the same as-of day, cutoff and pack version.
`processed` counts committed items and `failed` counts failed attempts.
Only a `finished` run has a finish time.

## Payments job progress

Use `GET /api/v1/payment-jobs/7` to inspect a Payments background job run.
The reply gives the run kind (`surge_watch`, `refund_hold_resolution`,
`bank_line_matching`, `report_build`, `instruction_answer_alert`,
`tourist_expiry`, `order_expiry` or `liability_backfill`), its frozen cutoff, state, committed
checkpoint, counts and timestamps. An unknown or invalid ID returns `404`.
Payments staff roles may read progress; other authenticated callers receive
`403` with `role_missing`. A claimed or running run of a kind prevents another
run of that kind until it finishes or its lease expires.

## Cash office

The cash office is optional. It is mounted only when the active country pack
sets `payments.cashOffice.enabled` to true. When the pack leaves it disabled,
every cash office route answers `404` and none appears in the served route
contract.

A cashier records a counter payment with
`POST /api/v1/cash-office/payments` and a mode of `cash`, `cheque` or `card`
together with a positive amount at the pack scale. Each configured mode has a
sunset day; the sunset day is the first excluded day. A payment whose mode is
at or past its sunset day answers `409` with `mode_sunset` at `/mode`. An
unknown mode answers `422` with `mode_unknown` at `/mode`, and a non-positive
or malformed amount answers `422` with `invalid_amount` at `/amount`.

## Tourist claims

Payments officers, refund officers and refund operators can issue a claim
with `POST /api/v1/tourist-claims`. Send the passport number in
`traveller_document`, a `planned_departure` date, a configured `payout_mode`
and at least one entry in `invoices`. Each entry identifies the seller by
VAT registration number and gives the invoice number, date, spend and VAT.
Use YYYY-MM-DD dates and decimal strings in the pack currency.

A missing passport returns `422 passport_required` at `/traveller_document`.
An unsupported mode returns `422 payout_mode_unknown` at `/payout_mode`.
For the first invoice, an inactive or unknown VAT registration returns
`422 seller_not_registered` at `/invoices/0/seller_registration`. Spend below
`payments.touristRefunds.minimumSpend` returns `422 spend_below_minimum` at
`/invoices/0/spend`. The index identifies the affected invoice. Reusing a
seller, invoice number and invoice day returns `409 invoice_already_claimed`
even across operators. A refusal leaves the entire claim unissued.

Save the `verification_code` from the first `201` response. Only its keyed
hash is retained. Repeating the request with the same `Idempotency-Key`
returns the issued claim without the code. Invoices are fixed at issue.
The service seals the passport number and keeps a keyed index for lookup.
`GET /api/v1/tourist-claims/{claim}` records a protected read before returning
the passport number. The `tourist_claim_issued` event contains the claim
reference, planned departure, payout mode and invoice count.

### Border exit checks

A customs officer validates a claim's exit with
`POST /api/v1/tourist-claims/{claim}/exit-checks`. Send the claim's
`verification_code` and the traveller's `residency_rule`. The check day is the
departure day, and every purchase must fall inside
`payments.touristRefunds.exitWindowDays` before that day. An unknown or blank
code answers `422 verification_code_invalid` at `/verification_code`. A
purchase outside the window answers `409 departure_outside_window` and rejects
the claim. A traveller whose rule is not listed in
`payments.touristRefunds.residencyRuleKinds` answers `409 residency_rule_failed`
and rejects the claim. A claim waiting for an inspection answers
`409 inspection_pending`.

When the window and residency checks pass and the claim's total spend is under
`payments.touristRefunds.inspectionValue`, the claim is validated at once as
`exit_validated`. Otherwise it waits as `inspection_required` until a customs
officer records the inspection with `POST /api/v1/tourist-claims/{claim}/inspection`.
Send `decision` as `passed` or `rejected`; a rejected inspection also needs a
`reason` and rejects the claim as `rejected_border`. A claim that is not waiting
for an inspection answers `409 invalid_state`. Both routes are for customs
officers only: a refund operator receives `403 operator_cannot_validate` and
another caller receives `403 role_missing`.

The claim moves from `issued` through `at_border` to its checked state. The
daily `tourist_expiry` job moves claims whose purchases are past the exit
window to `expired` while they still await their exit check or inspection.

### Tourist claim payouts

Send an optional `Idempotency-Key` with the payout request. If the response
is lost, repeat the same request and key to recover the original `200`
without recording another payout.

A payments officer records the payout of an exit-validated claim with
`POST /api/v1/tourist-claims/{claim}/payout`. The claim's configured payout
mode selects the rail and the refundable amount is the claim's VAT total. A
claim waiting for an inspection answers `409 inspection_pending`; a claim that
has not been exit validated answers `409 exit_not_validated`; a claim already
paid answers `409 claim_already_paid`. A claim reserved for an operator
reimbursement answers `409 invalid_state`, even if the claim still reads
`exit_validated`.

A `card` credit or `cash_desk` payment supplies the SHA-256 digest of the
payment evidence in `evidence_sha256` and is confirmed at once. Each card
receipt can pay only one card claim. Reusing the digest, even with different
letter casing, returns `409 evidence_conflict` at `/evidence_sha256`. The
second claim remains `exit_validated`.

A cash desk payout above `payments.touristRefunds.cashCap` answers
`409 cash_cap_exceeded`. The paying account is the pack bank account whose
purpose is `refund`.

A `bank_transfer` or `operator` payout supplies a verified
`payout_account_reference`. The claim moves to `payout_queued` and joins a
prepared payout batch as an instruction when its reference is listed in
`POST /api/v1/payout-batches`. Confirmation moves the claim to `paid`, sends
`tourist_refund_paid` with the claim reference, amount and paying account to
the ledger, and publishes `tourist_claim_paid`.

A rejected direct instruction returns the claim to `exit_validated`. A
write-back or unclaimed payment also returns the claim to `exit_validated`
and requests a reversal of the original credit. Until Accounting confirms
that reversal, a new request answers `409 invalid_state`. To retry, record
the payout again with a verified destination and prepare and sign a new
batch. Each attempt has its own bank identifier. Use the `end_to_end_id`
from the relevant batch when recording an outcome.


### Operator reimbursements

Send an optional `Idempotency-Key` when creating a reimbursement. Repeating
the same request with that key returns the original `201` and `Location`
without creating another reimbursement or batch.

A refund operator claims one reimbursement for a list of its own
exit-validated, unpaid tourist claims with payout mode `operator` using
`POST /api/v1/operator-reimbursements`. Send a verified
`payout_account_reference` and at least one entry in `claims`. The operator is
the authenticated principal's registered operator. A claim whose exit is not
validated answers `409 exit_not_validated` at its claim pointer, a claim of
another operator answers `403 not_claim_operator`, and a claim already paid
answers `409 claim_already_paid`. An exit-validated claim with another payout
mode returns `409 invalid_state` at its list position, such as `/claims/1`.
A refused list creates no reimbursement or payout instruction. The request
reserves every listed claim as soon as it succeeds. An individual payout
already queued for any claim prevents the entire reimbursement with
`409 invalid_state` at that claim, the same reason that answers a payout of a
claim reserved for a reimbursement.

If an existing reimbursement includes a claim with another payout mode,
release and confirmation return `409 invalid_state`. The claim stays
reserved for reconciliation and the service holds any pending handoff.

One prepared payout batch holds a single instruction for the total of the
listed claims, paid to the operator's account. The refundable amount is each
claim's VAT total, and the operator's disclosed commission is only checked
against the pack cap. A treasury officer releases the batch through the payout
batch routes. The reimbursement becomes `confirmed` when the channel confirms
delivery or the bank accepts or settles the payout. Each claim becomes `paid`
with a `tourist_claim_paid` event and one `tourist_refund_paid` instruction to
the ledger. A later settlement updates the instruction and batch without
paying the claims again. A rejection before confirmation leaves the claims
unpaid. A rejection after confirmation, or a return after settlement, reverses
each claim's credit and moves each claim back to `exit_validated`. The
reimbursement returns to `pending` with its claims reserved until a treasury
officer closes it.
An attempt to reimburse a reserved claim answers `409 invalid_state` at
`/claims`. An already paid claim still answers `409 claim_already_paid`.

Cancelling or withdrawing the prepared batch before release marks the
reimbursement `cancelled` and releases its claims. The original lines remain
readable. The operator can submit a new request for the unpaid claims.

`GET /api/v1/operator-reimbursements/{reimbursement}` returns the
reimbursement, its claim lines, total, state, payout batch reference and
`payout_instruction_state` to payments staff roles. A bank rejection of
the group or the individual instruction marks the instruction `failed`
and records `RJCT` in its history. An unpaid reimbursement stays `pending`
until a treasury officer closes it. A later acceptance or settlement cannot
pay it. The claims remain reserved until then. Another reimbursement request
answers `409 invalid_state` and an individual payout answers `409 invalid_state`.
A rejection after confirmation does not reverse an existing posting.

A treasury officer with `release_payout` closes a pending reimbursement whose
payout the bank rejected, recalled or left unclaimed with
`POST /api/v1/operator-reimbursements/{reimbursement}/closure` and a `reason`
of up to 500 characters. The reimbursement becomes `cancelled`, its claims are
released and the reason is kept in its audit history. The bank outcome and any
reversed credit stay as they were and no money moves. The operator then
requests the unpaid claims again with a new reimbursement. A reimbursement
that is confirmed, prepared or awaiting the bank answers `409 invalid_state`,
as does one whose credit reversal Accounting has not answered. A missing
`reason` answers `422` at `/reason`. Closing a reimbursement that is already
`cancelled` returns it again and writes no second audit record.

### Bulk claim files

A licensed operator uploads a JSON or CSV file of claims with
`POST /api/v1/tourist-claim-batches` as a multipart request with a `file` part.
A JSON file is an array of claim objects shaped like a single claim body. A CSV
file has a header row naming claim columns; one data row is one claim with one
invoice, and an optional `invoices` column may instead hold a JSON array of
invoices. The reply is `202` with a `Location` header and a status link. An
expired operator licence or bond answers `409` with `operator_licence_expired`
or `operator_bond_expired`, the same file uploaded twice answers `409` with
`batch_already_loaded` at `/file` and creates nothing new, and a missing or
malformed file answers `422` with `file_malformed` at `/file`.

The `bulk_tourist_claims` job validates each row like a single claim, reports a
refused row with its field pointers and reasons, and turns each valid row into
a tourist claim. `GET /api/v1/tourist-claim-batches/{batch}` returns the batch
state, row counts and one result per row with its outcome, claim reference or
issues.

## Agency claims

Agency claims are optional. They are mounted only when the active country pack
sets `payments.refunds.agencyOffsets.enabled` to true. The pack lists the
recognised agencies in `payments.refunds.agencyOffsets.agencyOrder`. When the
switch is off, every agency claim route answers `404` and none appears in the
served route contract.

A refund officer records a claim with `POST /api/v1/agency-claims`, naming the
`agency`, `taxpayer_reference`, `amount_outstanding`, `basis` and
`evidence_sha256`. The claim starts `proposed`. An agency the pack does not
list answers `422` with `agency_unknown` at `/agency`; a blank basis answers
`422` with `basis_required` at `/basis`; a missing or malformed digest answers
`422` with `evidence_required` at `/evidence_sha256`. Repeating the request
with the same `Idempotency-Key` returns the stored claim and records nothing
new.

`GET /api/v1/agency-claims/{agency_claim}` returns one claim. Payments
officers, refund officers and refund approvers may read claims; other
authenticated callers, including the taxpayer, receive `404`.

`POST /api/v1/agency-claims/{agency_claim}/decision` records a decision by a
different officer. `approve` moves a proposed claim to `active` and `reject`
moves it to `rejected`. Withdrawal takes two steps: one officer records a
withdrawal request and a second officer confirms it to `withdrawn`. The maker,
or the officer who requested withdrawal, receives `403` with
`maker_is_approver` when trying to confirm the decision.

## Refund claims

The taxpayer owner, a refund officer or an agent with a current
`request_refund` mandate for the tax type can open and read a claim.
An insufficient mandate returns `403 mandate_action_missing`.

Send `POST /api/v1/taxpayer-accounts/{account}/refund-claims` with an
`Idempotency-Key` and a verified payout account belonging to the same taxpayer.

```json
{"amount":"110.00","payout_account_reference":"payout-example"}
```

A successful request returns `201` and a `Location` for the claim. The pack
sets the refund floor by tax type. With a floor of 10.00, a reservable credit
of 150.00 and a refundable net credit of 110.00 after debt, both 10.00 and
110.00 qualify. A claim for 9.99 returns `422 below_refund_floor`. A type
without a refund policy returns `422 tax_type_not_refundable` at `/account`.

A request over the account limit returns `422 amount_above_reservable_credit`.
One within that limit but above the taxpayer’s net credit returns
`422 amount_above_refundable_credit`. Both report the two limits and the
held part of reservable credit in the detail for `/amount`. Assessed credit
can be reservable before its due day, when it first counts towards net credit.

A missing or unverified destination returns `409 payout_account_unverified`.
A destination cooling off returns `409 payout_account_cooling_off`. A suspended destination returns `409 account_suspended`.
Only one claim can be open per taxpayer across all accounts. Another
request returns `409 claim_already_open`.

For tax types configured for assessment intake, the daily job considers
the smaller of the account’s reservable credit and the taxpayer’s refundable
net credit. It leaves zero balances alone. A positive amount below the floor
is recorded as `carried_forward` without reserving credit. If the owner needs
a verified payout account, the portal asks for one once per account.

Use `GET /api/v1/refund-claims/{claim}` for the original `amount` alongside
current `reservable_credit`, `held_credit` and `refundable_net_credit`.
A `submitted` claim asks the ledger to reserve credit under its claim
reference, for example `RFC-1`. The claim becomes `reserved` once the
ledger confirms the amount. It remains open while the credit is reserved.

A claim that needs held credit waits in `verifying` and identifies the lot
in `credit_reference`. This also applies if free credit falls before the
ledger processes the request. Once the ledger confirms the hold release,
the claim returns to `submitted` and requests a reservation.

Other ledger refusals close the claim as `refused` with a `refusal_reason`.
A read of a claim blocked by a journal returns `409 journal_lock_active`.
The problem detail names the blocking request if it was still open when
Payments received the refusal.

When the ledger confirms the reservation, Payments scores the claim against
the pack's risk rules using earlier claims, the taxpayer's registration day,
the trusted-trader tier, the payout account's age, the account identifier
index, and the declared turnover and input and output VAT of the return behind
the credit. A claim with no return behind it does not fire the ratio rule. If
Filing cannot answer, scoring waits without recording a score and the reserved
claim is scored again later. A configured trusted-trader tier lowers the score
by its pack weight and is listed as a `trusted_trader` rule. A green claim
inside the pack automatic band becomes `approved` with `approved_by_system`
true and sends `refund_approved` without an officer decision. A green claim
outside the band becomes `pending_approval`. An amber claim becomes
`verifying`. A red claim becomes `verifying`, pauses the claim clock with
`audit_referral` and publishes `refund_audit_referred`. After a green claim is
paid, Payments selects it for audit at the pack's sample rate by a
deterministic hash of the claim reference and publishes `refund_audit_sampled`.

A payments, refund or refund approver officer reads the recorded score with
`GET /api/v1/refund-claims/{claim}/risk-score`. The answer names the pack
edition, assessment day, score, lane and every configured rule with its
weight, whether it fired, any minimum lane and the fact used.

A commissioner raises a circuit breaker for a tax type or a risk lane with
`POST /api/v1/refund-circuit-breakers`. Send `scope` as `tax_type` or `lane`,
`target` as the tax type or lane, and `kind` as `pause` or `tighten`. A
`pause` breaker stops automatic approval for its scope, so a green claim that
would have been approved by the system waits in `pending_approval` instead.
A `tighten` breaker supplies an `automatic_band` lower than the pack automatic
band and is used instead of the pack band. The active breakers are read in the
same transaction that routes the claim. An unknown scope, target, kind or
non-lower band returns `422`; raising a second active breaker for the same
scope and target answers `409 breaker_active`, and repeating the request with
the same `Idempotency-Key` replays the stored breaker. A caller without the
`commissioner` role receives `403 role_missing`.

`GET /api/v1/refund-circuit-breakers` lists every breaker in raise order.
A pause breaker also holds a claim the system approved earlier: preparing or
releasing a payout batch that includes such a claim answers `409` with
`breaker_active` and the detail names the held claim. The hold stays until a
claim officer approves the claim or the breaker is lifted, and a claim an
officer approved is not held.

To lift a breaker, a commissioner or refund approver sends
`POST /api/v1/refund-circuit-breakers/{breaker}/lift`. The breaker moves to
`lift_requested` and awaits a different commissioner or refund approver, who
sends `decision` `approve` or `reject` to
`POST /api/v1/refund-circuit-breakers/{breaker}/lift/decision`. The requesting
officer receives `403 maker_is_approver`; approving moves the breaker to
`lifted` and rejecting returns it to `active`. A breaker without a pending
lift request answers `409 invalid_state`, and an unknown decision returns
`422 decision_unknown` at `/decision`.

The hourly `surge_watch` job counts refund claims opened in the hour before
its cutoff for each tax type. When the count exceeds the pack baseline in
`payments.surgeWatch.baselineClaims`, it records one `surge_alert_raised`
history alert for that tax type and window. It never raises a breaker.

A green claim on a refundable tax type the pack lists for enrichment waits in
`reserved` while Payments sends a check through its Enrichment port. The
provider's answer arrives at `POST /api/v1/enrichment-answers/{request}` as a
service principal with `answer` set to `match` or `mismatch`. A match releases
the green route; a mismatch moves the claim to `verifying` and its risk lane
to `amber`, and the claim read shows `enrichment_reference` and
`enrichment_answer`. Repeating the same answer returns the stored request
without moving the claim again; a different answer or an expired request
returns `409 invalid_state`; an unknown answer returns `422 answer_invalid` at
`/answer`; and an unknown request returns `404`. When the pack's answer hours
pass without an answer, the hourly job applies the pack timeout action,
releasing the green route or holding the claim in `verifying`.

Use `GET /api/v1/taxpayers/{taxpayer_reference}/refund-claims` to list a
taxpayer's claims. Each item shows its `state`, the ledger `set_offs` with
each cleared `liability_reference`, `tax_type` and `amount`, the net
`residual`, credited delay `interest`, the raised `payout` and the claim's
`age_days`. The claimed `amount` equals the sum of set-offs and residual.
The taxpayer owner, an agent with `request_refund` for the claim's tax type
today, or a refund officer in the account's current Registry office may read
the list. A transfer changes staff access on acceptance. Another applicant
or an officer of another office receives `404` on the list. An insufficient
mandate returns `403 mandate_action_missing` at `/mandate`. The individual
claim and risk score retain their separate role grants without an office
restriction.

A refund officer records the outcome of verifying an amber or red claim with
`POST /api/v1/refund-claims/{claim}/verification-outcome`. The body names a
`recommendation` of `approve`, `reduce` or `reject`, the evidence digest in
`evidence_sha256`, and optionally a `rationale`. The claim leaves `verifying`
for `pending_approval` and opens the banded review with the recording officer
as its maker, so that officer receives `403` with `maker_is_approver` when
trying to decide it. The response names the first required `next_role` and the
`remaining` approvals at that level. A missing or malformed digest returns
`422` with `evidence_required` at `/evidence_sha256`; an unknown recommendation
returns `422` with `recommendation_unknown` at `/recommendation`; and a claim
that is not a risk-routed verifying claim returns `409` with `invalid_state`.
A verifying claim cannot leave that state through the recommendation route.

Moving a verifying claim to a lower risk lane uses
`POST /api/v1/refund-claims/{claim}/lane-override` with a lower `lane` and a
nonblank `rationale`. The first officer's request is recorded as `pending` and
neither the claim nor its effective lane changes until a different refund
officer repeats the same lane, which records it as `confirmed`. The proposing
officer receives `403` with `maker_is_approver` when trying to agree to their
own request. A lane that is not lower returns `409` with `lane_not_lower` at
`/lane`; a blank rationale returns `422` with `rationale_required` at
`/rationale`; and an unknown lane returns `422` with `lane_invalid` at `/lane`.
Both the proposal and the agreement append history records naming the risk
score that the override replaced.

A refund officer sends `POST /api/v1/refund-claims/{claim}/recommendation`
with a nonblank `rationale` to open approval for a `reserved` or risk-routed
`pending_approval` claim. The review pins the band of
`payments.approvals.refund` that contains
the claimed amount. The claim moves to `pending_approval` and its response
names the first required `next_role` and the `remaining` approvals at that
level. A blank rationale returns `422` with `rationale_required` at
`/rationale`; a claim in another state returns `409` with `invalid_state`; a
caller without the refund officer role returns `403` with `role_missing`.
Recommending a claim again after it was returned for information reopens the
same pinned review with the new officer as its maker.

Send `POST /api/v1/refund-claims/{claim}/decision` with `decision` set to
`approve`, `reduce`, `reject` or `return_for_information` and a nonblank `rationale`.
Rationales are stored with each decision and are never edited. An unknown
decision returns `422` with `decision_unknown` at `/decision`, and a blank
rationale returns `422` with `rationale_required` at `/rationale`. Each
decision in an approval round is taken by a principal who holds the current
level's role and has not already decided on the claim. The maker receives
`403` with `maker_is_approver`, another role receives `403` with
`role_not_in_band`, and a second decision by the same principal returns
`409` with `already_voted`. Repeating a decision with the same
`Idempotency-Key` and body replays the stored response and records no second vote.

An `approve` counts towards the current level. When it satisfies the last
level, the claim becomes `approved` and Payments places `refund_approved` in
its outbox for the reserved amount. Otherwise the claim stays
`pending_approval` and names the next required `next_role`. `reject` closes
the review and moves the claim to `rejected`, cancelling an active
reservation. `return_for_information` closes the review and returns the claim
to `reserved`, or `verifying` while it names a held credit, so it may be
recommended again. Each decision appends `refund_claim_decided` version 1 to
the Payments outbox with the decision, rationale and resulting state.

For a reserved claim, use `reduce` with the new total in `amount`. For example,
to keep 600.00 of a 1000.00 reservation, send the following decision.

```json
{"decision":"reduce","amount":"600.00","rationale":"Evidence supports only part of the claim."}
```

The amount must be positive, at least the tax type's payout floor and below
the current claim amount. A missing or invalid amount returns `422` with
`reduced_amount_invalid` at `/amount`. Only `reduce` accepts an amount.

The claim shows `reducing` and its previous amount while Accounting handles
`refund_reservation_reduced`. The refund reference and journal lock stay in
place. On `refund_reserved`, the difference is available again and the vote
counts toward the pinned approval chain. Payments publishes
`refund_claim_decided` with outcome `reduced`. The next approver reviews the
lower amount, or Payments sends `refund_approved` for that amount if the vote
completed the review. A refusal restores `pending_approval` with the previous
amount and vote count.

After Accounting replies with `refund_ready`, the claim shows its
`voucher_number`, `net_residual` and any `set_offs` in ledger order. Each
line identifies a tax liability and the amount cleared. When agency offsets
are enabled, an approved claim with a positive residual and active agency
claims enters `offsetting`. Accounting applies the deductions in pack order.
Payments then publishes `refund_set_off_notified` with the tax breakdown,
any `agency_offsets` (agency code, claim reference, amount and basis) and
the remaining payable. A zero residual closes
the claim as `settled_by_set_off` without a payout. Otherwise the claim
enters `awaiting_funding`. The notice carries `net_residual` for the residual
and `interest` as its own line for delay interest credited to the payable. If
Accounting refuses the approval, the claim returns to `pending_approval` with
a `refusal_reason`. An officer can recommend it again to start a fresh review.

When the ledger settles the refund payable and marks the claim `paid`,
Payments publishes `refund_settled_notified` with the approved amount, every
tax set-off, any agency offsets, the credited interest line and the amount
paid. The signed lines reconcile: approved amount less each set-off plus
interest equals the amount paid. The set-off and settlement events each render
one owner notice from the pack's family when an owner can be resolved.

Use `GET /api/v1/refund-interest-statements?taxpayer_reference=TP-EXAMPLE&year=2026`
to read the yearly statement of refund interest paid to a taxpayer. The reply
names the taxpayer, year, currency, `total_interest` and each refund's
`refund_reference` and `interest` credited in that calendar year in the pack
timezone. A missing taxpayer reference returns `422` with
`taxpayer_reference_required` at `/taxpayer_reference`; an invalid year returns
`422` with `year_invalid` at `/year`. The taxpayer owner, an agent with
`request_refund` for the claim's tax type today, or a refund officer in the
account's office may read the statement. Another applicant or an officer of
another office receives `404`.

The claim read also reports the refund clock: `due_day`, `net_age_days` and
every `pauses` row with its `reason`, `opened_at` and optional
`closed_at`. The acceptance day is day zero and each later counted day moves
the clock forward. Net age is the elapsed days in the pack's calendar or
working-day count less paused days, never below zero and never above the
elapsed days. A pause counts from its opening day up to the day before it
closes, and an open pause counts through the evaluation day. The due day is
the counted day on which the net age reaches the pack limit. A pause opens
once per claim and reason; a second request while it is open leaves the
existing pause. The daily
`refund_clock` job closes claimant response pauses when the pack's claimant answer window
has ended.

`POST /api/v1/refund-claims/{claim}/withdrawal` closes a claim before
approval. The claimant withdraws it to `withdrawn`; a refund checker rejects
it to `rejected`. A `submitted` or `reserved` claim sends `refund_cancelled`
to release its reservation and publishes `refund_claim_decided`. Another
claim for the same taxpayer answers `409 claim_already_open` until the ledger
answers that cancellation with `instruction_applied`. Withdrawing a
`verifying` claim waiting for held credit closes it at once without
`refund_cancelled`, so another claim can be opened immediately. An approved
or otherwise closed claim answers `409 invalid_state`.

### Information requests

A refund officer asks a claimant for evidence with
`POST /api/v1/refund-claims/{claim}/information-requests` and a `description`.
Requests are numbered from 1 for each claim. An open request pauses the claim
clock with reason `information_request` at the request instant and publishes
`refund_claim_decided` with outcome `information_requested`. A second request
while one is open returns `409` with `information_outstanding`. A blank
description returns `422` with `description_required` at `/description`, and a
claim that is no longer open returns `409` with `invalid_state`.

The owner or an agent with a current `request_refund` mandate answers with
`POST /api/v1/refund-claims/{claim}/information-requests/{number}/response`
and the evidence digest in `evidence_sha256` (64 hexadecimal digits). The
pause closes at the response instant and the clock runs again. A response
after the pack's answer window leaves the pause closed at that window's end.
A missing or malformed digest returns `422` with `evidence_required` at
`/evidence_sha256`. An already answered request returns `409` with
`invalid_state`.

### Refund verification

A claim covered by free credit proceeds immediately. When a claim needs
held credit, its clock pauses with `pause_reason` set to `filing_hold`.
A decision on the waiting claim conflicts with the hold (`409 refund_hold_active`).

A refund officer can use the claim’s `verification_reference` with
`GET /api/v1/refund-verifications/{verification}`. A filing flag may open
a verification even before a claim exists. If its state is `awaiting_credit`,
the hourly lookup checks the return version for a posting. A release at
this point returns `409 credit_not_posted`.

To propose an outcome, send the current revision to
`POST /api/v1/refund-verifications/{verification}/decision`.

```json
{"revision":1,"decision":"release","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
```

Both `release` and `decline` require a digest. A missing or malformed digest
returns `422 evidence_required` at `/evidence_sha256`. A second refund officer
checks the evidence and sends `{"revision":2,"decision":"approve"}` using
the new revision. The maker receives `403 maker_is_approver`.

An approved release enters `releasing`. Only the ledger’s confirmation
closes the pause and sends the reservation. An approved decline closes
the claim as `rejected`, recording `verification_declined` as the history
reason. No cancellation is needed because the ledger has no reservation to
undo.

### Refund funding

A treasury officer with `release_payout` records that funds are available for
claims awaiting funding with `POST /api/v1/refund-fundings`. The body lists
the claim references in `claims` and may also carry the `total`. Every claim
must be `awaiting_funding`; otherwise the answer is `422` with
`claim_not_queued` at `/claims/{index}` using zero-based positions. An empty
list answers `422` with `claims_required` at `/claims`, a blank reference
answers `claim_required` and a repeated reference answers `claim_duplicated`
at its index. An optional `total` that is not a positive pack amount answers
`422` with `invalid_amount` at `/total`, and one that differs from the sum of
the claims’ net residuals answers `422` with `total_mismatch` at `/total`.

The recording officer must not be the maker or an approver of any claim in
the list; otherwise the answer is `403` with `approver_is_funder`. A recorded
funding returns `201` with its reference, total, currency, claim references,
recording principal and instant. It moves every listed claim to `queued` and
increases its revision. An unfunded claim still reads `awaiting_funding` with
its age. `GET /api/v1/refund-fundings` lists recorded fundings in reverse
recording order. A caller without the release payout role receives `403` with
`role_missing`.

### Payout batches

Preparation, withdrawal, signature and cancellation each accept an optional
`Idempotency-Key`. Use a separate key per command. With the same principal,
method, path, query and body, a retry returns the stored response, including
the original batch state. A signature replay never signs or hands off the file
again. Reusing a key with different content returns `409 idempotency_key_conflict`.
While a command is running, a duplicate returns `409 idempotency_in_progress`
with `Retry-After: 1`.

A treasury officer with `release_payout` prepares a payout batch from
`queued` claims with `POST /api/v1/payout-batches`. The body lists the claim
references in `claims`. Each claim produces one `queued` instruction for its
ledger residual payable, not the originally claimed amount, and the
instruction's `end_to_end_id` is the claim reference. Pending micro-deposit
verification challenges add one `queued` instruction each, with the one-time
code in the instruction's remittance text, identified by
`verification_deposit_reference`. The batch records its total, currency,
preparer and preparation instant, and every instruction carries its payout
account reference and amount.

For a late claim, preparation first sends the final `refund_interest_due`
counted to the preparation day. While the `refund_interest_credited` answer is
outstanding, the request answers `409` with `interest_pending` at `/claims`
and stores no batch. Once answered, the claim instruction carries the payable
the ledger answered, and settling the bank payout sends `refund_disbursed`
for that same amount.

Preparing a batch also builds its `pain.001.001.09` payment file once and
stores the bytes with their SHA-256 digest, instruction count and control sum.
The stored file never changes afterwards. A batch above the pack's payout file
instruction-count or amount limit answers `422` with `batch_too_large` at
`/claims`, and no batch is stored.

A claim that is missing, not `queued`, or already in a live batch answers
`422` with `claim_not_queued` at `/claims/{index}` using zero-based positions,
and no batch is created. Blank references, repeated references and an empty
list carry the same field validation as refund funding. A payout account that
is not verified answers `409` with `payout_account_unverified`, and one still
cooling off answers `409` with `payout_account_cooling_off`. A system-approved
claim held by an active pause circuit breaker answers `409` with
`breaker_active`. The database also refuses any instruction written for an
account that is not verified.

A claim may sit in one live batch at most. This includes each claim within
an operator reimbursement. An individual claim reserved by an operator
cannot be prepared separately (`422 claim_not_queued`). Signing a batch
with conflicting tourist payout routes answers `409 invalid_state`. Channel
retries also hold conflicting files. Reconcile the frozen files and channel
receipts with bank evidence before taking further action.

The officer who prepared a batch may withdraw a `prepared` batch with
`POST /api/v1/payout-batches/{batch}/withdrawal`. The batch and its
instructions move to `withdrawn`, and its claims remain `queued` so they can
join a later batch. Another officer receives `403` with `owner_only`, and a
batch that is not prepared answers `409` with `invalid_state`.

A second treasury officer with `release_payout` releases a prepared batch with
`POST /api/v1/payout-batches/{batch}/signature`. The stored file's SHA-256
digest is recomputed and compared with the stored digest; a mismatch answers
`409` with `digest_mismatch` and nothing is signed or handed over. The preparer
receives `403` with `preparer_is_releaser`, and an officer who made or approved
any claim in the batch receives `403` with `approver_is_releaser`. Release
signs the frozen file, stores the signature and `signing_key_id` with the
batch, moves the batch to `released` and its instructions to `sent`, and
commits one pending channel handoff in the same transaction. A new signature request
without the original key answers `409` with `batch_already_released`. It can retry
a pending handoff until the channel confirms the message or a matching
bank report confirms receipt. The channel uses the same message ID on retry.

A treasury officer with `release_payout` cancels a prepared batch with
`POST /api/v1/payout-batches/{batch}/cancellation`. The batch moves to
`cancelled` and its instructions to `withdrawn`, so its claims can join a
later batch. A released batch answers `409` with `batch_already_released`, and
another non-prepared state answers `409` with `invalid_state`.

`GET /api/v1/payout-batches` lists payout batches in reverse preparation
order. Each entry shows its reference, state, currency, total, instruction
count, control sum, preparer, preparation instant and revision. A caller
without the release payout role receives `403` with `role_missing`.

`GET /api/v1/payout-batches/{batch}` returns one prepared, withdrawn, released
or cancelled batch with its instructions. A caller without the release payout
role receives `403` with `role_missing`; an unknown batch receives `404`.

`GET /api/v1/payout-batches/{batch}/file` returns the stored payment file bytes
with `Content-Type: application/xml; charset=utf-8`. The `X-Content-SHA256`
header carries the stored SHA-256 digest, `X-Instruction-Count` the stored
instruction count and `X-Control-Sum` the stored control sum. Reading the file
twice returns the same bytes and digest. A caller without the release payout
role receives `403` with `role_missing`; an unknown batch receives `404`.

A treasury officer with `release_payout` loads a bank `pain.002` status report
with `POST /api/v1/payout-status-files`. Send it either as a multipart `file`
part or as a raw XML body. A malformed or unknown document returns `422` with
`status_file_malformed` at `/file`, and a transaction naming an instruction the
batch does not hold returns `422` with `end_to_end_unknown` at `/file`. Status
files are deduplicated by SHA-256 digest: loading the same file again returns
`409` with `status_file_already_loaded` and changes nothing.

Payments checks the destination when preparing and sending a payout.
A later change in verification status does not block settlement, rejection
or recall of the released instruction.

The creation instant orders group acceptance. An earlier `ACSC` or `RJCT`
for an instruction still in `sent` takes effect even if a newer report has
already arrived for this batch.
An accepted or rejected group, or a settled or rejected instruction, confirms
receipt of the whole file before the status changes commit. This preserves
the channel attempt count and last error. Neither the retry job nor another
signature sends the file after that confirmation.

If an operator confirmation or direct settlement conflicts with another
payout for the same tourist claim, the import answers `409 invalid_state`
and rolls back. Retain the report for reconciliation. A paid claim alone
cannot establish settlement of an individual instruction.

An accepted group moves a released batch to `accepted`. A settled transaction
moves its `sent` instruction to `settled`. For ordinary refunds it publishes
`refund_disbursed` for the instruction payable amount. A batch with some
instructions settled reads `part_settled` and one with every instruction
settled reads `settled`. Once Accounting confirms an ordinary refund with
`refund_settled`, the claim moves from `queued` to `paid`. A rejected
transaction moves its `sent` instruction to `failed`. For ordinary refunds
this sends `refund_failed` to Accounting with the bank reason. A repeated
rejection changes nothing and sends no second instruction. A caller without
the release payout role receives `403` with `role_missing`.

Check the `201` response for `holds`, even when `applied` is true. Each hold
identifies the one-based `line_number` across all payment groups, the
`end_to_end_id` and the `reason`. Unaffected lines can still take effect.
Confirming a pending handoff sets `applied` to true even when all lines are
held. Held lines cannot settle or fail an instruction. The group cannot confirm an operator reimbursement or change
batch status while a line in the report is held.

- When supplied, `OrgnlTxRef/Amt/InstdAmt` must match the instruction in
  minor units and its `Ccy` must match the frozen payment file. The reasons
  are `invalid_amount`, `amount_differs` and `currency_mismatch`. A report
  may omit the amount. An amount without its currency is held.
- Every occurrence of a repeated identifier is held with
  `duplicate_end_to_end_id`. A transaction inconsistent with a terminal
  group status is held with `group_status_conflict`.
- `settlement_after_failure` and `rejection_after_settlement` flag conflicting
  outcomes. Neither reverses an earlier decision. A settlement reported for
  a failed refund blocks further claims, batch preparation and release on
  that ledger account with `409 refund_hold_active` at `/account`. Changing
  the payout account cannot clear this hold. Pending sends are also blocked.

For reconciliation, join `payments.payout_status_file_line.file_reference`
to `payments.payout_status_file.reference`, then use the batch reference and
end-to-end ID to find the instruction. The file row preserves the uploaded
bytes. Its lines retain the status, bank reason, amount text, parsed minor
units, currency and hold reason.
Reports loaded before line storage began have only the original metadata.

### Payout outcomes

A treasury officer with `release_payout` records an officer's outcome for one
payout instruction with `POST /api/v1/payout-instructions/{instruction}/outcome`.
The instruction is named by its `end_to_end_id`. The body carries `outcome` and
an optional bank `reason`. For ordinary refunds, `failed` moves a `sent` instruction to `failed` and
sends `refund_failed`. `unclaimed` moves a `settled` instruction to `unclaimed`
and `written_back` moves one to `recalled`; both send `refund_recalled`. An
unknown outcome returns `422` with `outcome_unknown` at `/outcome`. An
instruction that already has an outcome, or cannot take the requested
transition, returns `409` with `payout_already_settled`. An unknown instruction
returns `404`; a caller without the release payout role receives `403` with
`role_missing`.

For tourist and verification deposit payments, a failure before payment
creates no ledger entry. A return of a paid instruction requests
`tourist_refund_reversed` or `verification_deposit_reversed` for the original
amount. Accounting links the reversal to the original credit. Missing or
conflicting payment evidence requires reconciliation. No outcome resends
a file.

A returned debit on the refund paying account recalls a settled refund
only when its magnitude equals the instruction amount. A short or excess
return stays `unmatched` with reason `amount_differs` and the claim reference
in `payments.bank_line.return_claim_reference` for reconciliation. The claim
stays paid and no reversal is posted. An exact return moves the instruction
to `recalled` and sends `refund_recalled` with the bank return reason.
When Accounting answers `refund_returned`, the claim moves from
`queued` or `paid` to `returned` and Payments publishes `refund_returned_notified`.
A superseded destination stays superseded. Otherwise the account moves to
`suspended` with the recorded bank reason.
A new claim to the suspended account is refused with `409 account_suspended`.
A returned claim is closed; paying again needs a new claim.

## Payout accounts

Use `POST /api/v1/payout-accounts` to register a taxpayer's payout account.
The body names the `taxpayer_reference`, `account_identifier`, `holder_name`
and `step_up_proof`. A step-up proof is a one-time code the taxpayer owner
received on a contact channel on file. A missing proof, or a non-blank proof
that no issued code matches, answers `409` with `step_up_required`. Only the
taxpayer owner registers online: an agent holding a mandate or another
applicant receives `403` with `owner_only`. A holder name that is not the
taxpayer registered online receives `409` with `third_party_not_allowed`. The
identifier must match the pack's `payments.payoutAccounts.format`; otherwise
the answer is `422` with `account_identifier_invalid` at
`/account_identifier`. A missing holder name answers `422` with
`holder_name_required` at `/holder_name`. A new account starts `unverified`.
Repeating the request with the same `Idempotency-Key` and body replays the
stored answer and registers no second account.

### Third-party accounts

A payments officer with an active office may record an account whose holder
is not the taxpayer at a branch through the same endpoint. The body adds a
`basis` from the pack's `payments.payoutAccounts.thirdPartyBases` list and the
evidence digest in `evidence_sha256` (64 hexadecimal digits). A missing or
unconfigured basis answers `422` with `basis_required` at `/basis`. A missing
or malformed digest answers `422` with `evidence_required` at
`/evidence_sha256`. Online registration of a third-party holder is always
refused with `409` `third_party_not_allowed`.

The account keeps `third_party_approval_state` set to `pending` until two
distinct payments officers approve it at
`POST /api/v1/payout-accounts/{account}/third-party-approval` with no body.
The schedule is pinned from `payments.approvals.third_party_account`. The
recording maker receives `403` `maker_is_approver`; a caller without the
payments role receives `403` `role_missing`; the same officer approving twice
receives `409` `already_voted`. Read results show `third_party_basis` and the
approval state. Verification is refused with `409` `third_party_not_allowed`
until both officers have approved.

`GET /api/v1/payout-accounts/{account}` and
`GET /api/v1/taxpayers/{taxpayer_reference}/payout-accounts` return the
account records with only the last four identifier characters visible. The
full identifier is sealed at rest and kept in clear nowhere. Reading it in
clear is a protected read and leaves an audit record. The owner, an agent
whose mandate covers the taxpayer, or staff may read the masked account;
another applicant receives `404`.

### Share a payout account across taxpayers

Payments counts the distinct live taxpayers whose payout accounts share a
blind index. When the count exceeds the limit for the registering taxpayer's
kind in `payments.payoutAccounts.sharedAccountLimits`, the new account starts
`suspended` for review. Omitted limits default to one taxpayer, preserving
single-owner behaviour. Every claim on an account whose shared count exceeds
the limit fires `shared_payout_account` and enters the red risk lane.

An officer with an active office records a sharing approval with
`POST /api/v1/payout-account-links` naming an existing payout account and at
least two distinct taxpayers, such as a joint or family account. The link is
recorded as `pending`; a different payments officer approves it with
`POST /api/v1/payout-account-links/{link}/approval`. Approved links leave the
named taxpayers out of the shared count. The recording officer receives `403
maker_is_approver` for approving their own link, a repeat approval answers
`409 already_voted`, and another applicant cannot record or approve links.

### Verify a payout account

Both officers use `POST /api/v1/payout-accounts/{account}/verification`.
To verify a bank letter, the first officer sends `method` set to `bank_letter`
and the letter's SHA-256 digest in `evidence_sha256` (64 hexadecimal digits).
Omit `decision` to start an attempt. An `unverified` or `rejected` account
becomes `verifying`.

A different officer sends the same method and digest with `decision` set to
`verified` or `rejected`. Each successful call returns the masked account
with its new state. A different digest returns `409 evidence_conflict` and
leaves the check pending.

The officer who recorded the letter receives `403 maker_is_approver` for
either decision. Callers without the pack's `manage_payments` permission
receive `403 role_missing`. An unsupported method returns
`422 method_not_allowed` at `/method`. A missing or malformed digest returns
`422 evidence_required` at `/evidence_sha256`.

To check the account with the payee provider, send `method` set to
`provider_check` without `decision` or `evidence_sha256`. An `exact` match
moves the account to `verified`, a `close` match leaves it `verifying` for
an officer to decide, and no match moves it to `rejected`. The check row
records the provider outcome. An officer decides a pending close match by
sending the same method with `decision` set to `verified` or `rejected`. If
the provider is unavailable the answer is `503` and no attempt is counted.

To verify a payout account by micro deposit, the taxpayer owner or a payments
officer sends `method` set to `micro_deposit` without a code. Payments draws an
amount below the pack's `payments.verificationDeposit.maxAmount`, generates a
one-time code, stores only the code's keyed hash with the check, and queues one
instruction with the code in its remittance text for the next prepared payout
batch. A matching code verifies the account. A wrong code returns
`422 code_invalid` at `/code` and counts one verification attempt. After the
pack's `payments.verificationDeposit.expiryDays` days the code is refused with
`409 verification_expired`, after which a new challenge may start. Exhausting
the attempt limit rejects the account and a further code or challenge returns
`409 verification_attempts_exhausted`. Entering the matching code does not post
the deposit itself: when the bank settles the batch instruction, Payments sends
`verification_deposit_paid` so Accounting books one verification deposit
journal. A rejected or returned deposit closes its matching pending challenge
and moves the verifying account to `rejected`. Start a new challenge without
a code to obtain a fresh deposit. An outcome for an older challenge does
not cancel a newer one.

Only an answered check consumes an attempt. The reference pack allows three
attempts per account. A further attempt after the
`payments.payoutAccounts.verificationAttempts` limit returns
`409 verification_attempts_exhausted`. A third-party account needs both
officer approvals before it may be verified.

## Plan simulations

Use `POST /api/v1/taxpayer-accounts/{account}/plan-simulations` to ask for an
instalment plan simulation. The body supplies `track`, `instalments`, `method`
and `down_payment`. The answer says whether the account is eligible and gives
the monthly schedule for the term; it stores nothing. The taxpayer owner, an
agent with a current mandate for the taxpayer, or an officer with the pack's
`manage_payments` permission may simulate a plan. The same access applies to
creating, reading, submitting and withdrawing a plan. The example pack grants
this permission to `payments_officer`. Unrelated callers receive `404`.

The pack's `payments.plans` policy decides the allowed tracks, methods, terms,
arrears range, down payment share and plan interest rate. Arrears are the
account's open collectable liabilities past their due day, less anything on a
hold that stops collection; only components a plan may re-book are covered.
Assessed tax posted but not yet due appears apart in `not_yet_due` and is never
covered. A track, term or method outside the pack's settings answers `422`
with `track_not_allowed`, `invalid_instalments`, `term_too_long` or
`method_not_allowed` at `/track`, `/instalments` or `/method`. A down payment
below the pack's minimum share answers `422` with `down_payment_too_small` at
`/down_payment`.

An account is refused with `409` when its collectable arrears fall below or
above the plan range (`arrears_below_plan_floor`, `arrears_above_plan_ceiling`),
when it already has an active plan (`plan_already_active`), when a return
obligation due on or before the day is outstanding (`returns_outstanding`, whose
detail names the obligation), or when earlier plan defaults exceed the pack
limit (`prior_default`). The schedule finances the arrears less the down payment
in monthly instalments starting one month after the simulation day.

Simulations and plan requests accept the same `method` values when enabled
by the pack. Alongside `annuity` and `equal_principal`, the reference pack offers
two ways to vary the capital due each month.

- `seasonal` divides the financed amount in proportion to the weights of the
  due months. `payments.plans.seasonalWeights` lists twelve positive integers
  from January to December, repeating each year. With weights 1, 2 and 3 for
  the three due months, 6000.00 gives capital of 1000.00, 2000.00 and 3000.00.
- `step_up` increases each month's capital by the fraction in
  `payments.plans.stepUpRate`. The reference value of `0.05` means 5% growth.
  Rounding keeps capital non-decreasing.

Both methods charge interest on the exact remaining balance. The final
instalment takes the remaining capital after rounding. If any instalment would
have zero capital, both endpoints return `422` with `invalid_instalments` at
`/instalments`. Choose a shorter term or finance a larger amount.

## Refund operators

Only a payments officer or refund officer can register a tourist refund
operator with `POST /api/v1/refund-operators`.
The body names the acting `principal`, the `licence_number` and its inclusive
`licence_valid_until` day, the positive `bond_amount` and its inclusive
`bond_expires_on` day, and the disclosed `commission` share. A licence or bond
that ended before the current statutory day answers `409` with
`operator_licence_expired` or `operator_bond_expired`. A commission above the
pack's `payments.touristRefunds.maximumOperatorCommission` answers `422` with
`commission_above_cap` at `/commission`. Missing or malformed fields answer
`422` with field pointers.

`GET /api/v1/refund-operators/{operator}` returns one registered operator.
Payments officers, refund officers, refund approvers, cashiers, till supervisors,
customs officers and refund operators can read it. Other roles receive `403`.
The reply includes the pack's commission cap and exit window days, the
operator's observed `exit_stamp_to_payout_days`, and whether that time is
`within_pack_window`. Both observed timing fields are `null` until paid claims
exist. An operator whose licence or bond has expired cannot submit a claim;
the claim path checks the same expiry rules and answers `409` with
`operator_licence_expired` or `operator_bond_expired`.

### Replace a verified account

The first successful check activates the account immediately. When the taxpayer
already has a verified account, the reference pack gives the owner ten local
calendar days to dispute the replacement. The pack sets this period in
`payments.payoutAccounts.coolingDays`. Zero or an omitted setting retains
immediate verification.

During `cooling_off`, the previous account stays verified. Payments sends a
`payout_account_changed` event so the registry can alert the email address
and phone number on file when the replacement was registered. A cooling
account is ineligible for claims and payout batches. The reason
`payout_account_cooling_off` also pauses open refund clocks: a batch refused
for a queued claim whose account is cooling records a pause with that reason on
the claim, once. On or after `cooling_until`, the daily
`payout_account_cooling` job activates an undisputed replacement, marks the
previous account `superseded` and closes those pauses.

The owner can call `POST /api/v1/payout-accounts/{account}/dispute` while the
replacement cools. The replacement becomes `suspended` and further disputes
return `409 account_suspended`. A payments officer can restart the full
cooling period with `POST /api/v1/payout-accounts/{account}/suspension-lift`
if the previous account remains verified. When the suspended account has no
verified predecessor, the same lift returns it to verified. Both operations
take no body and return the masked account. Only one replacement may cool at a
time.
A competing confirmation returns `409 payout_account_cooling_off`.

## Plan requests

Use `POST /api/v1/taxpayer-accounts/{account}/plans` to save an eligible
simulation as a `draft` plan. The request repeats the simulation inputs and
honours `Idempotency-Key`: repeating it with the same key and content returns
the stored answer and leaves one plan. A
taxpayer self-service request must set `accepted_terms` to true; otherwise the
answer is `422` `terms_not_accepted` at `/accepted_terms`. A Payments officer
requesting a plan for a taxpayer must instead send the SHA-256 digest of the
evidence of the taxpayer's acceptance in `acceptance_evidence_sha256`; a
missing or malformed digest answers `422` `evidence_required` at
`/acceptance_evidence_sha256`. The plan records that digest and marks the
terms accepted. The plan pins the schedule, the covered liabilities and their
amounts with the oldest due day first, the down payment and each covered
liability's share of it, and the SHA-256 digest of the terms shown. A plan is
refused with `409` `plan_already_active` when the account already has an
active plan, or with the simulation's validation and eligibility reasons.

`GET /api/v1/plans/{plan}` returns one plan with its pinned cover, down
payment shares, schedule and any acceptance evidence digest to the owner, a
mandated applicant or an officer with `manage_payments`. Other callers receive `404`.

`POST /api/v1/plans/{plan}/submission` submits a draft. Inside the pack's
self-service arrears and term band the system approves a taxpayer's standard
request itself, records it as approved by the system with no officer deciding,
and publishes `plan_approved` with the full schedule as the contract. Outside
the band, on the `hardship` track whatever the amount, and for an officer
request recorded with acceptance evidence, the plan moves to
`pending_approval` under a pinned banded review. The `hardship` track uses the
pack's longer term while the `standard` track keeps its shorter limit.

`POST /api/v1/plans/{plan}/decision` approves or rejects a plan awaiting
review. The officer must hold the next role pinned by the review band; the
requester, including the officer who requested the plan, receives `403`
`maker_is_approver` and another caller outside the role receives `403`
`role_not_in_band`. Approval publishes `plan_approved`, while a rejection
requires a reason at `/reason` and publishes `plan_rejected` with that reason.
`POST /api/v1/plans/{plan}/withdrawal` cancels a draft or a plan awaiting
review and closes any open review.

When approval leaves nothing to pay upfront the plan moves straight to
`activating` and sends the pinned covered amounts and schedule to the ledger
as `plan_activated`. When a down payment is due the plan moves to
`awaiting_down_payment` and Payments issues one exact composed order for the
pinned shares, valid for the pack's down payment days. A plan read while it
waits answers `409` `down_payment_not_cleared`. Once the order's payment has
cleared and the ledger has allocated every part, the plan moves to `activating`
and sends `plan_activated` with each covered amount less its down payment
share. If the order expires unpaid the plan becomes `lapsed` and money already
paid stays on the debts it paid. The ledger answers `plan_booked` with one
liability reference per instalment: the plan becomes `active` and keeps those
references in schedule order. If the ledger refuses activation, the plan
returns to `draft` with `refusal_reason` set so a new simulation can be drawn
up and the down payment already paid stays on the debts it paid.

The daily `plan_watch` job follows each booked instalment's settlement.
It publishes `plan_instalment_reminder` for an unsettled instalment the pack's
reminder days before its due day. When an instalment remains unsettled after
its due day the plan moves from `active` to `in_grace` and publishes
`plan_in_grace`; settling the overdue instalments inside the pack's grace days
returns the plan to `active`. Re-running the job for the same day sends each
reminder or warning once.

When grace expires with an instalment still unsettled, the job moves the plan
to `terminating`, opens a termination and publishes `plan_defaulted`. When the
pack's default action is `terminate`, Payments sends `plan_terminated` with the
pack's termination penalty at once; when it is `propose`, a two-role review
decides first. An officer with `manage_payments` may propose termination of an active or
in-grace plan with `POST /api/v1/plans/{plan}/terminations`, which opens the
same review; a plan outside those states answers `409 plan_not_active` and a
caller outside the Payments officer roles receives `403 role_missing`.
`POST /api/v1/plan-terminations/{termination}/decision` approves or rejects the
proposal; the proposer receives `403 maker_is_approver` and another officer
outside the next pinned role receives `403 role_not_in_band`. Final approval
sends `plan_terminated` with the pack's penalty. Rejecting the proposal, or
settling the arrears before the instruction is sent, returns the plan to
`active`.

When Accounting unwinds the plan and publishes `plan_unwound`, the plan becomes
`terminated` and records the accelerated amount. No clearance message is sent
to the registry.

When the ledger reports the last instalment settled through `plan_settled`, an
active or in-grace plan becomes `completed` and Payments publishes
`plan_completed` once.

`GET /api/v1/taxpayers/{taxpayer_reference}/plans` lists the taxpayer's plans
with each schedule instalment's liability reference and settlement state, the
total original amount settled, the next and last due days while an instalment
remains open, and the accelerated amount for a terminated plan. When a set-off
settles tail instalments the plan publishes `plan_reduced` with the remaining
instalments and the new last due day; the next instalment keeps its due day and
the schedule is not re-spread. The owner, an agent
with a current `request_plan` mandate for the taxpayer, or an officer with
`manage_payments` may read the list. An unrelated caller receives `404` and an insufficient mandate
returns `403` `mandate_action_missing`.

## Payment report snapshots

Use `GET /api/v1/payment-reports/{kind}` to read a complete Payments report
snapshot for a kind named in `payments.reports.kinds`. Without `day` the reply
is the latest complete snapshot; `day=YYYY-MM-DD` selects the snapshot built
for that day. The daily `report_build` job builds every configured kind for the
most recently ended local day, and a complete snapshot is never rebuilt, so
running the job again for the same day leaves one snapshot per kind. The reply
carries the day the snapshot was built for, the run that built it and its
stored rows. `format=csv` or `Accept: text/csv` returns a CSV export whose
columns start with `kind`, `day`, `built_at` and `run_id`. Reads never build or
recompute a snapshot and never return a part-built one. An unknown kind, a
malformed day or a day with no complete snapshot answers `404` with
`not_found`; an unknown format answers `422` with `invalid_format` at
`/format`. Only Payments staff roles may read a report.

The `refund_ageing` report lists open refund claims at the end of its day by
stage (`verification`, `approval`, `awaiting_funding`, `queued`) and by each
band in `accounting.reports.refundAgeBands`. Each row carries the stage and
`age_band` with the claim `count` and `value` at the pack currency scale.
Awaiting-funding, offsetting and queued claims use the net residual payable,
while earlier stages use the claim amount.

The `refund_turnaround` report lists refund claims opened on or before its day
by opening month (`period`, `YYYY-MM`) and tax type. A claim is within target
when it was paid, settled by set-off or rejected no more than the tax type's
configured refund limit in calendar days after its opening day. Each row
carries the total `count` and `value`, the `within_count` and `within_value`,
the `outside_count` and `outside_value` for the rest, the matching
`within_share_count`, `within_share_value`, `outside_share_count` and
`outside_share_value`, the `limit_days` applied, and `paused_days` counted
beside the measure without subtracting from the calendar days. Shares are
exact decimal fractions of the row's total.

The `electronic_share` report lists cleared payments for its day by
`channel_kind`, with the kind's `count` and `value` at the pack currency scale
and its `share_count` and `share_value` of the day's cleared totals. Each row
also carries `electronic`, the electronic share by count and value
(`electronic_share_count` and `electronic_share_value`), which counts every
channel kind except cash and cheque. Reversed payments are left out.

The `service_charter` report summarises the quarter named by the quarter
containing its day (`quarter`, `YYYY-Qn`). It carries turnaround rows
(`measure` `turnaround`) by `tax_type` with the same counts, values, shares,
limit and paused days as the refund turnaround report; channel mix rows
(`measure` `channel_mix`) by `channel_kind` with the cleared payment counts,
values, shares and `electronic` flag of the electronic share report; and delay
interest rows (`measure` `delay_interest`) by `tax_type`, with the number of
refund claims credited delay interest in the quarter and the interest paid. It
never names a taxpayer, holder or claim. A cell with fewer cases than
`payments.reports.smallCellLimit` is withheld: its row keeps its quarter,
measure and dimension, marks `withheld` true and gives `withheld_reason`
`small_cell`, with no counts or values.

## Payments instructions

Use `GET /api/v1/payment-instructions?state=sent` to list logged Payments
instructions, optionally filtered by `sent`, `answered` or `refused`. Results
are ordered by descending ID. Payments staff roles may read instructions;
other authenticated callers receive `403` with `role_missing`. An invalid
state returns `422` with a `/state` issue.

## Payments health

Use `GET /api/v1/payment-health` to read the current operational health of the
Payments module. Only Payments staff roles may read it. The reply carries
`reference_lookups_refused_last_hour`, which groups refused public payment
reference lookups in the last hour by reason; `oldest_unprocessed_bank_line_age_seconds`,
the age in seconds of the earliest loaded bank line not yet matched, or zero
when none waits; `undelivered_outbox_messages`, the number of outbox messages not yet
acknowledged by every delivery, including those without a delivery row yet;
`unanswered_instructions`, the count of logged instructions still waiting for
an answer; and `payout_instruction_rejection_share`, the decimal
share of refused instructions among those sent in the last 30 days, where
`0.25` is twenty-five percent and an empty string means none were sent. Each
metric writes a structured log line when its value changes between reads.

## Payment orders

Payments issues one order of kind `liability` for each open liability from
Accounting's settlement facts. `GET /api/v1/payment-orders/{order}` reads one
order by its payment reference number, and
`GET /api/v1/taxpayer-accounts/{account}/payment-orders` lists an account's
orders. A later fact replaces the open amount by component and the due date
and keeps the reference; a partly settled liability moves the order to
`part_paid` with its remaining open amount, a settled liability moves it to
`paid` and a void liability moves it to `cancelled`. The `liability_backfill` job walks
open liabilities from the ledger and writes the same facts and orders before
live settlement events arrive. An unknown reference answers `404`
with `not_found`. The owner, an agent with `read_account` for the tax type
today, or Payments staff may read; an agent with no mandate on the account
receives `404`, and an existing mandate without the required scope receives
`403` with `mandate_action_missing`.
`POST /api/v1/payment-orders` composes an order of kind `composed`, `plan`,
`advance`, `account` or `non_tax`. A `composed` order carries `lines` that each name an open liability
and an amount at the pack scale; the order total is their sum. A `plan` order
names a plan reference and amount, and an `advance` order names an account and
a period from `period_start` to `period_end`. An `account` order names an
`account_reference` and is issued once per taxpayer account the first time it
is asked for; it never expires and takes any amount. A `non_tax` order names a pack
`revenue_code`, a `payer_text` and an `amount`, with no taxpayer, account or
tax type; an unknown or missing revenue code answers `422 revenue_code_unknown`
at `/revenue_code`. The order gets its own payment
reference and a validity window from the pack's order policy; an order with
zero validity days stays valid until it is closed. The daily `order_expiry` job
moves a composed, plan or advance order past its validity day from `issued` or
`part_paid` to `expired`; a standing liability order and an account order never expire. An unknown or missing kind
answers `422 order_kind_unknown` at `/kind`. An unknown line liability answers
`422 liability_unknown` at `/lines/0/liability_reference`, and a line amount
that is malformed, non-positive or greater than the liability's open amount
answers `422 line_amount_invalid` at `/lines/0/amount`. A liability that is
not open answers `409 liability_not_open`, and a plan with no open instalment
answers `409 plan_not_payable`. A missing plan or account answers `422
required`, a bad amount answers `422 amount_invalid`, and a bad advance period
answers `422 invalid_date` or `422 period_invalid`. The route supports
`Idempotency-Key`; a replay with the same key returns the first order without
creating another.

To pay by bank, send `POST /api/v1/payment-orders/{order}/initiations` with no
body. Anyone with read access to the order may request the link. Payments
uses the order's reference, currency and positive outstanding amount and the
collection account of the first active `open_banking` channel in pack order.
The response includes a `link`, a `qr_payload` to encode as a QR code and the
`end_to_end_id` saved on the order. The local adapter encodes a test URI and
moves no money. Reuse the same `Idempotency-Key` to retrieve the same link.
An expired order returns `409 payment_reference_expired` at `/order`. A
closed order or one without a payable amount today returns `409 order_closed`
at `/state`. If no channel is active, expect `409 channel_not_in_effect` at
`/channel`.

An open banking callback can echo the `end_to_end_id` and supply an
`entry_reference` if the bank uses a different reference from
`provider_reference`. A statement can report the transfer ID as its entry
reference. The two sources confirm one payment when they share either
identifier on the same account. The first clearance sends the evidence.

`POST /api/v1/payment-orders/{order}/payment` pays an issued non-tax order with
a `channel`, `bank_account` and `value_date`. It sends cleared-payment evidence
whose target carries the `non_tax` purpose and the order's revenue code and
whose payer text is the order's payer text, so Accounting posts a
general-ledger receipt with the mapped revenue account and no taxpayer
account. The order moves to `paid` and records `payment_order_paid` history.
Only Payments staff may pay. An order that is not non-tax answers `409
not_allowed` at `/kind`, a closed order answers `409 order_closed` at `/state`,
an expired order answers `409 payment_reference_expired` at `/order`, and an
unknown revenue code answers `422 revenue_code_unknown` at `/revenue_code`.
Missing request fields and a malformed value date answer `422`. The route
supports `Idempotency-Key`.

`POST /api/v1/payment-orders/{order}/cancellation` lets the taxpayer owner
cancel an issued order with a `reason`. Only the taxpayer owner may cancel; a
caller without an applicant role receives `403` with `role_missing`, and an
order owned by another taxpayer receives `403` with `owner_only`. A missing or
blank reason answers `422 reason_required` at `/reason`, and an order that is
not `issued` answers `409 order_closed` at `/state`. The order moves to
`cancelled` and records `payment_order_cancelled` history. The route supports
`Idempotency-Key`.

`GET /api/v1/payment-references/{reference}` is an anonymous, rate-limited
lookup of one payment reference. The reference check digits are verified before
any order is read; a malformed or wrong-check-digit reference answers `422
payment_reference_invalid` at `/reference`. An unknown valid reference answers
`404`. An order whose validity ended answers `409 payment_reference_expired`,
and an order that is not `issued` answers `409 order_closed`. The reply carries
only `state`, `amount_rule`, `expected_amount` and the payer's masked
`payer_name`; it never returns the account, a period or an identifier. The
public lookup's per-client and overall rolling limits apply; on `429` wait
`Retry-After` seconds. Responses use `Cache-Control: no-store`.

## Payment channels

`GET /api/v1/payment-channels` lists the payment channels configured in the
active country pack in pack order with their effective and sunset days, any
settlement window and their state on the statutory day: `in_effect`,
`not_yet_in_effect` or `ended`.
A channel is in effect from its effective day until the day before its sunset
day, and ended from its sunset day. A channel with no sunset day stays in
effect through the pack edition.

## Recorded payments

Payments records one payment as `received` under a single arrival identity:
either a provider and its reference, or a bank account and its entry
reference. The same identity with the same content returns the first payment;
the same identity with different content answers `409 payment_reference_conflict`.
A payment records its channel, bank account, value day, amount, payer
reference and optional payment reference number for the order it settles. A
malformed or non-positive amount answers `422 amount_invalid` at `/amount`, a
malformed value day answers `422 invalid_date` at `/value_on`, and a value day
after today answers `422 value_day_in_future` at `/value_on`. Recording a
payment that is only `received` publishes no evidence to the outbox.

Clearing moves a payment to `cleared` once. It splits the amount across the
matched order's lines, sends one `payment_cleared` per part with the bank value
day, names the account for any overpayment, and sends one untargeted part when
no order matches or when the payment's channel was outside its dates on the
value day. Each part's evidence reference is the recorded payment
reference and its part number. Repeating a clearance sends nothing new and
returns the cleared payment. An intake may also record a payment as cleared in
one step. Each cleared part records the ledger outcome as it arrives:
`pending` before an answer, `allocated` with the account, journal, allocations
and unspent credit, `held` when the ledger holds it in suspense with no
account named, `cleared` when a suspense item is cleared to an account, or
`refused` with the ledger reason. Replayed outcomes change nothing.
`GET /api/v1/payments/{payment}` reads one payment and its parts; Payments staff roles may
read it, an unknown reference answers `404` with `not_found`, and other
authenticated callers receive `403` with `role_missing`.

`POST /api/v1/payments/{payment}/cancellation` cancels a payment that is still
`received`, moving it to `cancelled` and recording the supplied reason in its
history. Nothing is sent to the ledger or the outbox, because the ledger never
knew of the payment. Only a payments officer may cancel a payment, and a caller
without that role receives `403` with `role_missing`; a missing or blank reason
answers `422` with `reason_required` at `/reason`. A cleared payment cannot be
cancelled and answers `409` with `payment_already_cleared`, and a payment that
is already cancelled answers `409` with `invalid_state`. An unknown reference
answers `404` with `not_found`.

## Payment parity

Payments staff can call `GET /api/v1/payment-parity-checks/2026-12-15` to read
the latest checks by bank account for that value day. The response is an array.
A day without checks returns `404`. The nightly `ledger_parity` job subtracts
reversals from cleared parts and compares the net count and sum with Accounting.
The signed `difference` is the Payments sum less the ledger sum.

When totals differ, the job lists evidence found on just one side in
`payments_only` and `ledger_only`. It distinguishes a reversal from the
original receipt by `kind`. On Sundays in the pack time zone it also compares
references for matching totals. A check can therefore be `different` even
when the difference is zero. The job raises an alert for a new or changed
discrepancy and rechecks its references on subsequent runs. It leaves both
sources unchanged.

## Payment receipts

Once the ledger has answered every part of a payment, Payments issues one
signed receipt with its number, payment reference number, channel, value day,
amount and allocation by liability. A payment held in suspense gets a receipt
that says it is unallocated and names no taxpayer account. The receipt row
never changes. `GET /api/v1/payment-receipts/{receipt}` accepts a payment
reference or the issued receipt number and returns the receipt, or its PDF
document with `Accept: application/pdf`. A payment whose parts are still
pending answers `409` with `receipt_not_ready`, an unknown reference answers
`404`, and Payments staff roles may read it.

A payments officer issues a copy with
`POST /api/v1/payment-receipts/{receipt}/copies` and a body carrying a reason
code from `payments.receiptCopyReasons`, for example `taxpayer_request`. Each
copy is marked `copy: true` and gets the next `copy_number` for its receipt.
Reading the receipt lists its copies with each reason, issuing actor and time;
the original receipt row never changes. A missing or blank reason answers `422`
with `reason_required` at `/reason`, an unconfigured reason answers `422` with
`reason_code_unknown` at `/reason`, and a caller without the `payments_officer`
role receives `403` with `role_missing`.

`GET /api/v1/payment-receipts/{receipt}/verification` is an anonymous,
rate-limited check of a receipt number or payment reference. It confirms the
receipt number, the amount, the value day and that the document digest matches,
and answers the payment's current state. A payment later reversed by a verified
problem verifies as genuine and `reversed` with the day of the reversal. An
altered stored receipt or invalid proof answers `valid` false with no receipt
facts. Unknown references answer `404` and the public lookup's limits apply.

When the payment came from a mobile money callback, the receipt notice also
goes by SMS to the paying number from that callback. The short message carries
the receipt number, amount, reference number and verification link. The
payment row keeps the number sealed and never exposes it in clear. The local
notice simulation delivers the SMS; a real provider is outside this scope.

## Unmatched bank lines

An unmatched bank credit still becomes a cleared payment with no target, so
Accounting holds the money in suspense. The credit's line records its reason,
such as `payment_reference_missing` when no reference appears,
`payment_reference_invalid` when a reference-like text fails its check,
`payment_reference_expired` when the order has expired, `amount_not_allowed`
when the order's amount rule refuses it, or `channel_not_in_effect` when the
channel was not active on the bank value day.

`GET /api/v1/unmatched-bank-lines` returns up to 100 unresolved lines oldest
value day first to officers with `read_account` or `manage_payments` and an
assigned office. The queue informs ledger and payments officers, but allocation
uses the ledger's suspense clearance request, which needs a maker and a second
approving officer. Lines with a known suggested order or taxpayer in another
office are absent for an officer outside that office. Each line carries its
payment and suspense references and an ordered `suggestions` list: orders whose
reference is equal or one character away from the remittance text first, then
taxpayers whose TIN or reference appears in the text, then open orders of the
same amount. A line leaves the queue once the ledger answers the payment with
an account.

A debit statement line carrying a return reason and the reference of an
earlier entry is handled by the matching job. When the earlier entry belongs
to a cleared payment, the payment moves to `return_reported` and Payments
records one `payment_problem_reported` for each cleared part, with class
`dishonoured` and the taxpayer as source party. Processing the same return line
again creates no second report. A returned entry that names no known payment
stays on the statement as an unmatched return for an officer to review and
creates no report.

An officer whose role grants `manage_payments` may also report a problem by
hand with `POST /api/v1/payments/{payment}/problem-reports` and a body naming a
`class` and `source_party`, using the same choices the ledger accepts for a
problem payment. The payment moves to `return_reported` and one report is
recorded per cleared part. A payment in any other state answers `409` with
`payment_not_cleared` at `/state`, an unknown class answers `422` with
`class_unknown` at `/class`, an absent or invalid source party answers `422`
with `source_party_required` at `/source_party`, an unknown reference answers
`404` with `not_found`, and a caller without a role granting `manage_payments`
receives `403` with `role_missing`. The ledger opens one problem payment in
state `reported` for each report. A ledger officer in a different role verifies
or closes it; the pack refuses to load when one role holds both
`manage_payments` and a ledger request permission.

When the ledger publishes `payment_reversed` for a cleared part, that part's
report becomes `reversed`. The payment moves to `reversed` only after every
cleared part has been reversed; its payment order reopens to `issued` and one
`payment_return_notified` is published and renders one owner notice from the
pack's return family when an owner is known. When the ledger instead publishes
`payment_problem_closed` with outcome `no_reversal` and no part was reversed,
the payment returns to `cleared` and its order is unchanged. A closure after a
reversal leaves the payment `reversed`.

## Cashier sessions

The till and cashier session routes are mounted only when the country pack sets
`payments.cashOffice.enabled` to true. When the pack leaves it disabled, each of
them answers `404` and does not appear in the served route contract.

A till supervisor creates a till with `POST /api/v1/tills` and prepares a
cashier session with an opening float with
`POST /api/v1/tills/{till}/sessions`. The session starts `prepared` and the
prepared answer carries the float. A till that already has an open session
answers `409` with `till_already_open` at `/till`, and a malformed or negative
float answers `422` with `invalid_amount` at `/float`.

The cashier opens the prepared session with
`POST /api/v1/till-sessions/{session}/opening`, moving it to `open`. A till has
one open session and a cashier has one. Opening against a till that already has
an open session answers `409` with `till_already_open` at `/till`, and a
cashier who already has an open session answers `409` with
`cashier_has_open_till` at `/cashier`. A till supervisor cannot operate the
session they supervised; doing so answers `403` with `supervisor_is_cashier` at
`/supervisor`. Any other state change outside the listed moves answers `409`
with `invalid_state` at `/state`. Cashier answers never include the float.

The cashier suspends an open session with
`POST /api/v1/till-sessions/{session}/suspension` and resumes it with
`POST /api/v1/till-sessions/{session}/resumption`. A suspension cause is
`manual` (the default) or `logout` for a suspension on logout. A till
supervisor may force-suspend an open session with cause `forced`; an unknown
cause answers `422` with `invalid_cause` at `/cause`.
`GET /api/v1/till-sessions/{session}` reads one session: the session's cashier
reads it without the float, and a till supervisor reads it with the float and
the session's expected cash.

## Counter payments

Counter payment recording is optional. It is mounted only when the active
country pack sets `payments.cashOffice.enabled` to true. When the pack leaves
it disabled, the route answers `404` and does not appear in the served route
contract.

A cashier records a payment at their open till session with
`POST /api/v1/counter-payments`, sending the session reference, a mode of
`cash`, `cheque` or `card`, a positive amount at the pack scale and a payment
reference number. The recorded payment starts `received` and publishes no
cleared evidence. A cash payment raises the session's expected cash; card and
cheque payments do not.

The route honours `Idempotency-Key`: the same key with the same content replays
the first answer and records no second payment.

A session that is not open answers `409` with `till_not_open` at `/session`, a
mode at or past its sunset day answers `409` with `mode_sunset` at `/mode`, and
a personal cheque from a drawer who has reached the pack's cheque dishonour
limit inside its window answers `409` with `cheque_blocked` at `/mode`; a bank
cheque is still accepted. An unknown mode answers
`422` with `mode_unknown` at `/mode`, a non-positive or malformed amount
answers `422` with `invalid_amount` at `/amount`, and a missing or malformed
reference answers `422` with `payment_reference_invalid` at `/reference`. A
missing session reference answers `422` with `required` at `/session`, an
unknown session answers `404`, and a cashier cannot operate another cashier's
session.

A cheque payment may also send `drawer`, `drawer_bank`, `cheque_number`, `kind`
and `maturity_day`. When any are sent, the cheque joins the counter payment's
deposit slip and starts `deposited`. A malformed or blank cheque number answers
`422` with `cheque_number_invalid` at `/cheque_number`, a duplicate drawer bank
and cheque number answers `409` with `payment_reference_conflict` at
`/cheque_number`, missing cheque fields answer `422` with `required` at their
pointer, and a malformed maturity day answers `422` with `invalid_date` at
`/maturity_day`.

## Blind close and reconciliation

The session's cashier closes an open or suspended session with
`POST /api/v1/till-sessions/{session}/close`, entering the counted cash and
cheques without seeing the expected amount. The answer moves the session to
`closed_blind` and never includes the float, the expected cash or the
variance. The variance is the counted cash less the expected cash; a negative
variance records a shortage against the cashier. A missing counted cash answers
`422` with `count_required` at `/counted_cash`, a malformed or negative count
answers `422` with `invalid_amount`, a supervisor of the session answers `403`
with `supervisor_is_cashier`, and any other state answers `409` with
`invalid_state` at `/state`.

A till supervisor who is not the session's cashier reconciles a `closed_blind`
session with `POST /api/v1/till-sessions/{session}/reconciliation`, moving it to
`reconciled`. Reconciliation clears the session's cash and card payments and
sends their cleared evidence. A shortage is settled by a non-tax payment using
the pack's recovery code and stores the officer adjustment journal voucher
number supplied in `voucher_number`; a surplus is recorded as a non-tax receipt
using the pack's surplus code. A supervisor who is the cashier answers `403`
with `supervisor_is_cashier`, a caller without the `till_supervisor` role
receives `403` with `role_missing`, and any state other than `closed_blind`
answers `409` with `invalid_state` at `/state`. The reconciled answer includes
the float, the expected cash and the variance.

## Cheques

`GET /api/v1/cheques` lists every registered cheque in stable order.
`GET /api/v1/cheques/{cheque}` reads one cheque and an unknown reference answers
`404`. Payments staff roles may read the register; other authenticated callers
receive `403` with `role_missing`.

A cheque moves from `deposited` to `cleared` only when the bank line matching
job finds the bank line presenting it. Until then the cheque's payment stays
`received` and the ledger holds no receipt for it. Clearing the cheque clears
its payment and sends the cleared-payment evidence with the bank line's value
day.

`POST /api/v1/cheques/{cheque}/dishonour` records a bank return with a
`reason` from the pack's cash office dishonour reasons. The cheque moves from
`deposited` or `cleared` to `dishonoured`, stores the reason, records a
dishonour history action and publishes `cheque_dishonoured`. A cleared cheque
is also reported to the ledger as a dishonoured payment so the receipt is
reversed and the pack penalty added; a deposited cheque sends no ledger
report and no reversal is needed. An unknown or blank reason answers `422`
with `dishonour_reason_unknown` at `/reason`, a cheque that cannot move to
`dishonoured` answers `409` with `invalid_state` at `/state`, an unknown
cheque answers `404`, and a caller without a role granting `manage_payments`
receives `403` with `role_missing`.

## Deposit slips and office day close

These routes are optional and mounted only when the active country pack sets
`payments.cashOffice.enabled` to true. When the pack leaves it disabled, each
route answers `404`.

A till supervisor groups reconciled counter takings by day, office and mode
with `POST /api/v1/deposit-slips`. The body carries `day` and `mode`, and an
optional `office` that defaults to the caller's office. A blank or malformed
day answers `422` at `/day`, an unknown mode answers `422` with `mode_unknown`
at `/mode`, and an office outside the caller's scope answers `403` with
`office_scope`. A day, office and mode with no reconciled takings answers `409`
with `invalid_state` at `/day`, and an existing active slip for the same
grouping answers the same conflict. The slip carries a number, the grouped
amount, the payment references and state `prepared`.

A second till supervisor approves or rejects a prepared slip with
`POST /api/v1/deposit-slips/{slip}/decision`. The preparer receives `403` with
`preparer_is_approver`, an unknown decision answers `422` with `invalid` at
`/decision`, and a slip that is not prepared answers `409` with `invalid_state`
at `/state`.

A till supervisor captures the bank's deposit receipt against an approved slip
with `POST /api/v1/deposit-slips/{slip}/bank-receipt`, sending `bank_receipt`.
A blank receipt answers `422` with `required` at `/bank_receipt` and a slip that
is not approved answers `409` with `invalid_state` at `/state`. The slip moves
to `receipted`.

A till supervisor closes an office day with
`POST /api/v1/cash-offices/{office}/days/{day}/close`. A session for the day
that is not reconciled answers `409` with `till_not_reconciled`, and an active
slip for the day without a bank receipt answers `409` with
`deposit_receipt_missing`. A day that is already closed answers `409` with
`invalid_state` at `/day`. A closed day reports its session and slip counts.

## Payment sender families

Use `GET /api/v1/payment-sender-families` to list the four message families
(`clearing`, `refund`, `plan`, `tourist_refund`) with their state `simulated`
or `real`. Each family also carries `work_in_flight`, the ledger work the
published query reports for that family. The simulated Payments intake locks
the family row while it appends a message. A message of a `real` family
answers `403` with `family_switched` and nothing is appended.

`POST /api/v1/payment-sender-families/{family}/takeover` switches a family
from `simulated` to `real`. Clearing takeover answers `409` with `work_in_flight`
if Accounting has yet to acknowledge a simulated payment problem report,
including a queued report or a pending retry. After acknowledgement, open
payment problems still block clearing takeover with `work_in_flight` and
the ledger references.
An already real family returns `409` with `family_already_real`. Taking
over the `clearing` family also requires one finished `liability_backfill` run;
until then it answers `409` with `backfill_incomplete`. Active plan markers do
not refuse the `plan` family, and open refund work does not refuse the `refund`
family; adopting each reference carries it into Payments.

`POST /api/v1/payment-sender-families/{family}/adoptions` creates the
Payments record around an existing reference. It is a real route, so a family
that is still `simulated` answers `409` with `family_not_switched`. Adoption
does not create a new reference; repeating the same reference returns the
existing record. Adopting a `plan` reference imports the plan and its whole
instalment list from the ledger's plan facts: an active plan becomes active
with its booked liability references and a settled plan becomes completed.
Adopting a `refund` reference imports it as a claim: an active reservation
becomes a `reserved` claim, and a raised payable becomes an `awaiting_funding`
claim with its set-offs, net residual and voucher number. Refund adoption
requires a verified payout account for the taxpayer and refuses when another
claim is already open.

## Provider callbacks

A configured payment provider posts signed callbacks to
`POST /api/v1/payment-providers/{provider}/callbacks` without a principal.
The provider must name a provider in the active pack's `payments.channels`;
an unknown provider answers `404`. Deployment settings map provider codes to
signing secrets in the JSON object `CIVICLEVY_PAYMENT_PROVIDER_CALLBACK_KEYS`.

`X-Callback-Timestamp` carries Unix seconds and `X-Callback-Signature`
carries the lowercase hex HMAC-SHA256 of the timestamp, a dot and the raw
request body using the provider's secret. A missing, malformed or mismatching
signature answers `403` with `signature_invalid` and stores nothing. A
timestamp outside `payments.callbackWindowMinutes` of the service clock
answers `403` with `callback_replayed`.

The JSON body carries `provider_reference` and a positive `amount` at the pack
scale; any further provider fields are accepted. A valid callback is stored
whole as one `provider_event` for its provider and `provider_reference`. The
first delivery records it and answers `200` with the receipt. Repeating the
same provider reference with identical content returns the first receipt; the
same reference with different content, including another amount, answers `409`
with `payment_reference_conflict`.

The first delivery also records a payment with the local receipt day as its
value date. The optional `channel` selects a configured channel for this
provider. If omitted, the first channel in effect on the value day applies, or
the provider's first configured channel when none is in effect. A channel that
is not yet in effect or past its sunset is still recorded and its cleared
evidence carries no target, so the ledger holds the money in suspense. If no
configured channel matches the provider and supplied code, the route returns
`409` with `channel_not_allowed` and stores nothing.
The payment uses the channel's bank account and the supplied `payer_reference`,
which defaults to `provider_reference`. For a mobile money channel that
reference is the paying number: the payment keeps the number sealed and stores
only its masked ending beside the payment.

When `callbackClears` is true, the payment clears immediately and its evidence
carries `provider_reference` as the bank entry reference. Otherwise it stays
`received` until cleared. Only a verified `payment_reference` can identify an
order. If the reference is missing, invalid or unknown, Accounting holds the
cleared amount in suspense. A payment on a channel outside its dates is sent on
without a target even when a verified reference names an order.

## Accounting report snapshots

Use `GET /api/v1/accounting-reports/arrears` to read the latest complete
arrears age report snapshot. The daily job builds it from account snapshots
at a frozen cutoff, with stock and flow by tax type and age band, split into
`collectable`, `disputed`, `held` and `written_off`.

Use `GET /api/v1/accounting-reports/refund` for refund payables at the same
cutoff. Each `open` stock row identifies one payable. Its `amount` includes
the cumulative `refund.delay_interest` credited to it. Compare `total` with
the refund payable balance in the trial balance at that cutoff.

The job counts local calendar days from approval to settlement or cutoff.
It groups each payable using `accounting.reports.refundAgeBands` and sets
`refund.beyond_limit` when `refund.age_days` exceeds `age_limit_days` from
`accounting.refunds.ageLimitDays`. With the illustrative 30-day limit, day
30 is within the limit and day 35 falls in `over-30`. Age alone never
triggers an interest credit.

Refund `flow_month` is the month of the last ended local day, so a run on
the first of a month includes the previous day's settlements. For each
refund with movements that month, `raised` includes new principal and
interest credits and `cleared` shows payments. A settled refund appears
in flow as `settled` and leaves stock.

For either kind, the reply is the last complete snapshot with its cutoff, or
`409` with `report_not_ready` when none exists. An unknown kind answers
`422` with `report_kind_unknown` at `/kind`. Only officers with
`read_account` permission may read a report.

### Handoff import

`civiclevy accounting-import` with `DATABASE_URL` set to the migrated
deployment database prints the job run as JSON. Repeat
the command to resume after a stop or catch up with new acknowledgements.

Before switching to real Accounting, read `GET /api/v1/accounting-import`
as Accounting staff. Other authenticated callers receive `403` with
`role_missing`. Check the report after each pass.

- Wait for `finished`. While replay is running, `handoff_reference` and
  `journal_reference` mark the last commit. The cumulative counters
  `handoffs_imported` and `entries_imported` include earlier passes.
- Compare the `simulated_` and `real_` counts for handoffs, entries and
  acknowledgements. These six counts are zero until the closing check.
  They describe the same cutoff even if the simulation has since moved on.
  A real acknowledgement counts an applied instruction with the original
  digest and journal reference. Replay publishes no replies.
- On `import_mismatch`, stop the cutover and investigate
  `mismatch_business_reference`. Equal counts alone cannot prove matching
  amounts or journal references. The check also verifies that the next
  journal reference will exceed every imported reference. Real delivery
  stays closed and the import makes no repairs.

Accounting defaults to `real` and rejects `CIVICLEVY_ACCOUNTING_MODE=simulated`.
Finish importing existing simulated handoffs before applying migration 00081.
It checks for missing ledger entries and makes the simulation's journal and
acknowledgements read-only for the runtime role. This leaves the registry's
balance source unchanged.

Startup runs a final import pass.
If another worker already owns the import, it keeps the job. Until the
closing check commits `finished`, handoffs stay `requested` in Filing.
The dispatcher records failed attempts and keeps retrying with its usual
backoff while the import is pending, running or stopped. Use the import
command above to resume a stopped job. After the switch, a supervisor
can retry a handoff the simulation refused.

The public `/readyz` probe reports `accounting_mode`,
`accounting_import_state` and `accounting_handoffs_imported` as strings.
The count is cumulative across passes and starts at `"0"`. The probe can
report a ready service while handoff delivery waits for the import.

### Chain verification

An officer with `read_account` in the account's registration office can call
`GET /api/v1/account-chains/ACC-1/verification`. This audited read checks
the links in revision order. An intact three-link chain returns
`{"intact":true,"links_checked":3}`. An empty chain has zero links.
A mismatch also returns HTTP 200. For example, a change to the second
journal's lines produces the following result.

```json
{"intact":false,"links_checked":2,"first_broken_link":2,"journal_reference":"JRN-000002"}
```

A missing link has no journal reference and does not count as a checked link.
An unknown account or an account outside the officer's office returns `404`.

The daily `chain_verification` job checks new and changed account revisions,
including the general chain, and checks every chain on the first run of
each local month. It also recomputes each closed month's seal from the
journals and checks the link to the preceding seal. A resumed run uses its
original revisions. Find the results through `/api/v1/reconciliation-runs/{run}`.
An open difference names the chain and first broken revision in
`account_chain` (for example `ACC-1/2` or `general/3`) or the month in
`period_seal`. The expected value is `intact` and the observed value is
`broken`. Verification never repairs the ledger.

### Reconciliation runs

`GET /api/v1/reconciliation-runs/9` returns a reconciliation run and the
differences it recorded. The same accounting roles that read job progress may
read it; other authenticated callers receive `403` with `role_missing`, and an
unknown ID or a run of another kind returns `404`.

The `four_stream_reconciliation` job checks each completed Monday to Sunday
week in the pack's timezone. Its `as_of` is the Sunday. Find its run ID with
`GET /api/v1/accounting-jobs?kind=four_stream_reconciliation`. A repeat for
the same week reuses that run. The job only records differences. An officer
can post a correcting journal separately.

Each difference has an empty `side` and two signed decimal amounts at the
pack scale. A missing total counts as zero. An empty `differences` array on
a finished run means all four comparisons agreed.

| Stream | Subject | Expected | Found |
| --- | --- | --- | --- |
| `assessments` | Tax type | Positive assessments posted this week | Tax receivable debits on assessment entries |
| `receipts_refunds` | Tax type | Credited receipts less reversals and net refunds raised this week | Net taxpayer credit on those movements |
| `cash` | Bank account | Net cash lines tagged for the account | Net debits on its chart account |
| `bank_statement` | Bank account | Net cash on the books | Signed booked statement lines |

Cash uses effective dates and bank lines use value dates. Cash on hand has
no bank statement comparison. A booked batch counts once, even if its
details arrived first in a notification. Approval of a bank reconciliation
does not suppress a difference.

The `projection_reconciliation` job rebuilds `liability_balance` and
`credit_balance` from posted lines without changing either projection. Each
daily run checks accounts changed since its last finished run; a Sunday run
checks every account, and a first run checks every account. A differing
projection row is recorded once per differing side. `stream` names
`liability_balance` or `credit_balance`. `subject` names the liability and
component as `LIAB-8/TAXLB` or the credit as `CR-4`. `side` is `debit` or
`credit`; for a credit balance, `credit` compares `granted_minor` and `debit`
compares `spent_minor`. `expected` is rebuilt from lines and `found` is stored;
both are decimal strings at the pack scale. A new difference is `open`.

An open difference makes the affected account's balance answer `503` with
`balance_incomplete`, and blocks that period's close until it is explained or
repaired. Repairing a projection is a reviewed migration, not a job action.


## Credit sweep

Use `POST /api/v1/credit-sweeps` to start a `credit_sweep` job for one
taxpayer (name `taxpayer_reference`) or for every taxpayer (omit it). The
answer is `202` with the claimed run and a `Location` link to
`GET /api/v1/credit-sweeps/{run}`. Each account is one checkpointed item:
its unspent, unreserved credit is applied to open liabilities in the pack's
allocation order. When the pack allows `sweep.crossTax`, leftover credit on
one account of a taxpayer clears debt on another through a `reallocation`
journal. Credits that a sweep or reallocation journal created are marked as
generated and left out of later sweeps.

Set `preview` to `true` to run the job without posting: the finished run
lists the allocations it would make and counts the generated credits it left
out. A taxpayer who holds an open journal lock is skipped and counted in
`journal_lock_skipped`; a later sweep run picks that taxpayer up once the
request completes. A second start while a run of the kind is `claimed` or
`running` returns `409` with `job_running`. Starting again after a sweep has
finished posts nothing when no account still holds both sweepable credit and
open debt.

## Charges

Use `GET /api/v1/charge-runs/{run}` to read a `charges` job run: its day,
frozen cutoff, pack version, state and committed progress. The nightly run
pages liabilities with unpaid tax past their due date by a stable ID and
brings each liability's interest and late-payment penalty up to the run day,
committing each liability with its checkpoint. An unfinished run resumes from
its checkpoint at the original cutoff. Running the same day again posts
nothing.

## Import a historical batch

Add `?source=legacy` to the preview URL to stage the rows for import. Use a
unique, non-sensitive source key per file. Both formats accept optional
`row_key`, `birth_date`, `company_number` and `address`. Row keys default to
the reported row number. Reusing the source with changed data returns 409.

An open cluster links similar names corroborated by a shared date of birth,
company number or address. A different maker or checker in the same office
must resolve each cluster before import. POST to `/api/v1/migrations/resolve`
with `source`, `cluster` and a `decision` of `distinct` with a nonblank `reason`,
`exclude` with the row numbers to skip in `rows`, or `keep_one` with a single
row number in `rows`. Exact duplicate keys remain errors.

POST `{"source":"legacy"}` to `/api/v1/migrations/import` to process pending
rows. An optional positive `limit` bounds this run. Repeat to resume, or add
`"failed_only":true` to retry just failures. Inspect each returned status.
Missing evidence goes to quarantine. Conflicts leave live profiles unchanged.

The CLI sends the same requests to the local demo server and reads stdin.
Use `-url` to change the server. Omit `-csv` for JSON input.

```sh
go run ./cmd/civiclevy-migrate -principal maker-a -source legacy -csv preview < legacy.csv > preview.json
echo '{"source":"legacy","cluster":1,"decision":"distinct","reason":"Verified separately"}' | go run ./cmd/civiclevy-migrate -principal checker-a resolve
echo '{"source":"legacy"}' | go run ./cmd/civiclevy-migrate -principal maker-a import
jq '.manifest' preview.json | go run ./cmd/civiclevy-migrate -principal checker-a reconcile
```

Keep the staged preview securely. Its `manifest` contains the source name,
fingerprint, count and row keys. POST that object to
`/api/v1/migrations/reconcile` from the batch office. The audited report
counts each staged outcome at one cutoff. Check `complete` before cutover.
HTTP 200 can include discrepancies such as missing keys, pending or failed
rows, duplicate targets, wrong TIN assignments, broken quarantine links or
unverified skips. Retry eligible failures and reconcile again with the same
manifest. For an export without identifiers, add `"aggregate_only":true`
to the manifest. The report retains counts and omits discrepancy details.

## Screen, quarantine and release

POST a batch, in the same JSON or CSV format as preview, to
`/api/v1/migrations/screen`. Rows with complete evidence and no duplicate
join the active register. Each other row becomes a dormant, unverified
quarantine record with a partial correction draft. `active_count` excludes
quarantined records. Correct the draft at `/api/v1/parties/drafts/{reference}`,
then POST `{"reference":"..."}` to `/api/v1/migrations/release`. Release
repeats the identity and duplicate checks. A blocked release returns HTTP 200
with `released` false and the blocking `issues`, and the record stays dormant.
Releasing the same record twice returns 409.

POST `batch`, `threshold` and `rows` to `/api/v1/migrations/screen-operators`
to find unregistered operators in a vendor or importer file. Each row adds
`source` and `worth`. Registered operators are matched. Invalid identities go
to one quarantine record per batch row. Unmatched rows at or above the
threshold become one lead per identity, ranked by materiality. Replaying a
file records no second lead or quarantine record.

```sh
go run ./cmd/civiclevy-migrate -principal maker-a -csv screen < legacy.csv > screen.json
echo '{"reference":"quarantine-example-1"}' | go run ./cmd/civiclevy-migrate -principal maker-a release
go run ./cmd/civiclevy-migrate -principal maker-a screen-operators < vendor-file.json
```

## Walkthrough

This walkthrough is self-contained: it uses only the endpoints in the table
above, the synthetic headless tokens from the table above, and synthetic values
printed here. Values returned by earlier steps are referenced as
`{step1_reference}` (the draft `reference` returned in step 1),
`{step3_reference}` (the draft `reference` returned in step 3) and
`{step5_candidate}` (the first `candidate_reference` in `candidates` returned in
step 5). Start the service with `CIVICLEVY_SYNTHETIC_PRINCIPALS=enabled` as
shown earlier.

Step 1 registers a first, unrelated-looking full application for Ada Lovelace
(card `000000001`) so that a later application with the same official name is
screened as a possible match. `POST /api/v1/parties/drafts` returns `201` with a
draft whose `reference` is used as `{step1_reference}`:

```http
POST /api/v1/parties/drafts
X-Synthetic-Principal: applicant-1
Content-Type: application/json
Idempotency-Key: walkthrough-draft-first

{
  "kind": "individual",
  "purpose": "full",
  "profile": {
    "given_names": "Ada",
    "family_name": "Lovelace",
    "birth_date": "1990-01-01",
    "residence_status": "resident",
    "residence_country": "HOME",
    "identity": {
      "document_kind": "card",
      "issuing_country": "HOME",
      "document_number": "000000001"
    },
    "evidence": { "reference": "PROOF12345" },
    "addresses": [
      {
        "use": "physical",
        "first_line": "1 Main St",
        "locality": "Town",
        "region": "NORTH",
        "postal_code": "12345",
        "country": "HOME"
      }
    ],
    "contact": { "email": "ada@example.com", "phone": "+12345678" },
    "economic_activity": true,
    "primary_sector": "6201",
    "annual_turnover": "100000.00",
    "employee_count": 3,
    "import_intent": false,
    "export_intent": true,
    "expected_refund": "0.00",
    "bank_reference": "BANKREF12345"
  }
}
```

Step 2 submits that first draft. `POST /api/v1/registrations/{step1_reference}/submit`
returns `200` with `state: "submitted"` (the pack's verification data matches the
synthetic civil and bank values):

```http
POST /api/v1/registrations/{step1_reference}/submit
X-Synthetic-Principal: applicant-1
Content-Type: application/json
Idempotency-Key: walkthrough-submit-first

{
  "revision": 1
}
```

Step 3 uses a second applicant to register an application with the same official name but a
different identity document (passport `AB123456` issued by `AWAY`, expiry
date-only `2031-12-31`). The response is `201`; its `reference` is
`{step3_reference}`:

```http
POST /api/v1/parties/drafts
X-Synthetic-Principal: applicant-2
Content-Type: application/json
Idempotency-Key: walkthrough-draft-second

{
  "kind": "individual",
  "purpose": "full",
  "profile": {
    "given_names": "Ada",
    "family_name": "Lovelace",
    "birth_date": "1990-01-01",
    "residence_status": "resident",
    "residence_country": "HOME",
    "identity": {
      "document_kind": "passport",
      "issuing_country": "AWAY",
      "document_number": "AB123456",
      "document_expiry": "2031-12-31"
    },
    "evidence": { "reference": "PROOF12345" },
    "addresses": [
      {
        "use": "physical",
        "first_line": "1 Main St",
        "locality": "Town",
        "region": "NORTH",
        "postal_code": "12345",
        "country": "HOME"
      }
    ],
    "contact": { "email": "ada@example.com", "phone": "+12345678" },
    "economic_activity": true,
    "primary_sector": "6201",
    "annual_turnover": "100000.00",
    "employee_count": 3,
    "import_intent": false,
    "export_intent": true,
    "expected_refund": "0.00",
    "bank_reference": "BANKREF12345"
  }
}
```

Step 4 submits the second draft. `POST /api/v1/registrations/{step3_reference}/submit`
returns `200` with `state: "held"` and `holds: ["possible_match"]` because the
name matches the first application's identity while the document differs:

```http
POST /api/v1/registrations/{step3_reference}/submit
X-Synthetic-Principal: applicant-2
Content-Type: application/json
Idempotency-Key: walkthrough-submit-second

{
  "revision": 1
}
```

Step 5 lets an independent checker in office A inspect the held application and
obtain the candidate reference. `GET /api/v1/registrations/{step3_reference}`
returns `200` with `candidates[0].candidate_reference` as
`{step5_candidate}` (applicants do not see `candidates`; the checker token is
required):

```http
GET /api/v1/registrations/{step3_reference}
X-Synthetic-Principal: checker-a
```

Step 6 resolves the possible match as `distinct` with the expected revision 1.
`POST /api/v1/registrations/{step3_reference}/candidates/{step5_candidate}/resolve`
returns `200` with `state: "submitted"` and `holds: []`:

```http
POST /api/v1/registrations/{step3_reference}/candidates/{step5_candidate}/resolve
X-Synthetic-Principal: checker-a
Content-Type: application/json
Idempotency-Key: walkthrough-resolve

{
  "revision": 1,
  "resolution": "distinct",
  "reason": "Different identity document and holder"
}
```

Step 7 approves the submitted application. An independent checker in the
application's serving office posts the expected revision;
`POST /api/v1/registrations/{step3_reference}/approve` returns `200` with
`state: "completed"`, a party reference, a `taxpayer` summary carrying the
permanent TIN, history and decisions. The applicant and authorised staff can
then read it at `GET /api/v1/registrations/{step3_reference}`, and the owner
can read the bound profile at `GET /api/v1/profile`:

```http
POST /api/v1/registrations/{step3_reference}/approve
X-Synthetic-Principal: checker-a
Content-Type: application/json
Idempotency-Key: walkthrough-approve

{
  "revision": 1
}
```


## Filing a return

Start with an active registration and an open period. Use the applicant
owner or an agent with both `read_obligations` and `file_return` for the
client's tax type. All paths in this example are relative to `/api/v1`.

| Step | Request | What to keep or check |
| --- | --- | --- |
| Find the duty | `GET /taxpayers/{tin}/obligations?state=open` | Pick an [obligation](#obligations) by registration, return type and period. Keep its `reference`, not the registration reference. |
| Select the form | `GET /return-definitions/{return_type}?date={period_start}` | Use the period start, not today's date, to get the right fields and schedules. |
| Start | `POST /obligations/{obligation}/returns` | Use the returned `reference` as `{return}` from now on. Keep the draft `revision`. |
| Save | `PUT /returns/{return}/draft` | Send `revision`, `fields` and any `schedules`. On `stale_revision`, read `GET /returns/{return}` and reconcile edits before saving. |
| Check | `POST /returns/{return}/validation` with `{}` | Reads the saved draft without filing. Inspect `issues`, `warnings` and `computed` even on `200`. Fix blocking issues, save and check again. |
| Submit | `POST /returns/{return}/submission` | Set `Idempotency-Key`. Send `{"acknowledged_warnings":[]}` if none, otherwise list the warning codes the filer accepts. Retry a lost response with the same key and body. |
| Follow up | `GET /returns/{return}/versions/{n}` | Use the submitted version number. Read its `/receipt` for proof of filing and `/assessment` for the calculation once available. |

A receipt proves acceptance, not payment or even posting. A version in
`handed_over` still awaits Accounting. Do not submit another original while
waiting for `posted`. See the [handoff sequence](../docs/filing.md#what-a-receipt-proves).

For a permitted nil filing, use the [one-call route](#return-drafts) instead
of opening a draft. For multiple clients see [bulk submission](#bulk-return-submission);
for a stamped document see [counter intake](#paper-counter-receipts).

## Derivation comparisons

`GET /api/v1/filing-derivation-comparisons` lists where Filing's derivation
from registration facts and the registry's version 1 instructions agree or
differ. Officers with an assigned active office (maker, checker, supervisor,
commissioner or auditor) may read the list; other roles receive `403`.
Optional `result=agree|differ` and `kind=start|pause|resume|truncate|restore|year_end|stub`
filters narrow the list, and an invalid value answers `422` with a
`not_a_choice` issue. Each record carries the instruction kind, its stable
reference, both period lists, the result and the instant recorded. Comparisons
are append-only, and every instruction kind currently takes its facts as
authoritative; a production configuration with real Filing selected refuses to
start while any kind remains on `instruction`.

## Return definitions

`GET /api/v1/return-definitions` lists every return form version loaded from
the active country pack. Each definition carries its version, edition,
effective dates, typed fields with required flags, any declared schedules, the
tax due field, the nil template, allowed channels, mandatory attachment
checklist codes, dated rate tables and dated progressive bracket tables. A form
version covers an
inclusive `effective_from` and an exclusive `effective_until`; versions of one
form meet without gaps or overlaps. A schedule declares its code, typed columns,
the required column that keys its rows, its row limit and whether it is
required.

`GET /api/v1/return-definitions/{return_type}?date=YYYY-MM-DD` returns the
version in force on that statutory local day. Omit `date` to use the service
clock's pack local day. An invalid date or a day with no form in force answers
`422` with a `definition_not_found` issue at `/date`.

## Bulk return submission

`POST /api/v1/return-submission-batches` lets an applicant agent submit a batch
of client return payloads (`tin`, `return_type`, `period_start`, `fields` and
optional `acknowledged_warnings`). The `Idempotency-Key` header is required; a
missing key answers `400` `idempotency_key_required`, and repeating the same
key and body returns the original batch reference and status link. An empty
`items` list answers `422` `batch_empty` at `/items`; more items than the
pack's `filing.bulk.maxItems` answers `422` `batch_too_large` at `/items` and
stores nothing. Acceptance answers `202` with the batch `reference`, `state`,
counts and `status_link` (also the `Location` header).

The claimed `filing_submission_batch` job processes each item in position order
through the same submission path as a single return, with channel `bulk` and
its own derived idempotency key. One item's refusal never fails another; the
mandate action, tax type and day are checked when the item is processed, and an
existing mandate missing the action or tax type refuses that item with
`mandate_scope_missing`. `GET /api/v1/return-submission-batches/{batch}` returns
the same batch view to its submitter; another applicant or an unknown batch
answers `404`.

`GET /api/v1/return-submission-batches/{batch}/items` lists the batch's items
in position order with `position`, `tin`, `return_type`, `period_start` and
`outcome`. An accepted item carries `resulting_return`, `resulting_version` and
`resulting_receipt`; a refused item carries its `reason` and the same `issues`
a single submission would give. Another applicant or an unknown batch answers
`404`. Send `complete=true` to require every item to have an outcome: while any
item is pending the reply is `409` `batch_not_complete` at `/items`, and an
invalid value answers `422` `wrong_type` at `/complete`.

## Obligations

`GET /api/v1/taxpayers/{tin}/obligations` lists everything due for a taxpayer
across registrations. `GET /api/v1/registrations/{registration_reference}/obligations`
lists one registration's obligations. Both answer a keyset page with
`obligations`, `has_more`, optional `next_cursor` and `view_stale`. Rows are
sorted by effective due date, then period start and reference. Send `limit`
(default 50, capped 200) and `cursor` to page. Filter by `state`, `tax_type`,
`due_before` or `due_after`; due bounds are exclusive against the effective due
date.

`GET /api/v1/obligations/{obligation}` returns one obligation with its
`history`. Every item carries the statutory and effective due dates, the
`extended` flag and `extended_due_date` when an extension applies, the live
clock state `state`, `days_remaining` while not overdue or `days_overdue` once
overdue or escalated, the `filed_return` reference when a return exists, its
`revision` and `view_stale`. Reads compute pending time moves in memory and
never write state.

The applicant owner sees their own taxpayer. A mandated agent sees only the tax
types its mandate's `read_obligations` scope covers for the client today; a
client the agent holds no mandate for receives `404`, and an existing mandate
missing the action or tax type receives `403` `mandate_scope_missing`. Staff in
the registration's office and segment see only those registrations. Other
callers receive `404`. A caller without an allowed role receives `403`
`role_missing`; an unassigned staff office receives `403` `office_scope`. A
missing or bootstrapping registration view answers `409`
`registration_view_not_ready`; a stale view still reads with `view_stale: true`.
Invalid filter values answer `422` naming the query parameter.

## Filing requests

`POST /api/v1/obligations/{obligation}/extension-requests` lets the taxpayer
owner propose an extension for an obligation that is not filed, or lets a
mandated agent whose mandate covers `request_extension` for the obligation's
tax type today propose one for the client, or lets an
officer in the obligation's office and segment propose an `extension_override`
with a reason when the taxpayer is refused at the pack limit. The body requires
a non-blank `reason` and may carry `requested_days`; omitted uses the pack
extension length. The pack sets how many extensions an obligation may use, the
length, the minimum notice before its due date and whether a request may
arrive after it. The obligation's due date and state never change when a
request is proposed. An override pins its senior approval chain and, once
approved, writes the same extension fact marked as an override and moves the
due date; the obligation list shows its reason category, not the internal note.

`POST /api/v1/returns/{return}/cancellation-requests` lets a maker in the
return's office and segment scope ask to cancel the standing version with a
non-blank `reason` and an optional `category` (or its `reason_category` alias).
Only `wrong_taxpayer` is accepted as a category; another value answers `422`
`not_a_choice` at `/category` or `/reason_category`. Deemed versions and
officer revisions answer `409` `authority_initiated_not_cancellable`, a version
still being processed answers `409` `version_in_flight` and another open
cancellation request for the return answers `409` `request_already_open`.
Proposing the request changes nothing on the return, its standing version or
its obligation. On approval of a `wrong_taxpayer` cancellation the version is
cancelled and the return carries the review flag `recapture_pending` on the work
list until an officer clears it naming the return captured under the right
taxpayer; the clearance links both returns' histories. No content is copied
across taxpayers.

`POST /api/v1/returns/{return}/reattribution-requests` lets a maker in the
return's office and segment scope ask to move the standing version to another
period of the same taxpayer and return type with a non-blank `reason` and a
`target_obligation`, as a request of kind `reattribution`. A target obligation
of another taxpayer answers `409` `target_not_same_taxpayer`, an unknown or
unsuitable target answers `409` `target_obligation_missing`, a target that
already has a return answers `409` `return_already_filed`, a source version
still being processed answers `409` `version_in_flight` and a source without a
posted standing version answers `409` `invalid_state`. Proposing the request
changes nothing. On approval, in one transaction, the source standing version
is cancelled as in a cancellation and a version of kind `copy` with the same
content is created on the target obligation with the original filing day,
assessed under the target period's form and rates, and handed to Accounting.

`POST /api/v1/returns/{return}/revision-requests` lets a maker in the return's
office and segment scope propose changed content for a filed return as a
request of kind `officer_revision` with a non-blank `reason`. The body carries
the proposed `fields` and optional `schedules`, merged over the standing
version's content so only changed boxes need to be named; the request stores
that content with the standing version's number and revision. A missing or
blank reason answers `422` `reason_required` at `/reason` and a reason above 500
characters answers `422` `too_long`; proposed content equal to the standing
version answers `409` `nothing_changed` at `/fields`, a version still being
processed answers `409` `version_in_flight` and another open officer revision
request answers `409` `request_already_open`. Proposing the request changes
nothing on the return until a second person decides it.

`GET /api/v1/filing-requests/{request}` reads any kind of filing request with
its state, reason, extension due dates when applicable, revision and history.
`POST /api/v1/filing-requests/{request}/withdrawal` moves a `proposed` request
to `withdrawn`. The applicant owner who proposed it may read and withdraw it;
another applicant receives `404` and a caller without the applicant role
receives `403` `role_missing`. An officer in the subject registration's office
and segment may read the request; for an `officer_revision` request that read
returns `changes` and `tax_due_change` instead of the full proposed content,
listing only the changed boxes and schedule cells with both values and signed
differences.

Field validation answers `422` with `/reason` `reason_required` when the reason
is absent, `/reason` `too_long` above 500 characters, `/requested_days`
`extension_days_exceed_limit` outside the pack length, and `/obligation`
`extension_too_late` when the request arrives too late. Conflicts answer `409`:
`extension_already_pending` while a proposed extension exists,
`extension_limit_reached` at the pack maximum, `obligation_already_filed` for a
filed period and `request_already_open` for another open request of the same
kind.

`POST /api/v1/obligations/{obligation}/waiver-requests` lets a maker in the
obligation's office and segment scope propose waiving a filing duty that should
never have been due and that no registry fact removes. The body requires a
non-blank `reason`. A filed obligation answers `409` `obligation_already_filed`
and another open waiver request for the same obligation answers `409`
`request_already_open`. An approval by a second person moves the obligation to
`waived`, records the move and publishes `obligation_waived`; reminders and
escalation stop.

`POST /api/v1/electronic-filing-waiver-requests` lets a maker in the
obligation's office and segment scope propose a one-time waiver of mandatory
electronic filing for one taxpayer `tin`, `return_type` and `period_start`,
with a non-blank `reason`. The request kind is `electronic_filing_waiver` and
the pack's approval chain requires a supervisor. A missing obligation answers
`404`; a filed obligation answers `409` `obligation_already_filed`; another open
electronic filing waiver request for the same obligation answers `409`
`request_already_open`; a missing or stale registration view answers `409`
`registration_view_not_ready`. Approval records one approved waiver for the
period without moving the obligation. An intake officer's counter receipt for
that period consumes the waiver once, and the mandatory electronic filing gate
refuses the counter again afterwards.

`GET /api/v1/obligations/{obligation}/deemed-baseline` lets an enforcement
officer or enforcement manager in the obligation's office and segment scope
read deemed assessment eligibility and the baseline: the standing return
version of the prior period, or the last period of the previous year for a
first period, with its wire-form content, digest and filed day. A missing or
bootstrapping registration view answers `409` `registration_view_not_ready`.

`POST /api/v1/deemed-assessments` lets an enforcement officer save a draft
request of kind `deemed_assessment` for an overdue or escalated obligation of a
return type the pack makes `deemedEligible` with no actual return. The body has
`amount`, a `basis` of `prior_period` or `manual_estimate`, optional estimated
`fields` and an optional `reason`; the return definition's formulas value the
estimate and the reply carries the estimated content and computed values. A
return type or obligation the pack does not make eligible, or an obligation that
is not overdue or escalated, answers `409` `deemed_not_eligible`; an actual
return answers `409` `actual_return_exists`; another open deemed assessment
answers `409` `request_already_open`. Missing or malformed amounts answer `422`
at `/amount`, missing or unknown basis at `/basis`, and unknown content fields
at their pointer.

`PUT /api/v1/deemed-assessments/{id}` updates a draft or sent back deemed
assessment under its `revision`, and
`POST /api/v1/deemed-assessments/{id}/submission` sends or resends it, moving it
from `draft` or `sent_back` to `proposed`, starting a fresh vote round, and
pinning the pack's deemed assessment approval chain and the obligation revision.
Sending a `prior_period` basis without a prior standing return or a
`manual_estimate` basis without a reason answers `422` `estimate_basis_required`
at `/basis`. A request that is not draft or sent back answers `409`
`invalid_state`; a stale draft revision answers `409` `stale_revision`.

`POST /api/v1/filing-requests/{request}/decision` records an officer vote of
`approve`, `reject` or `send_back` against the approval chain pinned on the
request when it was proposed. The reply carries the updated request. A rejection
needs a non-blank `reason`; any decision may carry a reason up to 500 characters
and an optional expected `revision`. The proposer or a contributor cannot vote
and receives `403` `separation_of_duties`; a caller without the next level's
role receives `403` `role_missing`; an out-of-scope office receives `403`
`office_scope`. A decision on a request that is no longer `proposed` answers
`409` `invalid_state`; an approval whose obligation changed since the proposal
answers `409` `request_changed`. A completing approval of an extension writes
its extension fact, moves the effective due date while leaving the statutory
date unchanged, returns an overdue obligation to its clock state, and publishes
the due-date change and the decision notice event. A completing approval of an
officer revision creates a version of kind `officer_revision`, sends it through
assessment and supersession, and publishes `filing_revision_notice` with the
changed boxes when Accounting acknowledges the new version; if the standing
version changed since the proposal, the approval answers `409` `request_changed`.

A captured version that fails a blocking rule waits in `awaiting_approval`.
Its assessment has outcome `failed`, lists each rule, pointer and reason in
`issues`, and has no assessed amount or Accounting handoff. A checker finds it
through `GET /api/v1/filing-work?kind=rejection_review`. The capturing officers
and anyone who resolved a discrepancy cannot decide the request.

For a `rejection_review`, use `reject` with a reason to confirm rejection.
The owner receives one rejection notice listing the issues. An authority
revision ends without an owner notice. If no version stands, the obligation
returns to its state for the current statutory day. Use `send_back` with a
reason to open a draft based on the failed version. The filer reads the
comments in the draft's `reason`, edits the draft
and submits it with `confirm_supersede` set to true. A valid submission
withdraws the review and replaces the failed version with a linked version
for assessment. The original content and failed assessment remain readable.

For a deemed assessment request, an enforcement manager approves, sends back or
rejects. On approval a version of kind `deemed` is created on the obligation's
return, assessed and handed over like any other, and the obligation stays
overdue or escalated. The `deemed_assessment_approved` event is published, and
`filing_deemed_assessment_notice` is released when Accounting acknowledges the
handoff. When an actual return is later assessed while that deemed version
stands, one `deemed_replacement` handoff reverses the deemed posting and posts
the actual one, the obligation moves to `filed`, lateness facts come from the
actual filing day, and `deemed_assessment_replaced` is published; reading the
replaced deemed version reports state `replaced`. A send back returns the
request to the enforcement officer; the officer may change the estimate and
resend, starting a fresh vote round so earlier votes no longer count.

`POST /api/v1/group-extension-requests` lets an officer propose one extension
for many taxpayers with `return_type`, `period_start`, `new_due_date`, `reason`
and a non-empty `members` list of `tin` up to the pack `groupMaxMembers` cap.
Each member is recorded with its eligibility and reason: `no_obligation`,
`already_filed`, `cancelled`, `extension_limit_reached` or `outside_scope`.
`GET /api/v1/filing-requests/{request}/members` lists the recorded members in
proposal order for an officer in the request's office. Validation answers `422`
with `/members` `member_list_empty`, `/members` `member_list_too_large`,
`/reason` `reason_required` or `too_long`, `/return_type` `required` or
`unknown_code`, `/period_start` or `/new_due_date` `required` or
`invalid_format`, and `/members/<i>/tin` `invalid_tin` for an unknown or
malformed TIN or `mismatch` for a duplicate. A caller without an officer role
receives `403` `role_missing` and an unassigned or out-of-scope office receives
`403` `office_scope`. A proposal never moves an obligation or publishes an
event.

`POST /api/v1/filing-requests/{request}/decision` decides a group extension
through the same pinned approval chain. On the completing approval it re-checks
each proposed eligible member. A member that became ineligible since the
proposal (filed, cancelled or waived, at the pack extension limit, outside
scope or without an obligation) stays listed as `ineligible` with the new
recorded reason and is skipped. Every remaining eligible obligation moves to
the proposed new due date together in one transaction, each with one extension
row, one `obligation_due_date_changed` event and one
`filing_extension_decision` event for its taxpayer. If any eligible member
fails to update, the whole approval rolls back and the request stays
`proposed`. A rejection or send back publishes a `filing_extension_decision`
event for each member eligible when proposed. Groups above the pack cap need
separate requests.

## Officer work list

`GET /api/v1/filing-work` lists proposed filing requests, refused and stalled
liability handoffs, obligations and returns carrying a review flag, and paper
batches stuck in `pending_reallocation` for supervisors, visible to the
caller's office and segment, ordered oldest first by age then reference. An
officer sees requests proposed in the office where the request was made and,
while it stays open, requests for registrations now in the caller's office after
a transfer. Optional `kind` narrows the list to one configured filing request
kind, `handoff`, `review_flag` or `paper_reallocation`; an unknown kind answers
`422` `not_a_choice` at `/kind`.

Each item carries its `reference`, `kind`, `subject_kind`,
`subject_reference`, `subject_revision`, `age_days` in whole statutory local
days, `proposed_by`, `office` and `may_decide`. A request the caller proposed or
contributed to stays on the list with `may_decide: false` and `reason:
separation_of_duties`. A caller whose role does not satisfy the request's next
approval level sees `may_decide: false` with `reason: role_missing`; an
out-of-scope office or segment is omitted from the list.

A `handoff` item names a refused handoff or a requested handoff older than the
pack's `filing.handoffs.stalledAfterDays`. It carries the refusal reason as
`reason`, or `stalled` when it has waited too long, with its `age_days`. A
supervisor may decide a refused handoff; a stalled handoff has `may_decide:
false`. A `review_flag` item names a flagged obligation or return with the flag
value as `reason` and the days since it was raised as `age_days`. A
`paper_reallocation` item names a paper batch in `pending_reallocation` with
reason `pending_reallocation` and `may_decide: false`; only a supervisor sees
it. A caller without an officer role receives `403` `role_missing`.

## Review clearances

`POST /api/v1/obligations/{obligation}/review-clearances` and
`POST /api/v1/returns/{return}/review-clearances` clear a review flag with a
non-blank `reason` and an optional `linked_return`. The reply carries the flag
value, reason, linked return, officer and instant, which are appended to the
review clearance history in the same transaction. A return clearance also
records the linked return on the return; clearing a `recapture_pending` flag
naming an existing return records the mutual link on that return and appends a
matching history row there. The subject leaves the work list, and the obligation
or return revision moves forward. A missing or blank reason
answers `422` `reason_required` at `/reason`; a subject with no flag answers
`409` `invalid_state` at `/review_flag`. A new version of a return standing
clears the return's flag and the obligation's flag without an officer, recording
each automatic clearance in the same history. A caller without an officer role
receives `403` `role_missing`; an out-of-scope or unassigned office receives
`403` `office_scope`; an unknown subject receives `404`.

## Liability handoffs

`GET /api/v1/liability-handoffs/{handoff}` returns one liability handoff with
its `state`, `refusal_reason`, `attempts`, `journal_reference`, `revision`,
`requested_at`, `age_days` in whole statutory local days and `stalled`. A
handoff Accounting refused stays visible with its reason while the return
version remains `handed_over` and no assessment notice is released. A requested
handoff older than the pack's `filing.handoffs.stalledAfterDays` shows
`stalled: true`. An officer in the registration's office and segment reads it;
another principal receives `404` or `403` `role_missing`.

`POST /api/v1/liability-handoffs/{handoff}/retry` lets a supervisor retry a
refused handoff once its cause is fixed. The handoff returns to `requested`
with the same handoff reference and business references, clears its refusal
reason, increments `attempts` and `revision`, resets `requested_at` and appends
one fresh `liability_handoff_requested` event. A handoff that is not `refused`
answers `409` `handoff_not_refused` at `/state`. A caller without the supervisor
role receives `403` `role_missing`.

## Return drafts

`POST /api/v1/obligations/{obligation}/nil-return` files a nil return for an
open obligation in one call where the form allows nil. Filing builds the
content from the form's nil template, marks the version nil and runs the shared
submission, receipt, assessment and handoff path with a zero amount. The
`Idempotency-Key` header is required; a missing key answers `400`
`idempotency_key_required`, and repeating the same key returns the stored
reply. A form that does not allow nil answers `422` `nil_not_allowed` at
`/nil` and stores nothing. A window that has not opened answers `409`
`obligation_not_open`; a filed period answers `409` `return_already_filed` at
`/return` naming the existing return. The applicant owner of the registration,
or an agent whose mandate covers `file_return` for its tax type today, may file
it; another applicant receives `404` and an existing mandate missing the action
or tax type receives `403` `mandate_scope_missing`.

`POST /api/v1/obligations/{obligation}/returns` opens one return for an open
obligation with an empty draft pinned to the return definition version in
force for the obligation's period start. The applicant owner of the
registration, or an agent whose mandate covers `file_return` for its tax type
today, may open the return, start an amendment, fill the draft from a file, save
its draft or discard it; another applicant receives `404` and an existing
mandate missing the action or tax type receives `403` `mandate_scope_missing`.
A window that has not opened answers `409`
`obligation_not_open`; cancelled and waived obligations answer
`obligation_cancelled` and `obligation_waived`; an existing draft return
answers `return_already_exists`; a filed obligation answers `return_already_filed`
at `/return` naming the existing return so the client can offer an amendment.
When the obligation has only a deemed version and no open draft, opening
reuses that return and starts the draft for the actual return; submitting it
replaces the deemed posting with the actual one in a `deemed_replacement`
handoff and publishes `deemed_assessment_replaced`.

`GET /api/v1/returns/{return}` returns the return revision, pinned definition
version, currency, validated draft fields and, when present, schedule rows in
their sent order. `PUT /api/v1/returns/{return}/draft` saves `fields` and
optional `schedules` under the expected `revision`. A schedule is an array of
row objects keyed by schedule code; a draft may be incomplete, but unknown
fields, unknown schedules or columns, wrong JSON types, out-of-range values,
unknown choices, money precision beyond the pack scale and rows above the
schedule limit are refused with `422` and nothing is written. The schedule row
limit answers `schedule_row_limit`; validation names a repeated row key on the
later row with `duplicate_row_key` and a box that differs from its schedule
column total with `schedule_sum_mismatch`. A schedule row whose TIN column
fails the pack's TIN format answers `422` `tin_format` at that row's TIN column.
A stale revision answers `409` `stale_revision`. `DELETE /api/v1/returns/{return}/draft` discards the draft and
removes a return that has no versions.

`POST /api/v1/returns/{return}/draft-imports` fills the draft from a multipart
request with `revision` and a `file` part holding JSON or CSV. A JSON file is an
object keyed by field id; a CSV file has a header row naming field ids and one
data row. Values pass the same shape checks as `PUT .../draft`, with JSON issues
at `/fields/<id>` and CSV issues at `/rows/2/columns/<field>`. A CSV row with the
wrong number of columns or invalid syntax answers `422` `row_malformed` naming
the row and column. Only JSON and CSV are accepted; another format answers `422`
`file_format`, and a file above `filing.uploads.maxBytes` answers `422`
`file_too_large` at `/file`. Every refusal leaves the draft unchanged and a stale
revision answers `409` `stale_revision`.

`POST /api/v1/returns/{return}/schedule-uploads` accepts a large schedule file
as a multipart request with a `schedule_code` part and a `file` part holding CSV
or JSON. A CSV file has a header row naming schedule columns; a JSON file is an
array of row objects keyed by column id. The reply is `202` with a `Location`
header and a status body. Only CSV and JSON are accepted; another format answers
`422` `file_format` at `/file`, a file above `filing.uploads.maxBytes` answers
`422` `file_too_large` at `/file`, and more rows than the schedule limit answers
`422` `schedule_row_limit` at `/schedules/<code>`. A missing `schedule_code`
answers `422` `required` and an undefined one answers `422` `unknown_field`.
One active upload per return answers `409` `upload_in_progress` at
`/schedule_uploads`. The same file for the same return and schedule is stored
once.

The claimed `filing_schedule_upload` job stages and validates rows in pages,
reports progress, and attaches the rows to the draft only when the whole file is
clean. `GET /api/v1/schedule-uploads/{upload}` returns the state, total and
processed row counts, issue count and every row issue by its
`/schedules/<code>/rows/<n>/<column>` pointer. A failed upload leaves the draft
unchanged. Submission and draft deletion are refused with `409`
`upload_in_progress` while an upload runs.

`POST /api/v1/returns/{return}/amendments` starts an amendment draft from the
standing version with a required non-blank `reason`, copying the standing
content and pinning its version as the base. A missing or blank reason answers
`422` `reason_required` at `/reason`; a reason above 500 characters answers
`422` `too_long`; a draft already open on the return answers `409`
`return_already_exists`. Save the edited boxes with `PUT .../draft`. Submitting
the amendment draft requires `confirm_supersede: true` in the submission body;
without it the reply is `422` `confirmation_required` at `/confirm_supersede`.
Content identical to the standing version answers `409` `nothing_changed` at
`/fields`. Acceptance creates version N+1 of kind `taxpayer_amendment` linked to
the standing version, issues its receipt, assesses it and publishes
`return_submitted` with that kind, without changing the earlier version or the
obligation's filed state or first filing day.

`POST /api/v1/returns/{return}/submission` files the saved draft as an immutable
version (version 1 for an original; an actual return replacing a deemed version
is version N+1 of kind `original`). The `Idempotency-Key` header is required; a missing key answers `400`
`idempotency_key_required`, and repeating the same key with the same body
returns the stored reply. Validation runs the same rules as the check route and
blocking issues answer `422`; every warning whose code is sent back in
`acknowledged_warnings` is recorded, an unacknowledged warning answers `422`
`warning_not_acknowledged` at `/acknowledged_warnings` naming the code, and an
unknown code answers `422` `unknown_code` at `/acknowledged_warnings/{index}`.
Acceptance stores the canonical content and digest, one row per schedule entry
in row order, the filing channel, the submitter, the UTC filing instant and
statutory local day, moves the obligation to `filed`, removes the draft and
publishes `return_submitted` in one transaction. A submission by a mandated
agent records the agent principal as `submitted_by` and the client taxpayer as
`on_behalf_of`; the owner's own submission leaves `on_behalf_of` empty. Schedule rows are part of the
canonical content and digest, so changing their order changes the digest. The submission route records channel `api`; a form that does not
allow that channel answers `409` `channel_not_allowed` at `/channel`. Internal
channels pass the channel to the same submission service; a counter filing for
a segment named in `filing.paper.mandatoryElectronicSegments` answers `409`
`electronic_filing_required` until a waiver exists. A return that already has
a version answers `409` `return_already_filed` at `/return` naming the return
so the client can offer an amendment, except an actual return replacing a
deemed-only return; a missing draft answers `409`
`draft_missing` only when no version exists, an unusable draft `409`
`draft_not_valid` and a missing or stale registration view `409`
`registration_view_not_ready`.

`GET /api/v1/returns/{return}/versions` lists the immutable versions in order
and `GET /api/v1/returns/{return}/versions/{n}` reads one with its wire-form
content, digest, state history and any post-filing findings the reader may
see. The owner sees taxpayer-visible findings only and never an officer-only
finding; in-scope staff see every finding. After acceptance, the post-filing
check reports each employee TIN that is well-formed but unknown to the registry
as a taxpayer-visible `tin_unknown` finding naming its schedule row. Another
applicant without a mandate receives `404`; an existing mandate missing the
action or tax type receives `403` `mandate_scope_missing`.

`GET /api/v1/returns/{return}/versions/{n}/assessment` replays the stored
assessment from its pinned form, archived pack edition, checksum, engine
version, rate rows and inputs, then returns the stored result with those pins
to the owner, officers and auditors in scope. The current pack is never
substituted. A missing archived edition, a checksum that differs from the pin
or a recomputed result that differs from the stored one answers `409`
`replay_unavailable` with no figure.

`GET /api/v1/returns/{return}/versions/{n}/comparison?with=` returns only the
boxes and schedule cells that differ between the path version and the `with`
version. Each entry names its JSON Pointer, the `original` value from `with`,
the `revised` value from the path version and, for money values, the signed
`difference` (`revised` minus `original`). `tax_due_change` is the signed change
in the tax due box. Unchanged content is omitted. A missing or non-positive
`with` answers `422` at `/with` (`required` or `invalid_format`); an unknown
return or version answers `404`.

`GET /api/v1/returns/{return}/versions/{n}/corrections` returns each arithmetic
line an auto-correction changed on that version in pointer order, with its
`pointer`, `original` submitted value, `corrected` value and signed
`difference` (`original` minus `corrected`). A version with no corrections
answers an empty list. The owner, an agent whose mandate covers `file_return`
for the registration's tax type today, and in-scope staff may read it; another
applicant without a mandate or an unknown version receives `404`. When an
auto-corrected version is acknowledged, the assessment notice is released with a
`filing_correction_appendix` notice listing each corrected line.

Acceptance also issues one signed receipt for the version from a sequence in
the submission transaction. It appears as `receipt` in the submission reply and
at `GET /api/v1/returns/{return}/versions/{n}/receipt`. The receipt carries its
sequence `reference`, the version `digest`, the filing instant, `filed_at` and
the statutory local day `filed_on`, matching the version; reading it again
returns the same receipt without issuing another. The shared signer seals the
digest and legal filing time in a compact `credential` with its `serial` and
`credential_reference`. Requesting the path with `Accept: application/pdf`
returns a PDF document built only from the stored receipt, with a QR code
encoding the public verification address on the pack's issuer origin, for
example `https://registry.example/api/v1/filing-receipts/receipt-000001/verification`.
Requesting the same receipt twice returns byte-identical documents. Another
principal or an unknown version receives `404`; a bootstrapping registration
view answers `409` `registration_view_not_ready`.

`POST /api/v1/returns/{return}/versions/{n}/withdrawal` withdraws a version that
is not yet assessed, moving it to `withdrawn`, appending its history row and
publishing `return_version_withdrawn`. The owner, or an agent whose mandate
covers `file_return` for the registration's tax type today, may withdraw it;
another applicant or an unknown version receives `404`. A version already
assessed or ended answers `409` `version_not_withdrawable` at `/version`. A
version submitted while an earlier one is in flight waits in `awaiting_prior`
and is released to `submitted` in the transaction that finishes the earlier
one.

## Paper counter receipts

`POST /api/v1/paper-receipts` lets an intake officer record a paper return
received at the counter. The body names the taxpayer `tin`, `return_type`,
`period_start`, `stamp_date` and `office`, and may carry `attachments`: each
entry names a return-definition checklist `code`, its `evidence_reference` from
the evidence mechanism and the lowercase SHA-256 `digest` of the document. The
`Idempotency-Key` header is required; a missing key answers `400`
`idempotency_key_required`, and repeating the same key with the same body
returns the stored reply. The stamp date may be earlier than today by at most
the pack's `filing.paper.stampBackdateDays` and never later: a later day answers
`422` `stamp_date_in_future` at `/stamp_date` and an older day answers `422`
`stamp_date_too_old` at `/stamp_date`. Malformed TINs answer `422` `invalid_tin`
at `/tin`. Each recorded attachment must be on the form's checklist; another
code answers `422` `not_allowed` at `/attachments/<code>`, and a blank
reference or malformed digest answers `422` at the attachment's sub-pointer.
When a mandatory attachment is absent and `filing.paper.incompleteAttachments`
is `refuse`, the reply is `422` `attachment_missing` at
`/attachments/<code>` and nothing is stored. When the pack says `record`, the
document is stored with `incomplete: true` and the missing codes in
`missing_attachments`, repeated on the receipt and the event.

In one transaction the route creates the paper document and routes it by the
return type's capture mode: `front` opens a capture attempt for the intake
officer at once and the document is `in_capture`, while `single`, `double` and
`barcode` documents stay `received` waiting for batch assembly or a decoded
barcode payload (F7p). The same transaction stores each recorded attachment,
moves the obligation to `filed` with the stamp date as `first_filed_on`,
issues one signed fact-of-filing receipt numbered from the receipt sequence,
and publishes `filing_fact_of_filing_receipt`. A second receipt for a filed
period answers `409` `return_already_filed`; a segment named in
`filing.paper.mandatoryElectronicSegments` answers `409`
`electronic_filing_required` unless an approved, unused electronic filing
waiver matches the period, in which case the receipt succeeds and consumes the
waiver; a window that has not opened answers `409` `obligation_not_open`. Only
an intake officer in the registration's office and segment scope may record it.

When the optional `document` field names a missing paper document being
presented again, the route reuses that document row instead of creating one.
The body's `tin`, `return_type`, `period_start` and `office` must match the
missing document or answer `422` `mismatch` at the differing field; an unknown
document answers `404` and a document not in `missing` answers `409`
`invalid_state` at `/state`. On success the document moves from `missing` back
to `received` with the new `stamp_date` and a new signed fact-of-filing receipt
numbered from the sequence, the obligation stays `filed` with the new stamp
date as `first_filed_on`, and `filing_fact_of_filing_receipt` is published for
the new receipt. Attachments recorded at this presentation replace those on the
document.

`GET /api/v1/paper-documents/{document}` returns the document and its receipt.
While the document is in capture, the reply also carries a blank `capture`
workspace naming the caller's next `pass_no` with empty `fields`; no prior
pass's values are ever returned. An intake officer or in-scope staff member in
the document's office and segment may read it; another caller receives `403`
`role_missing` or `403` `office_scope`, and the officer who keyed the first
pass receives `403` `separation_of_duties` when opening the second.

`POST /api/v1/filing-receipts/{reference}/prints` records one print of a
fact-of-filing receipt with the printing officer and instant, and returns the
paper document of that print. The first print reports `print_count` 1,
`print_number` 1, `copy` false and `copy_number` 0; every later print is a
reprint with `copy` true and `copy_number` equal to the new count. The receipt
digest, the paper document row and the obligation never change. An officer or
in-scope staff in the document's office and segment may print it; an applicant
receives `403` `role_missing`, an out-of-scope officer receives `403`
`office_scope`, and an unknown receipt receives `404`.

## Paper barcode decoding

`POST /api/v1/paper-barcodes/decoding` lets an intake officer decode a scanned
barcode payload at the counter. The body carries `payload` and may name a
`document`. A `payload` equal to the `barcode_token` of an issued or filed
pre-populated return resolves to its taxpayer reference, TIN, registration,
obligation, return type and period and fills the counter receipt details. A
full payload has the published form
`cvf1:<checksum>:<base64url-json>` where checksum is the lowercase SHA-256 hex
of the decoded JSON bytes and the JSON object carries `tin`, `return_type`,
`period_start` and `fields` keyed by field id. A full payload is accepted only
for a return type in `barcode` capture mode: its content is checked with the
draft-import shape rules and stored as the paper document's single capture
pass, moving a received barcode-mode document to `in_capture` and recording its
barcode token. A payload with a bad checksum or malformed form answers `422`
`barcode_unreadable` at `/payload`; a well-formed token or payload matching no
issued pre-populated return or obligation answers `422` `barcode_unknown` at
`/payload`; invalid return content answers `422` with the field issues.
Decoding the same barcode payload a second time answers `409` `invalid_state`.
Only an intake officer in the registration's office and segment may decode it;
another caller receives `403` `role_missing` or `403` `office_scope`, and a
registration view that is not ready answers `409` `registration_view_not_ready`.

## Paper batches

`POST /api/v1/paper-batches` lets a dispatch officer assemble batches for
their active office. The optional body may name the `office`; without it the
caller's active office is used, and a different office answers `403`
`office_scope`. The route claims the `filing_paper_batches` job and groups
received documents whose capture mode is `single` or `double` by office and
return type into batches of at most the pack's `filing.paper.maxBatchSize`,
oldest received first. Each document joins one batch and moves from `received`
to `batched`; no batch mixes offices or return types, and running assembly
again never places a document in a second batch. Every batch starts in state
`created` and the reply lists the batches created by this run. The same run
allocates every `received` or `pending_reallocation` batch in the office to the
eligible capture officer with the fewest open documents, breaking ties by
officer id and skipping officers excluded from that batch; the allocated batch
moves to `allocated` with `allocated_to` naming the officer. A caller without
the `dispatch_officer` role receives `403` `role_missing`; an unassigned
office receives `403` `office_scope`.

`GET /api/v1/paper-batches/{batch}` returns a batch with its state, system
count, sent and received counts, the officers who counted each move,
allocation, revision and its documents in oldest-first order.
`POST /api/v1/paper-batches/{batch}/confirmation` lets a dispatch officer in
the batch's active office confirm the contents and moves the batch to
`prepared`, incrementing its revision without changing its documents.
`POST /api/v1/paper-batches/{batch}/dispatch` records the physical count the
dispatch officer verified when sending a prepared batch: the count must equal
the system count, an absent count answers `422` `count_required` at
`/physical_count`, a negative count answers `422` `invalid_format`, and a
count that differs answers `409` `count_mismatch`, leaving the batch unchanged.
On success the batch moves to `sent`, records `sent_count` and `sent_by`, and
increments its revision. `POST /api/v1/paper-batches/{batch}/receipt` records
the physical count on arrival and moves a sent batch to `received`, recording
`received_count` and `received_by`. When the count is lower than the system
count, `missing_documents` must name exactly that many batched documents of the
batch: each named document moves from `batched` to `missing`, leaves the batch,
keeps its obligation `filed` on the original stamp date and publishes one
`filing_missing_return_notice` for its owner while the remaining documents
continue. A full count with `missing_documents` answers `422` `mismatch` at
`/missing_documents`; a list that does not name exactly the shortfall, repeats
or leaves a reference blank, or names a document not batched in this batch
answers `422` `mismatch` at `/missing_documents` or `/missing_documents/{index}`;
a lower count without missing documents or a count above the system count
answers `409` `count_mismatch` at `/physical_count`. The officer who dispatched
the batch cannot receive it and answers `403` `separation_of_duties` at
`/received_by`. A batch in the wrong state answers `409` `invalid_state` at
`/state`; a missing batch answers `404`. An officer or in-scope staff member
with an allowed role may read a batch; another caller receives `403`
`role_missing` or `403` `office_scope`.

`POST /api/v1/paper-documents/{document}/discard` lets a dispatch officer in
the document's office and segment discard a missing paper document once another
return version stands for the period: the document moves from `missing` to
`discarded` and increments its revision while its receipt and the filed
obligation stay. A document not in `missing` answers `409` `invalid_state` at
`/state`; when no other standing return version exists for the period the reply
is `409` `discard_requires_other_version` at `/obligation`. A caller without the
`dispatch_officer` role receives `403` `role_missing`; an unassigned or
out-of-scope office or segment receives `403` `office_scope`; a missing document
answers `404`.

`POST /api/v1/paper-batches/{batch}/allocation-rejections` lets the capture
officer holding an allocated batch reject it with a required `reason`. The
batch moves to `pending_reallocation`, `allocated_to` is cleared, its revision
moves forward and a permanent exclusion row records the officer and reason.
The officer is never chosen again for that batch. A missing or blank reason
answers `422` `reason_required` at `/reason`; a reason above 500 characters
answers `422` `too_long` at `/reason`. A batch not in `allocated` or held by
another officer answers `409` `invalid_state`; a missing batch answers `404`;
a caller without the `capture_officer` role receives `403` `role_missing`; an
unassigned or out-of-scope office receives `403` `office_scope`. When every
eligible officer is excluded the batch stays in `pending_reallocation` and a
`paper_reallocation` item appears on the supervisor's work list.


## Paper capture attempts

`POST /api/v1/paper-documents/{document}/capture-attempts` opens or saves the
next capture pass of a paper document. A capture officer in the document's
office and segment may act, and an intake officer may do so only for a
front-capture document. An empty body or an object without `fields` or
`schedules` opens the next pass, moves an allocated batched document to
`in_capture` and returns the pass number with blank `fields` and `completed`
false. Supplying `fields` (and optional `schedules`) validates the return
content with the return definition's shape rules, stores the pass as an
append-only capture attempt and returns only that caller's content with
`completed` true. Single capture and front capture finish in one pass and move
the document to `captured`; double capture needs two different officers and
moves to `captured` only when both passes agree on every field, otherwise the
document stays `in_capture` for discrepancy handling. Reading the document
during capture returns only a blank workspace and never another pass's values.

The first pass's officer cannot open or save the second pass and receives `403`
`separation_of_duties` at `/officer`; the database also refuses a capture row
with the same officer on both passes. A caller without a permitted role
receives `403` `role_missing`, and an out-of-scope office or segment receives
`403` `office_scope`. A missing document receives `404`; a captured document or
a document whose passes are exhausted answers `409` `capture_already_complete`
at `/state`; a document not in an allocated paper batch answers `409`
`capture_not_allocated` at `/batch`; a concurrent pass for the same document
answers `409` `capture_pass_taken` at `/pass`. Capture attempts are append-only
at the database, so update and delete are refused.

### Resolve differences between capture passes

An in-scope `capture_supervisor` who keyed neither pass can use
`GET /api/v1/paper-documents/{document}/discrepancies`. It lists only open
differences in pointer order. Each entry gives the discrepancy `id`, its
`revision`, the box or schedule cell `pointer`, and `pass1_value` and
`pass2_value`. For both review routes either contributor receives
`403 separation_of_duties` at `/officer`, other roles receive `403 role_missing`
and an out-of-scope supervisor receives `403 office_scope`.

For each entry, send its revision and either displayed value or a corrected
value to `POST /api/v1/capture-discrepancies/{id}/resolution`. For example,
`{"revision":1,"resolved_value":"1250.00"}` selects the second value when
the first is `"1200.00"` and the second is `"1250.00"`. Use `null` to select
a blank side. The form checks corrections using the original field type.
An invalid value receives `422` at the field pointer. A stale decision
receives `409 stale_revision`. The last decision changes `document_state`
from `in_capture` to `captured`. Further decisions receive
`409 capture_already_complete`. Both original attempts remain unchanged.

### After capture

Once the document is `captured`, read `resulting_return` and `resulting_version`
on the paper document. They identify the original `counter` version, including
any supervisor corrections. Its `filed_on` is the stamp date. Capture keeps
the receipt issued at intake. If a digital draft existed for the obligation,
capture discards it and sends the owner a `filing_draft_discarded` notice.

Use the ordinary return version and assessment routes to follow the result.
Blocking issues open a rejection review. A discrepancy within the arithmetic
tolerance can produce a new, corrected version. Posting follows Accounting's
acknowledgement.

## Pre-populated returns

`POST /api/v1/obligations/{obligation}/prepopulated-returns` creates one
pre-populated paper return in state `created` for an obligation. The reply
carries the taxpayer reference, TIN, return type, period and a unique
`barcode_token` for the printable form. A filed obligation answers `409`
`obligation_filed`; an obligation that already has a pre-populated return
answers `409` `already_issued`; cancelled and waived obligations answer `409`
`obligation_cancelled` and `409` `obligation_waived`. An officer or in-scope
staff member in the obligation's office and segment may create it; another
caller receives `403` `role_missing` or `403` `office_scope`.

`POST /api/v1/prepopulated-returns/{id}/prints` records one print with the
officer and instant, increments `print_count` and appends a print audit row.
The first print reports `print_number` 1, `copy` false and `copy_number` 0 and
moves the return from `created` to `issued`; every later print is a reprint with
`copy` true and `copy_number` equal to the new count and leaves the return's
state unchanged. When the obligation is filed through any channel, the
pre-populated return moves to `filed` and stays there on later prints. A
missing return receives `404`; an out-of-scope caller receives `403`
`office_scope`; a bootstrapping registration view answers `409`
`registration_view_not_ready`.

`POST /api/v1/paper-documents/{document}/intake-corrections` lets an intake
officer in the document's office and segment propose correcting its `period_start`,
`branch_reference` or `attachments` with a non-blank `reason` while the document
is still `received`. The request is kind `intake_correction` with subject
`paper_document` and pins the pack supervisor approval chain. A caller without
the `intake_officer` role receives `403` `role_missing`; an out-of-scope office
or segment receives `403` `office_scope`; a document whose capture has started
answers `409` `capture_started` and points to re-attribution; a corrected period
already filed answers `409` `return_already_filed`. A request that changes
nothing answers `422` `no_change` at `/fields`, a missing or too long reason
answers `422` at `/reason`, and an unknown period or branch answers `422`
`unknown_code` at `/period_start` or `/branch_reference`. On supervisor approval
the original document moves to `corrected` and a new document is created
`received`; a period or branch change returns the original obligation to its
clock state, files the corrected obligation on the same stamp date, revokes the
old receipt and issues a revised receipt, while an attachment-only correction
issues no new receipt. The approved request names the replacement document in
`resulting_document`.

## Filing performance report

`GET /api/v1/reports/filing-performance` serves the latest complete filing
performance snapshot for a reporting period in `YYYY-Qn` form. Auditors and
supervisors may read it; other callers receive `403` `role_missing`. Optional
`tax_type` and `segment` filters narrow the rows. Each row carries exact
numerator and denominator counts for its measure, period, tax type and segment,
along with the snapshot `cutoff`; the response also carries `built_at` and a
`provisional` marker that is true when the snapshot cutoff falls before the
reporting period ended. Reads never build or recompute a snapshot. A missing
period uses the current quarter; an invalid period answers `422`
`invalid_format` at `/period`. When no complete snapshot exists for the period
the reply is `409` `report_not_ready` at `/period`.

The same filters apply to `channel_rows`. Each row groups first filings by
tax type, segment, office and return type for obligations due in the quarter.
Paper uses the intake office and electronic filing uses the registration
office. A valid counter receipt counts from intake, even before capture.
An amendment does not add another filing.

Divide each count in `by_channel` or the combined `electronic` count by
`filed` for its share. A missing channel has zero filings. The existing
`filed_electronically` measure in `rows` still uses all obligations due.
For paper, divide `capture_days` by `capture_count` or `posting_days` by
`posting_count` for the mean local calendar days from the stamp date.
Only completed captures and first posting acknowledgements by the cutoff
contribute to their respective totals. A zero count means no mean is available.

## Taxpayer accounts and journals

Use `GET /api/v1/registrations/CLREG-0000000000000001/taxpayer-accounts`
to find an account reference. The owner can read their accounts. An agent
needs a current accepted mandate covering `read_account` and the tax type.
An insufficient mandate returns 403 `mandate_action_missing`. An unrelated
taxpayer receives 404.

`GET /api/v1/taxpayer-accounts/ACC-1` includes the account revision and
`components`. Each component reports cumulative debits and credits through
that revision. For example, a TAXLB debit of `123.45` and credit of `23.45`
give a balance of `100.00`. A negative balance indicates a net credit.
An account with no lines has an empty component list. `journal_lock_held`
shows whether the taxpayer holds an open journal lock, and
`journal_lock_request` names the open root request holding it.

Use `GET /api/v1/taxpayer-accounts/ACC-1/statement?from=2026-01-01&to=2026-12-31&as_of=2026-06-30&recorded_before=2026-06-30T00:00:00Z`
for an interim statement. The inclusive effective-day range is `from` to `to`.
`as_of` optionally caps effective days, and `recorded_before` omits journals
recorded after that RFC 3339 instant, so the same request shows what was known
earlier. The reply gives the signed debit-less-credit `opening_balance`, the
account lines in effective order with `debit` and `credit`, and the
`closing_balance`, where opening plus the lines equals closing. A `from` after
`to` or an invalid date returns 422 `range_invalid` at `/from`, a future
recording cutoff returns 422 `cutoff_in_future` at `/recorded_before`, and an
unrelated taxpayer receives 404. Officer reads are protected reads and leave a
record.

Use `GET /api/v1/taxpayers/TP-1/account-statement?from=2026-01-01&to=2026-12-31`
for the consolidated statement. It takes the same `from`, `to`, `as_of` and
`recorded_before` rules as the interim statement. The reply lists every account
in turn with its opening balance, lines in effective order and closing balance.
Each account's closing balance equals its interim statement for the same query,
and `total_closing_balance` equals the sum of the account closing balances
beside `total_opening_balance`, `total_debit` and `total_credit`. The
`collectable_arrears`, `held_amounts` and unreserved `credit` are taken at the
closing effective day and recording cutoff. `from` after `to` returns 422
`range_invalid` at `/from`, and an unrelated or partial caller receives 404.

Issue a fixed statement with `POST /api/v1/statement-issues`, naming the
`taxpayer_reference`, `from`, `to`, optional `as_of` and `recorded_before`
cutoff, and a delivery `channel` from the pack's `accounting.statements`
delivery channels. A service caller may supply `registration_reference` instead
of `taxpayer_reference`. A missing subject returns 422 `subject_required` at
`/taxpayer_reference`, and an unknown channel returns 422 `channel_unknown` at
`/channel`. The reply stores the rendered PDF document and its `document_sha256`
and publishes it through the notice mechanism. Fetching the issue again with
`GET /api/v1/statement-issues/SI-1` returns the unchanged document and digest;
send `Accept: application/pdf` for the raw PDF bytes. A later payment never
changes an already issued document. On channel `post`, a postal notice carrying
the statement document is queued.

When the pack names an `accounting.statements.credentialType`, the protected
issue response includes a signed `credential`. It binds the taxpayer, cutoff,
total and per-account closing balances to the SHA-256 of the delivered PDF.
Share the printed verification code only with intended recipients. Anyone
with the code can scan the QR or use it as `{issue}` in
`GET /api/v1/statement-issues/{issue}/verification` without signing in.

A valid proof returns `valid: true`, `cutoff`, `closing_balance` and
`document_sha256`. By default the check covers the stored PDF. To check a
copy, compute its SHA-256 locally and pass the lowercase hexadecimal value
as the `document_sha256` query parameter. A signature or digest mismatch
returns only `{"valid":false}`. Unknown references return 404 and unsigned
issues return 409 `credential_not_issued` at `/issue`. Public lookup limits
apply. The result confirms the issued statement only.

Only officers can use `GET /api/v1/journals/JRN-000001`. Entries appear in
posting order, with debits before credits and an empty line list for a nil
entry. Officer reads require `read_account` and leave a protected-read
record. The active office must cover every taxpayer account disclosed.
An account in another office returns 404 and hides the entire journal.
If Accounting has yet to learn the office, it returns 403 `office_scope_unknown`.

`GET /api/v1/taxpayer-accounts/ACC-1/receipts` lists the account's receipts in
value-date order. `GET /api/v1/receipts/RCT-1` shows where the money went:
each allocation names its journal, liability and component, and a reversed
allocation appears beside the original with the reversing journal reference.
The reply also carries the net `allocated` amount and the `unspent` remainder,
which together equal the receipt `amount`. A receipt held in suspense has no
allocations and holds the whole amount.

`GET /api/v1/taxpayer-accounts/ACC-1/credits` lists the account's credits in
effective-date order with `granted`, `spent` and `unspent` amounts. Reserved
amounts are not included. Each read follows the same scope rules as the
account: the owner, an agent with a current `read_account` mandate, or an
officer in the account's office. Another taxpayer's account or receipt returns
404.

## Ledger chart

Officers with the pack's `read_account` permission and an assigned office can
browse the shared chart. Use the synthetic principal `accounting-a` in the demo.
The chart contains no taxpayer balances. Reads and refusals are audited.

- `GET /api/v1/ledger-accounts` returns the roots with nested `children`.
- `GET /api/v1/ledger-accounts/1000` returns the Assets subtree. Each node has
  a `path` of codes from the root through itself, here `["0", "1000"]`.
  Levels run from 1 to 9. A missing code returns `404`.
- `GET /api/v1/ledger-accounts?q=11` searches by code prefix.
  `?q=tax+receivble` finds Tax receivable (`1100`). Each query word must match
  a name word, allowing one insertion, deletion or substitution per word.
  Matching ignores case and word order. The flat results rank exact codes,
  code prefixes, exact words and then spelling variants, with ties sorted by
  code. No matches returns `[]`. A supplied `q` with fewer than two characters
  after trimming returns `422` with `query_too_short` at `/q`.

Both views include the statistics code (`gfs_code`), `active`, `leaf` and
`manual_allowed`. Only active leaves that the pack opens for manual posting
report `manual_allowed: true`. Retired codes remain visible for reference.

## Ledger inquiry

With the same officer access, call
`GET /api/v1/ledger-accounts/1100/ledger?period=2026-02` for Tax receivable.
The `months` array runs from February 2025 through February 2026. Each month
opens at the previous close, including months with no postings. For a debit
account, add `debits` to `opening` and subtract `credits` to get `closing`.
For a credit account, add credits and subtract debits. Parent totals include
all descendants. Amounts are decimal strings at the pack's currency scale.

To expand January, use `?period=2026-01&journals=true`. Each matching journal
appears once with its reference and, when assigned, its voucher number.
Use `?period=2026-01&voucher_number=26TR000001` or
`?period=2026-01&journal_reference=JRN-000001` for an exact match. These
filters affect only the journal list.

For a taxpayer-level account, add `&subsidiary=true` to list each taxpayer
account's share of the requested month's closing balance. The service audits
each account disclosed in the active office. It combines shares from other
or unknown offices in one row without an `account_reference`.

All figures and lists are complete through `through_journal_reference`.
It is `null` until the totals worker commits its first batch. A missing or
invalid `YYYY-MM` returns `422` with `period_invalid` at `/period`.

## Cash journals

Officers with `read_account` permission and an assigned office can call
`GET /api/v1/cash-journals/collections` for the example pack's collection
deposits or `GET /api/v1/cash-journals/cash` for cash on hand. Use the pack's
bank code. An unknown code returns `422` with `bank_account_unknown` at
`/bank_account`.

The response identifies the bank, linked ledger account and currency.
The `lines` array lists every posting to that account in recording order,
oldest first. An unused account returns an empty array. Each line gives its
reference, journal reference, recording time, side and amount. For a receipt
that debits cash and credits three accounts, `opposite_accounts` lists all
three credits in entry order, each with its ledger account, side and amount.
Repeated postings to the same account stay separate.

A treasury officer with `reconcile_bank` permission adds a late bank reference
to one cash line with `POST /api/v1/cash-lines/{line}/bank-reference` and a
`bank_reference` body. The posted ledger line is unchanged; the reference is
stored separately and shown as `bank_reference` on that line. A second reference
returns `409` with `bank_reference_present`, and a line inside an approved
reconciliation returns `409` with `reconciliation_locked`.

## Bank statements

Treasury officers with `reconcile_bank` permission and an assigned office load
a CSV, MT940 or ISO 20022 camt.052, camt.053 or camt.054 bank file with
`POST /api/v1/bank-statements` as a multipart request carrying `bank_account`
and a `file` part. Each pack bank account names its accepted `statementFormat`:
`csv`, `mt940`, `camt052`, `camt053`, `camt054` or `camt` for any camt family.
A file in another format returns `422 file_format_unknown` at `/file`. The CSV
starts with `sequence_no,statement_on,opening_balance,closing_balance` and one
statement row, then `entry_reference,value_on,amount,reference_text` and one row
per entry. A final optional `reference` column carries the structured creditor
reference apart from the free text. Signed amounts are decimal strings at the
pack scale. A booked end-of-day camt.053 XML statement carries `ElctrncSeqNb`,
booked balances `OPBD` and `CLBD`, and booked entries. A camt.054 debit and
credit notification or camt.052 intraday report carries `ElctrncSeqNb`,
`CreDtTm` and entries and adds lines only: it stores no balances and changes no
statement balance. An MT940 statement carries `:28C:` statement number with an
optional sequence number, `:60F:` opening balance, `:61:` statement lines and
`:62F:` closing balance. Each `:61:` line supplies a value date, optional entry
date, C, D, RC or RD mark, optional funds code, comma decimal amount,
transaction type and the customer and optional `//` bank reference. Its `:86:`
information field supplies free or structured remittance text, the structured
creditor reference and return reason, and original entry and end to end
references when present. XML and MT940 record a structured creditor reference
separately from free text, and a returned entry carries its return reason code
and original entry and end to end references. An unknown XML namespace or
unknown statement shape returns `422 file_format_unknown` at `/file`, and a
missing or malformed element or field returns `422 file_malformed` at `/file`
naming that element or field.

A file above the configured statement upload limit returns `413` and stores
nothing. Each bank account loads statements in sequence from 1. An already loaded file
returns `409 statement_already_loaded`; a statement skipped or repeated sequence
returns `422 sequence_gap` at `/sequence_no`; an opening balance that differs
from the previous closing balance returns `422 opening_balance_mismatch` at
`/opening_balance`; a repeated entry reference in one file returns
`422 duplicate_entry_reference` at `/lines`; and statement lines that do not sum
from opening to closing return `422 statement_total_mismatch` at
`/closing_balance` without storing a row. A line is deduplicated against the
statement by `bank_account`, `sequence_no` and `entry_reference`, whichever file
arrives first. A batch entry with two or more itemised transactions is split
into item lines under the batch line, each naming it in
`batch_entry_reference`, and totals count the batch amount once. Read a loaded
bank file and its lines with `GET /api/v1/bank-statements/BS-1`.

A treasury officer matches one statement line to one or several unmatched cash
lines on the same bank account with
`POST /api/v1/bank-statement-lines/{line}/match` and a `ledger_lines` body.
The signed amounts of the cash lines must sum to the statement line amount;
otherwise the answer is `422 match_amount_mismatch` at `/ledger_lines`. A
statement line or cash line that already has a live match returns `409` with
`line_already_matched`, and a line inside an approved reconciliation returns
`409` with `reconciliation_locked`. The response carries the statement line as
`matched` with its `ledger_lines`. A statement line with no cash line stays
`unexplained` and creates no receipt.

Remove a live match with `DELETE /api/v1/bank-statement-lines/{line}/match`.
The match rows stay as history, the removal is appended, and the line returns
to `unexplained`. Mark an unmatched line as an explained difference with
`POST /api/v1/bank-statement-lines/{line}/explanation` and a `reason` body; the
line then reads `explained` with its `explained_reason`. A matched line cannot
be explained, and an approved reconciliation locks matching and explanation in
its range.

## Bank reconciliation approval

A treasury officer with `reconcile_bank` opens a statement with
`POST /api/v1/bank-reconciliations` and a body such as
`{"bank_account":"collections","from_on":"2026-02-16","to_on":"2026-02-22"}`.
The range includes both dates. A missing day or sequence number returns
`409 statement_sequence_incomplete`. Only booked statements supply balances.

Use `GET /api/v1/bank-reconciliations/BR-7` to check the matched items and
explained differences. The unexplained amount is the last bank closing
balance minus the cash ledger balance through the end date minus the signed
explained differences. Matching or explaining an entry moves the statement
from `open` to `reconciling`.

Use the returned `request_reference` and `request_revision` to submit, for
example `POST /api/v1/accounting-requests/AR-7/submission` with `{"revision":1}`.
An absolute difference above the pack tolerance returns
`409 unexplained_difference`. A different officer reviews the submitted
evidence and posts `{"revision":2,"decision":"approve"}` to
`/api/v1/accounting-requests/AR-7/decision`. The maker gets
`403 maker_is_approver`. If the evidence changes, send the request back
with `send_back` and a reason so the maker can reconcile and resubmit.
Approval moves the statement to `approved_locked`. Attempts to change
matches, explanations or bank references in the range return
`409 reconciliation_locked`. The accounting period stays open.

## Register data quality

Any authenticated principal can export anonymous counts with
`GET /api/v1/register/quality`. Run `civiclevy register-quality` with the service's
`DATABASE_URL` and `CIVICLEVY_PROTECTED_KEY` for the same JSON on a migrated database.
The report covers active, dormant and suspended taxpayers in reference order.
The pack sets `qualityRecordCap` (500 in the example). When `truncated` is true,
counts and duplicate groups cover only the `examined` records.

Counts group findings by dimension and field. Missing names, contact channels
and addresses have medium severity. Missing active TINs, invalid TINs and
duplicate groups have high severity. Each repeated TIN, normalised identity
number, case-folded email or shared company number counts once per group.

Makers, checkers, supervisors and auditors can append `?details=true` to see
taxpayer references. This audited request restricts the scan to the assigned
active office before applying the cap. The report omits empty findings.

## Anonymous register statistics

Any authenticated principal can use `GET /api/v1/register/statistics`. With
`DATABASE_URL` pointing at a migrated database, run `civiclevy register-statistics`
for the same JSON on standard output. Both read the latest complete register-wide snapshot.
The UTC `cutoff` dates every total. The server refreshes on startup and every
quarter of `scheduling.statisticsMaxAgeMinutes` (15 minutes in the reference
pack) on a separate pool with two connections. A failed refresh leaves the
previous version available until its age reaches the configured limit
(60 minutes). Without a fresh snapshot the API returns 503 and the command
exits with status 1 and empty standard output. Neither runs a live scan.

Each taxpayer counts once in the totals and in each breakdown by latest size
segment, primary ISIC activity, residence status, gender and age band.
`by_gender` uses the pack's gender codes. `by_age_band` groups completed years
on the UTC cutoff date using the pack's inclusive `ageBandStarts`. For example,
`35-44` includes the 35th birthday and `65+` is the final reference band.
Organisations count as `unknown` in both demographic breakdowns. Invalid,
future or implausibly old birth dates also count as `unknown` for age.
Each distinct active,
suspended or closed tax type counts once per taxpayer, so type totals may
overlap. Missing or unrecognised categories appear under `unknown`. Omitted
statuses have count zero.

The TADAT POA 1 section reports active taxpayers over all verified taxpayers,
with quarantine counted separately. Duplicate clearance counts candidates
resolved as distinct over all distinct and confirmed decisions. Open candidates
are separate. Third-party matches count passed checks over passed and failed
checks. Each rate includes the numerator, denominator and percentage. A zero
denominator gives a null percentage.

## Office printing

Makers, checkers and supervisors list pending letters in their active office with
`GET /api/v1/print-queue`. Download each tagged PDF by appending its `reference`
to that path. Downloads leave the queue unchanged. After printing, POST
`{"batch_reference":"run-a"}` to `/api/v1/print-queue/{reference}/printed`.
The letter leaves the pending list and the first batch stays on record even
if another officer repeats the command. An out-of-office reference returns 404.

## Suspense queue

When cleared evidence identifies no account, Accounting debits the bank's cash
account, credits suspense and publishes `payment_held_in_suspense` v1 with the
payment and suspense references. The receipt and unallocated item retain the
bank value date and any optional `payer_text`. Each item shows the reason the
ledger held it, such as `account_unknown`, `fx_rate_missing` or
`channel_not_in_effect` when an untargeted payment arrived on a channel outside
its dates. Replaying the payment creates no second item.

Officers with `read_account` and an assigned office can read the shared queue.
`GET /api/v1/suspense-items` returns up to 100 unallocated items, oldest bank
value date first. Pass the last `suspense_reference` as `?after=SUS-1` for the
next page. Use `GET /api/v1/suspense-items/SUS-1` for one item.
The daily `suspense_ageing` job sets `alerted_at` once when the pack-local
date is more than `accounting.suspense.alertAfterDays` days after the value
date. With the illustrative 30-day setting, a 1 March receipt first qualifies
on 1 April. An alert leaves the item unallocated.

## Suspense clearance

An accounting officer names the taxpayer account that receives an unallocated
item with `POST /api/v1/suspense-items/SUS-1/clearances`, for example
`{"account_reference":"ACC-1"}`. The route saves a private draft at the item's
amount. To replace a draft or correct a returned clearance, include
`request_reference` and the current `revision`.

Submit the saved request through the shared submission route. Submission
returns `409 suspense_not_unallocated` when the item is not unallocated,
including while another clearance is pending, and returns `422 account_unknown`
at `/account_reference` when the account is not in the maker's office.
A successful submission moves the item to `clearance_pending` and assigns the
SC voucher number.

A different officer approves the request. Completion debits suspense and
credits taxpayer credit with the item's bank value date, creates the credit,
allocates it and publishes `suspense_cleared`. The item becomes `cleared` and
the receipt becomes `applied`. Rejection or cancellation returns the item to
`unallocated`. Returning money to its sender is not built; it needs payout
details that only Payments will have.

## Simulated Audit and Appeals

A `service` principal can `POST /api/v1/simulated-audit/messages` when
`CIVICLEVY_AUDIT_MODE=simulated`. Any other mode, including an unset value,
returns `403 simulated_sender_disabled`.

```json
{
  "message": "dispute_hold_placed",
  "hold_reference": "D-14",
  "liability_reference": "LIAB-1",
  "amount": "35000.00",
  "effective_at": "2026-12-12T10:00:00Z"
}
```

A `201` response gives the outbox `event_id`. Accounting consumes the
event asynchronously. An unknown liability produces `instruction_refused`
with reason `liability_unknown`. To end the hold, send `dispute_hold_lifted`
with the same references and amount and set `effective_at` to the exclusive
end instant. The pack determines which charges and collection the hold stops.

For example, disputing 35,000.00 of 50,000.00 leaves 15,000.00 collectable
when the hold stops collection. An ordinary payment of 20,000.00 clears
that part and leaves 5,000.00 as credit. A payment earmarked for this
liability or its period can reach the disputed part when the pack allows it.

## Simulated Payments

Only a `service` principal can `POST /api/v1/simulated-payments/messages`.
Enable it with `CIVICLEVY_PAYMENTS_MODE=simulated`. An unset or different
mode returns `403 simulated_sender_disabled`. A message whose sender family is
already `real` answers `403 family_switched` and appends nothing. The sender
accepts clearance evidence, problem reports, refund instructions and plan
instructions. It does not capture or post money.

```json
{
  "message": "payment_cleared",
  "payment_reference": "PAY-12",
  "amount": "125.25",
  "currency": "example",
  "value_date": "2026-12-12",
  "channel": "bank_transfer",
  "bank_account": "collections",
  "payer_text": "Example remittance",
  "target": {"registration_reference": "CLREG-0000000000000001", "tax_type": "vat"}
}
```

Omit `target` for unidentified payments. A target may specify a registration
and tax type together, `liability_reference`, a period (`period_start` and
`period_end` beside the registration and tax type), `plan_reference` or `purpose`.
When `accounting.allocation.earmarking` is true, a liability or period target
clears first in component order, then the rest follows the ordinary policy. A
target the ledger cannot find still applies to the account and records
`earmark_not_found` on the receipt.
A `plan_reference` that names an active plan on the account spends that
plan's instalments in due order, the interest and capital of each together by
the component order, and records `earmark_applied`. Whenever an instalment's
interest clears, the same journal moves that amount from deferred plan
interest to interest revenue. A plan that is not active is treated as a target
the ledger cannot find.
When the payment settles the plan's last instalment, the same transaction
marks the plan settled, lifts its hold and publishes `plan_settled`, and the
balance answer stops reporting `active_plan`.
An `advance` purpose also names a period and waits as earmarked credit for
that period's assessment instead of clearing other debt.
A `non_tax` purpose requires `revenue_code` from `payments.revenueCodes` and
posts a general-ledger receipt with no taxpayer account. An unknown revenue
code returns `instruction_refused` with `revenue_code_unknown`.
Use a positive decimal string and the bank's value date. Excess precision
returns `422 amount_scale_invalid` at `/amount`. Unknown messages return
`422 message_unknown` at `/message`.

For a foreign receipt, supply the original `currency` and `amount`. The optional
`settled_amount` is a positive decimal in the pack currency. Both amounts use
pack precision. Accounting looks up only the rate for `value_date` in
`accounting.fx.rates` and rounds the translation once using pack rounding.
It posts a separate `fx_difference` when the absolute difference exceeds
`accounting.fx.tolerance`. The credit stays at the translated amount.
Without a quote, Accounting holds the settled amount in suspense. If the
settlement is also absent, it publishes `instruction_refused` with
`fx_rate_missing`. Excess settlement precision returns
`422 amount_scale_invalid` at `/settled_amount`.

A Filing handoff with `refund_verify_hold` set places a verification hold on
each credit it creates. The credit can still pay the taxpayer's own debt.
A refund reservation returns `refund_hold_active` until Payments sends
`refund_hold_released` for that credit. Repeating the release has no effect.

Supply the fields for each message alongside `message`.
The sender supplies the source and v1 schema markers shown in the
[Accounting catalogue](asyncapi-accounting.yaml). Use decimal strings for
all amounts and ISO calendar dates for instalments.

| Message | Fields |
| --- | --- |
| `refund_reservation_requested` | `refund_reference`, `account_reference`, `amount` |
| `refund_reservation_reduced` | `refund_reference`, `amount` |
| `refund_hold_released` | `credit_reference` |
| `refund_cancelled`, `refund_failed`, `refund_recalled` | `refund_reference` |
| `refund_approved` | `refund_reference`, `amount` |
| `refund_disbursed` | `refund_reference`, `amount`, `bank_account` |
| `refund_agency_offset` | `refund_reference`, `agency_code`, `agency_claim_reference`, `amount` |
| `refund_interest_due` | `refund_reference`, `days_of_delay` |
| `payment_problem_reported` | `payment_reference`, `class`, `source_party`, and `statement_line_reference` on version 2 |
| `tourist_refund_reversed` | `payment_reference`, `amount` |
| `verification_deposit_reversed` | `payment_reference`, `amount` |
| `tourist_refund_paid` | `claim_reference`, `amount`, `bank_account` |
| `verification_deposit_paid` | `deposit_reference`, `amount`, `bank_account` |
| `plan_activated` | `plan_reference`, `account_reference`, `covered_liabilities`, `instalments` |
| `plan_terminated` | `plan_reference` and optional `penalty` |

```json
{
  "message": "plan_activated",
  "plan_reference": "PLAN-1",
  "account_reference": "ACC-1",
  "covered_liabilities": [{"liability_reference": "LIA-1", "amount": "10.00"}],
  "instalments": [{"number": 1, "due_date": "2027-01-01", "capital": "10.00", "interest": "0.00"}]
}
```

`plan_terminated` unwinds an active plan in one journal. The unpaid capital
and interest of every instalment are reversed, one liability for the total
unpaid capital falls due that day, and the optional `penalty` posts on it as a
penalty. The plan hold is lifted, so statutory charges run on that liability.
Accounting answers with `plan_unwound`, or refuses with `plan_unknown` or
`plan_not_active`.

A `201` response includes the `event_id` from the Payments outbox. Reuse
the optional `Idempotency-Key` with the same body to replay that response.
Delivery to Accounting happens separately.

## Payment due-date extensions

A taxpayer, an agent with a current `request_extension` mandate for the tax
type, or an accounting officer in the account office can send
`POST /api/v1/liabilities/LIAB-1/payment-extensions` with an optional
`Idempotency-Key` and the next sequence number.

```json
{"sequence":1,"reason":"Awaiting a remittance"}
```

The response contains a submitted `payment_extension` request at revision 2.
Its payload shows `previous_due_on`, the proposed `due_on` and the percentage
of the tax period. A supervisor uses the accounting request decision route.
Only final approval appends the payment date. The statutory and filing dates
stay unchanged. To correct a returned request, include its `request_reference`
and current `revision` with the corrected reason on the same route.

In the illustrative Example pack, `accounting.extensions` allows two grants.
For a monthly liability due on 25 March, 100% moves payment to 25 April.
The next 50% adds 15 days, to 10 May. Whole months clamp to the last day
of a shorter month. A fractional month uses the actual days to the next
monthly anniversary, rounding a partial day up. A non-calendar period
uses its actual day count.

A second open request returns `409 extension_already_open`. Rejection
frees that sequence. After two grants the response is
`409 extension_limit_reached`. With no outstanding amount it is
`409 liability_settled`. A blank reason returns `422 reason_required`.

## Problem payments

An accounting officer reports a problem against a receipt in their office with
`POST /api/v1/receipts/RCT-8/problem-reports` and a body such as
`{"class":"fraudulent","source_party":"taxpayer"}`. Use `dishonoured`,
`unclaimed`, `written_back` or `fraudulent` and identify either `authority` or
`taxpayer` as the source party. Invalid values return 422 with `class_unknown`
at `/class` or `source_party_required` at `/source_party`. A reversed receipt
returns 409 with `receipt_already_reversed`.

The response gives the `problem_reference` and revision. A Payments report
uses the original `payment_reference` to find the receipt. Repeated delivery
of the same class and source party for that payment opens one report. A
version 2 report names a bank statement line. When the pack enables bank
return verification, a matching return line on the receipt's bank account
with a return reason and the receipt's amount, or the total of receipts
sharing its bank entry reference, verifies the report by the system and
reverses the receipt at once. Otherwise the report waits for a second officer.

Read the report with `GET /api/v1/problem-payments/PP-7`. A different officer
can post `{"revision":1,"decision":"verify"}` to
`/api/v1/problem-payments/PP-7/verification` or close it there with
`{"revision":1,"decision":"close","reason":"Bank confirmed clearance."}`.
The reporter receives 403 with `reporter_is_verifier` for either decision.
Both writes accept an optional `Idempotency-Key`.

When the source is `taxpayer` and the class is `dishonoured` or `fraudulent`,
verification moves the report through `verified` to `reversed` at revision 3.
The receipt becomes `reversed`. One journal releases its allocations and
reverses the payment. Each affected liability keeps its due date, and
Accounting queues recalculation from that date and publishes `payment_reversed`.
Amounts already refunded or set off remain as account debits. Verifying
another report against that receipt returns 409 with `receipt_already_reversed`.

That journal also posts a `dishonour_penalty` fee once per receipt, due on
the reversal day. The dated `accounting.problemPayments` band for that day
applies to the whole payment. The illustrative pack charges 2% with a 25.00
floor, capped at the payment. The event includes the fee in `penalty_amount`.
Authority reports and unclaimed instruments incur no fee or reversal.

Use the same endpoint with the current revision to close a reversed report,
a verified unclaimed instrument or a verified authority dishonour or fraud.
Closure leaves balances unchanged. Include a reason and, for unclaimed
instruments, custody evidence. For example, send
`{"revision":2,"decision":"close","reason":"Held in custody","evidence":"Custody-8"}`.
For fraud, supply the referral outcome in `evidence`. Missing evidence for
either class returns 422 with `evidence_required` at `/evidence`.
After verification, fraud keeps `audit_referral` set until a different officer
records the outcome. The verifier receives 403 with `verifier_is_closer`.
The report retains the verifier in `decided_by` and records the officer who
closed it in `closed_by` after verification or reversal.

## General ledger vouchers

An accounting officer can save a private draft with
`POST /api/v1/ledger-vouchers`. This illustrative receipt credits revenue
and debits the collection account.

```json
{
  "type": "receipt",
  "lines": [
    {"ledger_account": "4100", "side": "credit", "amount": "10.00"},
    {"ledger_account": "1010", "side": "debit", "amount": "10.00"}
  ]
}
```

The response includes the request reference, revision and debit total.
Use the same route with `request_reference`, `revision` and the replacement
payload to edit a draft or returned voucher. Use a new `Idempotency-Key` for
each change. The shared accounting routes below handle review and submission.
In the demo, use `accounting-a` to draft and submit, then
`accounting-supervisor-a` to approve. The maker sees debits first on detail reads, including after completion.

The example pack assigns TV to transfers, RV to receipts and PV to payments.
A receipt requires a cash debit and a payment requires a cash credit.
A transfer can avoid cash or move it between two distinct cash accounts.
Cash accounts come from the pack's bank catalogue. Other accounts must
allow manual posting. The first submission fixes the number series.

Submission returns `422` for unequal totals (`journal_unbalanced` at `/lines`)
or incorrect cash direction (`voucher_type_mismatch` at `/type`). An invalid
account returns `account_not_leaf`, `account_is_taxpayer_level` or
`account_not_manual` at the affected line, for example `/lines/0/ledger_account`.
Final approval posts the approved lines and voucher number together on the
general chain.

## Accounting requests

Each journal kind supplies its own draft form. The shared routes do not create
drafts. Only the maker can read, edit, submit or cancel a draft. A cancelled
draft remains private. Officers with `read_account` can see pending requests
in their active office. Taxpayer work follows the registration's current office.

Use `GET /api/v1/accounting-work` to list up to 100 open items, newest first.
Pass the last item's numeric ID as `?before=7` for the next page. Read
`GET /api/v1/accounting-requests/AR-7` to see the kind's payload and revision.

Bank reconciliations use `reconcile_bank`. Other journals require
`make_accounting_request` and the kind's permission. Send `{"revision":1}`
to `POST /api/v1/accounting-requests/AR-7/submission` or
`POST /api/v1/accounting-requests/AR-7/cancellation`. Use the optional
`Idempotency-Key` to replay the response. Submission validates the saved
draft. Success returns the updated summary and increments the revision.
The first successful submission assigns a `voucher_number`, also shown on
detail and work queue reads. For example, `26AD000001` is the first AD voucher
in the fiscal year ending in 2026. The pack sets the type by request kind and
the fiscal year start month. The submission date uses the pack's time zone.
Failed submissions consume no number. Resubmission keeps the original number.

After `409 revision_conflict`, read the current revision before retrying.
Cancelling a pending request returns `409 invalid_state`.

A taxpayer has at most one open root request of a locking kind. Submitting
another locking request while one is open returns `409 journal_lock_active`
and names the open request; the pack's `accounting.locks` lists the kinds
covered. A system-spawned child request does not count. Automatic postings,
such as payments and charges, are never blocked by the lock. The credit sweep
skips a taxpayer who holds it and counts the skip for its next run. The account
read and consolidated balance report `journal_lock_held` and
`journal_lock_request`.

Submission pins the amount and approval levels from `accounting.approvals`.
An officer with `approve_accounting_request` and the next required role sends
`{"revision":2,"decision":"approve"}` to
`POST /api/v1/accounting-requests/AR-7/decision`. The maker receives
`403 maker_is_approver`, a missing level returns `403 approval_level_missing`
and a repeat signer receives `409 already_voted`. Use the same
`Idempotency-Key` for retries. A partial approval leaves the request
`pending_approval`. The last approval and posting commit together as
`completed`. If posting fails, the revision and votes remain unchanged.

For `reject` or `send_back`, include a nonblank `reason`. Otherwise the
response is `422 reason_required` at `/reason`. Rejection ends the request.
A returned request appears as `sent_back` in the maker's queue with the
reason. The maker can cancel it or correct and resubmit the same request.
Resubmission validates the corrected payload and pins a fresh schedule.

### Penalty journals

An accounting officer can impose a penalty on an existing liability with
`POST /api/v1/liabilities/LIAB-42/penalties`. To charge the account directly,
use its reference in the same path, for example
`POST /api/v1/liabilities/ACC-1/penalties`. Approval then opens a separate
penalty liability due on the local posting day.

This illustrative late-registration draft is at the reference pack cap.

```json
{
  "penalty_kind": "late_registration",
  "basis": "0.00",
  "amount": "500.00",
  "evidence_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

Save corrections on the same target with `request_reference` and `revision`.
Submit through the shared submission route for a P1 voucher. Supply the tax
basis and the proposed amount as decimals in ledger currency. A fixed cap
allows a zero basis. For `underpayment` the illustrative cap is the full tax
basis, so a basis of `499.99` cannot support a charge of `500.00`.
The officer determines the amount for both kinds.

| Submission error (422) | Pointer | Correction |
| --- | --- | --- |
| `penalty_kind_unknown` | `/penalty_kind` | Choose a kind from `accounting.penalties`. |
| `amount_above_cap` | `/amount` | Check the basis and keep the amount within the pack cap. |
| `evidence_required` | `/evidence_sha256` | Supply the 64-digit hexadecimal SHA-256 hash of the evidence. |

A different officer approves the request. Approval posts the penalty under
`LRPEN`, records the basis and charge, and queues a notice for the owner.
The notice includes the liability, component, dates and amount.

### Waiver journals

An accounting officer can save a private waiver draft with
`POST /api/v1/liabilities/LIAB-42/waivers`. For example, to waive 80% of
an open late-payment penalty, send `{"component":"LPPEN","share":"0.8"}`.
For a fixed amount, send `{"component":"INTRES","amount":"20.00"}`.

Choose one penalty (`LFPEN`, `LPPEN`, `LRPEN`) or interest component
(`INTRES`, `RPPIN`). Use exactly one positive amount or decimal share.
A share can have up to nine fractional digits and cannot exceed one.
Saving the draft records the component's `open_amount` and fixes the
waiver amount using the pack's rounding rule. To recalculate or correct
the draft, post the full form to the same liability with the
`request_reference` and current `revision`.

Submit through the shared submission route for a P2 voucher. Submission
returns 422 with `component_not_waivable` at `/component` for tax or other
ineligible components. Submission and final approval both return 422 with
`waiver_above_open` at `/amount` if the waiver exceeds the open balance.
A failed final vote leaves the request pending.

For a penalty of 5,000.00, the example above credits the receivable by
4,000.00 on approval and debits remission expense by the same amount.
The original penalty and waiver appear as separate entries, leaving
1,000.00 outstanding.

### Write-off journals

An accounting officer can save a private write-off draft with
`POST /api/v1/liabilities/LIAB-42/write-offs`. Send the pack tier, for
example `{"tier":"W1"}`. Saving records the liability's open amount and
fixes the draft amount; to replace the draft post the full form with
`request_reference` and the current `revision`.

Submit through the shared submission route. Submission returns 422 with
`tier_unknown` at `/tier` for a tier outside `accounting.writeOffs`, and
422 with `nothing_to_write_off` at `/liability` when the liability has no
open amount. A liability under an active hold returns 409
`liability_under_hold`. Each tier carries its own approval chain, so a
tier whose chain needs more than one level stays pending until the next
level approves.

On completion the request posts kind `write_off` for the open amount,
debits write-off expense and credits the receivable. Collectable arrears
leave the amount. A tier that does not extinguish the legal debt keeps it
visible on the account and consolidated statements under `written_off`.

### Reinstating written-off debt

An accounting officer sends `{}` to
`POST /api/v1/write-offs/WO-1/reinstatements` to save a private
`reinstatement` draft. The write-off supplies the amount, components and
tier. To replace the draft, send its `request_reference` and `revision`
to the same route.

Submit the draft through the shared submission route. The original tier
determines the voucher series and approval chain. Submission and final
approval return 409 with `write_off_extinguished` for extinguished debt or
`write_off_already_reinstated` for a write-off already restored. The
general journal reversal route cannot reverse a write-off.

Final approval posts one `write_off_reinstatement` linked to the original
entry. For example, a W2 write-off of 12,000.00 returns 12,000.00 to
collectable arrears on the original liability with its original due date.
The amount leaves the statement's `written_off` section. Interest and
late-payment penalties exclude the interval from the write-off day up to
the day of reinstatement unless the pack enables
`accounting.writeOffs.accrueDuringWriteOff`.

### Credit reallocation journals

An accounting officer can save a private credit reallocation draft with
`POST /api/v1/taxpayer-accounts/ACC-1/credit-reallocations`. The draft moves
unspent, unreserved credit from this account to another period or to another
account of the same taxpayer. This illustrative example moves 500.00 to the
February period of the same account.

```json
{
  "amount": "500.00",
  "target_period_start": "2026-02-01",
  "target_period_end": "2026-03-01"
}
```

Omit `target_account` to stay on the same account, or supply the reference of
another existing account of the same taxpayer. Supply both target period dates
or neither. To replace a draft or correct a returned request, include the
draft's `request_reference` and current `revision`. Submit through the shared
submission route for a CJ voucher.

Submission returns 422 with one of these errors.

| Reason | Pointer | Correction |
| --- | --- | --- |
| `credit_insufficient` | `/amount` | Reduce the amount to the account's unspent credit. |
| `target_other_taxpayer` | `/target_account` | Choose an account of the same taxpayer or omit the field. |
| `invalid` | `/amount`, `/target_account`, `/target_period_start` or `/target_period_end` | Correct the named field. |

When the account's credit is reserved, the answer is 409 `credit_reserved`.
Final approval rechecks the credit and target, posts kind `reallocation` from
the giving credit to a new generated credit at the target, and allocates that
credit to the target only. A later sweep skips generated credit.

### Adjustment journals

An accounting officer can save a private draft with
`POST /api/v1/taxpayer-accounts/ACC-1/adjustments`. This illustrative
example uses the reference pack's `correction` reason and a sample hash.

```json
{
  "reason_code": "correction",
  "evidence_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "lines": [
    {"ledger_account": "1100", "side": "debit", "amount": "10.00", "liability_reference": "LIAB-42"},
    {"ledger_account": "4100", "side": "credit", "amount": "10.00"}
  ]
}
```

A successful save returns the request summary. To replace a draft or correct
a returned request, post the full form to the same account with its
`request_reference` and current `revision`. Submit through the shared
submission route. The debit total determines the approval band.

Each amount must be positive and fit the pack scale. On a taxpayer leaf,
name exactly one liability or credit already recorded on this account using
`liability_reference` or `credit_reference`. Omit both on a general leaf.
Submission returns 422 for these errors.

| Reason | Pointer | Correction |
| --- | --- | --- |
| `journal_unbalanced` | `/lines` | Make the debit and credit totals equal. |
| `account_not_manual` | `/lines/0/ledger_account` | Choose an active leaf open to manual posting. Cash and suspense are always closed. The index identifies the line. |
| `evidence_required` | `/evidence_sha256` | Supply the document's 64-digit hexadecimal SHA-256 hash. |
| `reason_code_unknown` | `/reason_code` | Choose a code from `accounting.adjustmentReasons`. |

Final approval rechecks the lines before posting. Once period totals include
the journal, filter the ledger inquiry by `voucher_number` to read the AD
voucher, reason code and evidence hash in the account's current office.
Earlier votes stay on record and do not count toward the new approval.
Each officer can vote only once on the request.

### Reversal journals

An accounting officer can save a private draft to reverse one entry of a
posted journal with
`POST /api/v1/journals/JRN-000001/reversals`:

```json
{"business_reference": "AR-7"}
```

To replace a draft or correct a returned request, include its
`request_reference` and current `revision` with the full form. Submit through
the shared submission route. Submission returns 422 for a business reference
not in the journal (`entry_unknown` at `/business_reference`) or a kind that
Accounting does not mark officer-reversible, including another reversal
(`kind_not_reversible` at `/business_reference`). Submission returns 409 with
`entry_already_reversed` when the entry has already been reversed. Entries
owned by another source, such as an assessment or a payment, are reversed by
their source.

Final approval posts the paired reversal kind under an RJ voucher, with lines
opposite to the original entry and the original effective day. Allocations
that depended on the reversed entry are released and affected liabilities are
queued for recalculation.

### Revenue budgets

An accounting officer can draft a budget with `POST /api/v1/revenue-budgets`.
The illustrative pack starts its fiscal year in April. Fiscal year 2026 runs
from April 2025 through March 2026. The request amount is the sum of the lines.

```json
{
  "fiscal_year": 2026,
  "lines": [
    {"month":"2025-04","tax_type":"vat","ledger_account":"4100","office":"A","amount":"12.34"}
  ]
}
```

Use the returned `request_reference` and `revision` with the submission and
decision routes above. To correct a draft or returned request, include both
fields in a new POST with all lines. Use a fresh `Idempotency-Key` for each
change. Each combination of month, tax type, account and office occurs once.
Submission rejects an expense account with `422 account_not_revenue` at
`/lines/0/ledger_account` and an out-of-year month with `422 month_outside_year`
at `/lines/0/month` for the first line.

After final approval, officers in the originating office can read
`GET /api/v1/revenue-budgets/AR-8` using the approved request reference.
The response includes the version, lines, voucher and approving officers.
To revise version 1, submit a new draft with `"replaces_version": 1`, the
same fiscal year and the full replacement lines. Omit the old request
reference and revision. Approval makes version 2 current. Version 1 stays
readable as `superseded` at its original URL. Submission and final approval
return `409 budget_version_stale` if the base has changed. Review the current
version before proposing another revision.

### Budget execution

Officers in the originating office can read
`GET /api/v1/budget-execution?fiscal_year=2026&through_month=2026-02`.
Use the fiscal ending year and an inclusive calendar month. The report names
the current approved `budget_version`. A year without approval returns
`409 budget_not_approved` at `/fiscal_year`. A month outside that year returns
`422 month_outside_year` at `/through_month`.

Each line compares the approved monthly amount with net accrued revenue and
cash allocated to that tax and account in the posting month. The current
registration supplies the revenue office. Parent accounts include their
descendants. Unallocated receipts and noncash credits do not count as cash.
Both figures stop at `complete_through_journal`, the last journal counted
through the chosen month. The reference is empty before the first such journal.

Subtract each actual from the budget. For a budget of 100,000.00, accrual of
90,000.00 and cash of 70,000.00, the variances are 10,000.00 and 30,000.00.
If all that cash settled the reported revenue, `recognised_not_collected` is
20,000.00. The reconciliation counts each underlying account only once.
Subtract `recognised_not_collected` from accrued revenue and add
`cash_for_earlier_periods` to get cash collected. This last figure covers
collections for revenue recognised before the months covered by the lines.

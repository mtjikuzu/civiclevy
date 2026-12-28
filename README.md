# CivicLevy

CivicLevy is an open-source taxpayer registry and tax administration core that a revenue authority can configure for its own country.
It is a single Go service backed by PostgreSQL, with a documented HTTP API, aimed at revenue authorities, public-sector engineering teams and integrators who need a registry they can inspect, run and adapt.

It answers three questions about a party: who has been verified, which activities they may undertake today, and what evidence supports that answer.
One permanent TIN doubles as the trader identifier for customs and excise.

CivicLevy is in early development and is not ready for live data.
The only country pack shipped is the fictional Republic of Example, so nothing here claims to describe a real country's law.

## What it does today

- **Registration.** Applicants and makers can [check an identity](api/guide.md#checking-an-identity-before-submission) without reserving it. Submission screens for duplicates. Reviewers resolve matches and can escalate applications for senior approval. Approval issues one permanent TIN.
- **Limited customs pass.** Non-resident and occasional traders get a time-limited pass without a domestic registration, which can be used, revoked or converted into a full registration.
- **Tax types.** Taxpayers request, activate, cancel and withdraw tax-type registrations, with eligibility rules evaluated from the country pack.
- **Maintenance.** Profile amendments, document replacement, segmentation and effective permissions, each with revision checks and history.
- **Filing and returns.** [File a return](api/guide.md#filing-a-return) against a dated obligation, validate a draft, obtain a signed receipt and track assessment and posting. Agents can submit batches and intake officers can record paper receipts.
- **Accounting ledger.** A double-entry ledger posts Filing's assessed liabilities and keeps one set of rows for the taxpayer and revenue views. It allocates payments, charges interest and late-payment penalties, supports bank reconciliation, a suspense queue and approved adjustment, waiver and write-off journals, and closes accounting periods with financial statements. Payment evidence comes from a simulated Payments sender until a real Payments module exists.
- **Suspension and closure.** Clearance uses dated balances read from the Accounting ledger. Deregistration waits for tax that is posted but not yet due, while suspension and office transfer show it without blocking. A future suspension rechecks clearance on its start date. A closure refund needs settlement confirmation, not just delivery of the refund task.
- **Office transfers.** [Handover](api/guide.md#handing-over-and-accepting-a-transfer) gives the destination access to the dossier. Only acceptance moves the home office. The daily run also opens promotion transfers and processes dormancy and deregistration.
- **Structures and ownership.** Parent and branch structures, memberships, mandates and representative agents, and declared and effective beneficial ownership with an export.
- **Migration screening.** [Screen legacy batches](api/guide.md#screen-quarantine-and-release), correct and release quarantined records, and rank leads for unregistered operators.
- **Integrity and audit.** Maker-checker separation of duties, office scoping, idempotent writes, RFC 9457 problem responses, and an append-only history. Nothing is silently deleted.

The [OpenAPI contract](api/openapi.yaml) and [guide](api/guide.md) describe the HTTP API.
The [Registry event catalogue](api/asyncapi.yaml) links outbox events, destination instructions and tasks to their logical channels and JSON Schemas. See [message identifiers and duplicate rules](docs/registry-identifiers.md) for replay behavior.

## Design

- **Country pack, not country code.** TIN format and check digit, identity documents, legal forms, tax types, thresholds, activity codes, languages and address format are configuration, validated and checksummed at startup.
- **Integration through ports.** Civil registry, company registry, bank account check, customs system and risk engine are interfaces with stub adapters.
- **Register integrity.** Lifecycle states are explicit state machines, and every change is kept in the history.
- **Stack.** One Go service using standard-library HTTP and PostgreSQL 18, with separate command-line tools for field capture, migration and offline verification.

Architecture and contributor rules are in [`ARCHITECTURE.md`](ARCHITECTURE.md). The build specification is [`specs/registry-build-pack.md`](specs/registry-build-pack.md), and the product requirements are under [`specs/`](specs/).

## Try the demo

One command starts PostgreSQL and CivicLevy in Docker, then walks a fictional taxpayer through the real HTTP API. You need Docker with the compose plugin and `make`. Nothing else is installed on your machine.

```sh
make demo
```

The first run builds the image, which downloads the base images and the Go modules and takes a few minutes. The walkthrough then prints nine steps in plain language, each with the key fields the service answered:

1. Check the service is ready and name the country pack (the fictional Republic of Example).
2. Register a taxpayer (a synthetic applicant) and approve the registration, which issues a permanent TIN.
3. Activate VAT, requested by the taxpayer and approved by an independent checker.
4. Move the demo clock from 15 December 2026 to 5 January 2027, so the first VAT period has closed, and run the daily work that opens it for filing.
5. File the VAT return and receive a signed receipt. Accounting posts the liability.
6. Read the ledger balance: the tax is posted and not yet due.
7. Record a payment through the simulated Payments sender and read the settled balance.
8. Propose and approve closing the registration. The registry reads the ledger balance before it clears the closure.
9. Look the TIN up anonymously, as anyone could: it is now deregistered.

It exits non-zero, and the service log is printed, if any step fails. When it succeeds the service keeps running on `http://localhost:8080`, so you can send your own requests with the synthetic tokens in the [API guide](api/guide.md#running-the-documented-surface). `make demo-down` stops it and deletes its data. Run `make demo` again for a clean start: the walkthrough registers the same fictional person each time, so it needs an empty database. Set `CIVICLEVY_DEMO_PORT` to use another port.

The demo is for local evaluation only. Its compose file switches on things that must never be on for real data:

- Synthetic principals: a request header chooses which fictional officer you are, with no password.
- A demonstration clock the walkthrough moves forward, so a month of VAT takes seconds. The service refuses to start with it unless synthetic principals are also on.
- The simulated Payments sender, and a stand-in virus scanner that reports every upload clean. ClamAV is not part of the demo image.
- PostgreSQL with no password and its data in memory. The database has no published port, and the service is published on the loopback interface only.

None of these is on by default anywhere else, and the compose file holds no secrets. The demo image is built from [`demo/Dockerfile`](demo/Dockerfile) and started from [`demo/compose.yaml`](demo/compose.yaml). The walkthrough lives in [`internal/demo`](internal/demo), and CI runs it against the service on every change.

To keep a copy running for others to try, with a rate-limiting proxy, resource caps and a nightly reset to fictional data, see [Hosting a public demo](demo/hosting/README.md).

## Quick start

You need Go (the version in [`go.mod`](go.mod)) and a PostgreSQL database. For example, a throwaway local one with Docker:

```sh
docker run -d --rm --name civiclevy-pg -e POSTGRES_HOST_AUTH_METHOD=trust \
  -p 5432:5432 postgres:18
psql "postgres://postgres@localhost:5432/postgres?sslmode=disable" -c "CREATE DATABASE civiclevy"
```

Build and run the service. Migrations are applied at startup.

```sh
make build
DATABASE_URL="postgres://postgres@localhost:5432/civiclevy?sslmode=disable" \
CIVICLEVY_ADDR=":8080" \
CIVICLEVY_SYNTHETIC_PRINCIPALS=enabled \
./civiclevy
```

In another terminal:

```sh
curl localhost:8080/healthz
curl localhost:8080/readyz
```

`CIVICLEVY_SYNTHETIC_PRINCIPALS=enabled` turns on fictional demo identities selected by the `X-Synthetic-Principal` header, for local evaluation only. Without it protected routes answer `401`. The tokens and example requests are in [`api/guide.md`](api/guide.md).

The Filing API and the registry checks run against real Filing by default: the service prepares obligations and checks outstanding returns, drafts and unposted versions against Filing's own tables. The in-memory simulation remains only as a test double for registry unit tests. The real Accounting ledger answers Filing handoffs by default and is the registry's only balance source. The service rejects `CIVICLEVY_ACCOUNTING_MODE=simulated`. `CIVICLEVY_ACCOUNTING_BANK_STATEMENT_MAX_BYTES` sets the largest accepted bank statement upload in bytes and defaults to 64 MiB. Payments, Audit and Enforcement remain simulated. See the [backend and database diagrams](docs/filing.md) and [Filing event catalogue](api/asyncapi-filing.yaml).

### Database schema and roles

Migration `00199_registry_schema_roles.sql` creates a dedicated `registry` schema and two fixed, cluster-wide login roles. Neither role name is configured by an environment variable:

- `civiclevy_owner` owns the `registry` schema, tables, sequences, views, types and functions, and runs DDL.
- `civiclevy_runtime` is the least-privileged service role. Each registry pool connection switches to it and sets `search_path = registry, core`. It can read and write the registry tables the service needs, insert append-only records, execute registry functions and use registry sequences. It has no schema `CREATE` right, no ownership, no `UPDATE`, `DELETE` or `TRUNCATE` on append-only tables and no `UPDATE` or `DELETE` where the append-only triggers forbid them.

Both roles have no rights on the `public` schema, and `PUBLIC` has no rights on `registry` or its objects. The first migration must run as a database owner or superuser, such as the `postgres` bootstrap URL above, so it can create the roles and move existing objects. After that, a deployment can connect `DATABASE_URL` as `civiclevy_owner` (with a password set for non-trust authentication) because `civiclevy_owner` is a member of `civiclevy_runtime` and the service pool switches to the runtime role. A superuser `DATABASE_URL` also works for local evaluation, with the same runtime session on privileged queries.

Filing has its own `filing` schema, `civiclevy_filing_runtime` login role and embedded migration set under `internal/filing/migrations`, applied at startup after the registry set. Its migration history lives in `filing.goose_db_version`. Each Filing pool connection switches to `civiclevy_filing_runtime` with `search_path = filing, core`; the role has no rights on `registry` or `public`, and the registry runtime role has no rights on `filing`.

The registry's [core migration](internal/store/migrations/00201_core_schema.sql) moves shared audit, history, idempotency, job and pack archive records into `core`. [Filing](internal/filing/migrations/00005_core_schema_access.sql), [Accounting](internal/accounting/migrations/core_access.txt) and [Payments](internal/payments/migrations/core_access.txt) receive the same limited access to those records without access to registry tables. Accounting owns the [three original migrations](internal/accounting/migrations) and keeps the simulated receiver's history in `accounting.goose_db_version`. Payments owns the [simulation's outbox migration and its continuation](internal/payments/migrations) under `payments.goose_db_version` and the `civiclevy_payments_runtime` role.

Startup initialises `registry`, `filing`, `accounting`, `enforcement`, `payments` and `audit` in that order on the same database, each through a pool on its own runtime role. Check `/readyz` for database readiness across all stores, not just `/healthz` for process health.

### Check a TIN or VAT number

Open [the public lookup](http://localhost:8080/lookup) with JavaScript enabled. No login is required. The form shares the public API’s rate limit. Individual TINs return only validity and status. Business and VAT results can include dates and a signed consultation reference.

### Register through the browser

Open [the registration form](http://localhost:8080/register) with JavaScript enabled. In the local demo, enter `applicant-1` or `applicant-2`. Start an individual or organisation application, or enter a saved draft reference for the same applicant. Save to check the draft, then submit and download the signed JSON receipt. Attach evidence to the final revision because changing answers creates a new revision.

### Register a micro trader

Open [the mobile form](http://localhost:8080/register/micro) with or without JavaScript. The short form is for a resident informal trader with a local identity card and physical address, no imports or exports, and no expected refund. For other circumstances use the full form. Keep the draft reference to continue with the same applicant on either channel. Each answer saves a revision through the authenticated individual registration API. Both channels use the same country pack checks.

For a local USSD session, GET `/register/ussd` and use the displayed session key. POST form-encoded fields to the same path. Keep the demo token in the request body.

1. Send `token` and `key` to start, or `token` and `reference` to resume.
2. Read `CON <reference> <revision>` and the question. Send `token`, `reference`, `revision` and `answer` for each turn. Use the displayed codes for choices. A rejected answer keeps the same question and revision.
3. At the confirmation prompt send `action=submit` and `answer=1` with the token, reference and revision. Retrying this request returns the same `END Submitted <reference>`.

### Capture an assisted micro registration offline

Build the field client before disconnecting. The binary includes the mobile form fields, the versioned reference pack and the registry validators. Use a private OS account and a new directory for each officer. The example uses synthetic officer and office codes.

```sh
go build -o civiclevy-field ./cmd/civiclevy-field
./civiclevy-field "$HOME/field-kit" init principal-maker-a A
./civiclevy-field "$HOME/field-kit" capture
./civiclevy-field "$HOME/field-kit" status
```

Run `init` once. Enter each answer at the prompt and type `yes` to confirm the declaration. An incomplete or invalid capture saves nothing. After restarting, `status` verifies the pending packets and prints their count without displaying applicant data. Capture does not submit an application.

Protect the entire directory. The owner-only `officer.key` holds the Ed25519 signing seed and AES-256-GCM key separately from the encrypted files in `queue/`. Losing the key makes the packets unreadable. Anyone with access to the key can read packets and sign as that officer.

### Synchronise the field queue

For the local demo, export the officer's public key in the server shell before starting the service above. In a separate deployment, verify the officer and key through a trusted channel before adding the entry to the server's JSON map of principal IDs to base64 Ed25519 public keys. Never copy the key file to the server.

```sh
export CIVICLEVY_FIELD_KEYS="$(./civiclevy-field "$HOME/field-kit" public-key)"
```

Start the sync worker on the field device after capture, even if still offline. Use HTTPS outside the loopback demo.

```sh
./civiclevy-field "$HOME/field-kit" sync -server http://127.0.0.1:8080 -principal maker-a
```

Leave it running until it prints the assisted draft references and exits. The worker decrypts locally, verifies the signature and retries transport and server failures automatically. A matching acknowledgement clears that packet. Restarting after a lost response returns the same reference. An outdated form, altered packet or refused officer stays queued for review. Complete the normal assisted evidence and submission steps using the returned reference. Synchronisation alone never issues a TIN.

### Local national eID assertions

Set `CIVICLEVY_EID_DIR` to a trusted directory populated by the local verifier. Applicants must have no write access. A synthetic `resident.json` could contain

```json
{
  "verified": true, "principal": "principal-applicant-1", "subject": "synthetic-subject",
  "given_names": "Ada", "family_name": "Lovelace", "birth_date": "1990-01-01",
  "gender": "female", "citizenship": "HOME", "vital_status": "alive",
  "document_kind": "card", "issuing_country": "HOME", "document_number": "000000001",
  "evidence_token": "PROOF12345"
}
```

The matching applicant can POST `{"kind":"individual","purpose":"full","eid_assertion":"resident","profile":{}}` to `/api/v1/parties/drafts`. The opening schema lists locked fields. The document key still participates in duplicate screening and the separate evidence token supports bank verification. The pack's `identity.eidReference` selects `hmac-sha256` with the protected profile key or `disabled`. The assertion handle and raw subject stay out of the profile.

### Civil death notifications

Set `CIVICLEVY_CIVIL_DEATH_DIR` to a separate inbox writable only by the trusted local civil registry adapter. The adapter authenticates the source before placing a record such as `death701.json` in the inbox.

```json
{
  "authenticated": true, "subject": "synthetic-subject",
  "confirmation": {
    "issuer": "Civil Registry", "external_reference": "CIVIL-DEATH-701",
    "event_date": "2026-05-04", "confirmed_on": "2026-05-05",
    "officials": [{"name": "Evelyn Executor", "identifier": "EXEC-701", "role": "executor"}]
  }
}
```

A maker can POST `{"notification":"death701"}` to `/api/v1/civil-death-notifications`. Use a stable, unique external reference across deliveries. The service matches the subject against the current verified eID in the maker's office. A unique match flags the estate, opens a pending death case and records a stop with the simulated non-filer penalty consumer. Closure still requires independent approval. The response omits match details.

### Professional practice register records

Set `CIVICLEVY_PRACTICE_DIR` to a trusted directory of local professional register records, one subdirectory per representative kind and one JSON record per practice number. For example, `tax_practitioner/PR-000001.json` can contain

```json
{
  "kind": "tax_practitioner",
  "practice_number": "PR-000001",
  "verified": true
}
```

Registering a representative role whose pack kind carries a licence format checks this directory after validating the format. Only a matching verified record passes; a missing, unreadable or mismatched record fails the practice check. Without a configured directory every practice check fails closed.

### Company verification during capture

Set `CIVICLEVY_COMPANY_DIR` to a trusted directory of local registry records keyed by normalized company number. For example, `00001234.json` can contain this synthetic record.

```json
{
  "company_number": "00001234",
  "verified": true,
  "legal_name": "Example Holdings Ltd",
  "incorporation_date": "2020-01-01",
  "status": "active",
  "directors": ["Ada Example"]
}
```

Creating or revising an organisation registration draft with a company number returns `company_check`. Only the number goes to the registry under the company grant. Verified facts stay separate from the profile. A supplied name or date must match. The example pack allows three seconds for the lookup. On timeout the draft stays editable and the background poller retries using the pack's retry delays. GET the draft to see the latest result for its current revision.

### Optional local GLEIF refresh

Set `CIVICLEVY_GLEIF_DIR` to a trusted directory of local JSON records, one per uppercase LEI. For example, `TEST00SYNTHETICAAA22.json` can contain the following synthetic record.

```json
{
  "lei": "TEST00SYNTHETICAAA22",
  "legal_name": "Synthetic Co",
  "direct_parent_lei": "TEST00SYNTHETICBBB80",
  "ultimate_parent_lei": "TEST00SYNTHETICBBB80"
}
```

Include `"refresh_gleif": true` alongside `profile` when creating or revising an organisation draft with a valid LEI. The service stores the legal name and available parent identifiers against that revision. Missing or invalid records leave the draft save unaffected. Directory data never changes reviewed relationships or CRS exports.

### Verify a registration QR offline

Before going offline, the owner can download the PDF from `GET /api/v1/profile/certificate`
and request the same endpoint with `Accept: application/json` to save `bundle.json`.
Protect this file like the certificate. It contains the signed taxpayer details and a signed revocation list.
Build the verifier in advance and provision the issuer identifier, hex Ed25519 public key
and HTTPS status list URL from a trusted copy of the issuer's public configuration.
Keep these pins separate from the bundle.

```sh
go build -o civiclevy-verify ./cmd/civiclevy-verify
./civiclevy-verify -issuer "$ISSUER" -key "$PUBLIC_KEY" -status-url "$STATUS_URL" "$SCANNED_LINK" < bundle.json
```

Use the exact URL decoded from the PDF as `SCANNED_LINK`. The command checks the signature
and reports `last_known.revoked` at `last_known.as_of`. Add `-live` before the link on
reconnection to fetch the shared list and report `live.revoked` separately.
A failed check exits nonzero. A successful check can still report revocation.
For current validity including expiry, use the online verification link.

## Development

```sh
make test        # go test ./...
make lint        # golangci-lint run
make cover       # coverage profile in coverage.out
```

The full suite needs `CIVICLEVY_TEST_DATABASE_URL` pointing to a PostgreSQL server where tests may create and drop disposable databases. Without it, store-level database tests skip unless `CIVICLEVY_REQUIRE_DB=1` makes them fail. The `test/e2e` journeys deliberately fail whenever the URL is missing. See [`CONTRIBUTING.md`](CONTRIBUTING.md) for setup.

## Roadmap

CivicLevy has three working modules: the Registry, Filing and Returns, and the Accounting ledger. See the [changelog](CHANGELOG.md) for what the first tagged release contains.

The next release is Payments: a real Payments module to replace the simulated Payments sender, with payment orders and receipts, refund claims and payout, instalment plans, tourist VAT refunds and cash-desk sessions. Later work includes notices and objections, debt management and enforcement, real country packs and certification mappings. Certification mappings are aspirational and not claimed today. The full outline, with no dates and no committed order beyond "next", is in [`ROADMAP.md`](ROADMAP.md).

The detailed backlogs are [`specs/roadmap-v1.2.md`](specs/roadmap-v1.2.md) for the registry, [`specs/roadmap-filing-v1.md`](specs/roadmap-filing-v1.md) for Filing, with its [test plan](specs/filing-test-plan.md) and [journey catalogue](specs/filing-journeys.md), and [`specs/roadmap-ledger-v1.md`](specs/roadmap-ledger-v1.md) for Accounting. The Filing and Accounting product requirements the project adopted are private and held outside this repository.

## Support and funding

CivicLevy is seeking grants, cloud and developer-tooling credits, and partner revenue authorities or researchers for pilots. Funding would go to the work in [`ROADMAP.md`](ROADMAP.md), starting with the Payments module, and to keeping the quality gates and documentation current.

To get in touch about funding, credits or a pilot, open a GitHub issue with a title starting `partnership`. Discussions are not enabled, so an issue is the way to reach the maintainer. Use the issue for the shape of the partnership and keep any personal or confidential details out of it. For a security problem, use [`SECURITY.md`](SECURITY.md) instead.

## Provenance and AI assistance

CivicLevy is a new registry design informed by an earlier private system. The specification was written from behaviour, field meanings, validation rules and test scenarios described in plain language. No code, fixtures or migrations from that system are part of this repository.
The Republic of Example and all demonstration policies are fictional. Standards references describe intended mappings; they do not establish certification, regulatory compliance or endorsement.

Much of the code and tests were written with AI coding agents under human direction and review. Every change passes gofmt, go vet, golangci-lint, the full PostgreSQL test suite and the SonarQube Cloud quality gate before it merges, and the history shows how each change was made.

## Contributing and community

Contributions are welcome. Start with [`CONTRIBUTING.md`](CONTRIBUTING.md). How the project is run, and how a contributor can become a maintainer, is in [`GOVERNANCE.md`](GOVERNANCE.md). Please follow the [Code of Conduct](CODE_OF_CONDUCT.md), and report vulnerabilities as described in [`SECURITY.md`](SECURITY.md).

## Licence

Apache License 2.0. See [LICENSE](LICENSE).

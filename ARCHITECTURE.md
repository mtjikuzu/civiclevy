# CivicLevy architecture and contributor rules

CivicLevy is one Go service with a PostgreSQL 18 database and a documented HTTP interface.
The server embeds the self-service registration form at `/register`. It uses the documented JSON API for all applicant data.
The product specification is [specs/registry-build-pack.md](specs/registry-build-pack.md); this file says how code is shaped so that every change, human or agent, looks the same.
When this file and the specification disagree on behaviour, the specification wins; raise the conflict in the pull request.

See [ADR 0001](docs/adr/0001-module-boundaries-and-event-contracts.md) for module ownership and event contracts.
See [ADR 0006](docs/adr/0006-filing-model.md) for the Filing duty, document and liability model.
See [Filing in the running service](docs/filing.md) for the event flow, posting sequence and PostgreSQL relationships.

## 1. Before you open a pull request

Run these from the repository root and make them all pass:

```sh
gofmt -l .                 # must print nothing
go vet ./...
golangci-lint run          # style, safety and package boundaries
CIVICLEVY_TEST_DATABASE_URL="postgres:///postgres?host=/var/run/postgresql" \
CIVICLEVY_REQUIRE_DB=1 go test -p 1 -parallel 2 -count=1 -cover ./...
```

Once code generation exists (section 6), also run `go generate ./...` and `git diff --exit-code`.
CI runs the same checks plus the SonarQube quality gate, which requires at least 80% coverage on new code.
Write the failing test first, then the code.
Every backlog item in the specification lists acceptance tests: each becomes at least one Go test named after the behaviour it proves.

## 2. Package layout

Packages are grouped by business capability, not by technical layer.
A change for one backlog item should usually touch one domain package plus wiring.

```text
cmd/civiclevy/            service entry: main() delegates to run(ctx, ...), which serves the wired
                          handler set and starts the daily scheduler and event dispatcher hooks
cmd/civiclevy-field/      offline capture and signed queue synchronisation
cmd/civiclevy-migrate/    migration client for the HTTP API
cmd/civiclevy-verify/     offline registration QR verifier with optional live status check
cmd/civiclevy-demo/       guided walkthrough and health check for the local demo (demo/)
internal/demo/            the walkthrough: one fictional taxpayer driven through the HTTP API
demo/                     Dockerfile and compose file for `make demo`; local evaluation only
internal/wiring/          composition root: builds every slice service and the handler set that
                          cmd/civiclevy and test/e2e both serve
internal/clock/           Clock interface, RealClock, FixedClock; the only place time.Now is called
internal/server/          ServeMux assembly, middleware, health and readiness, safe JSON errors
internal/store/           pgx pool, embedded goose migrations, transactional write path
internal/store/migrations numbered SQL migrations, never edited after merge
internal/filing/          registration views, obligations, returns, assessments and handoffs
internal/filing/migrations Filing schema and migration history, separate from registry
internal/delivery/        shared dispatcher for module outboxes
internal/simulated/       local Filing adapters and simulated Accounting and Enforcement
internal/domain/          leaf value types shared by slices (TIN, principal, error codes); stdlib only
internal/api/             RFC 9457 problem writer and request decoding helpers
internal/auth/            principal, roles, office scope in context; separation-of-duty helpers
internal/audit/           append-only history, protected-read and refusal records
internal/countrypack/     pack loading, validation and explainable rule evaluation
internal/external/        port interfaces for outside systems; external/stub holds local stubs
internal/idempotency/     Idempotency-Key middleware and stored responses
internal/<slice>/         one package per domain capability, for example registration,
                          taxpayer, lighttrader
internal/countrypack/packs/ embedded reference pack for the fictional Republic of Example
test/e2e/                 journey tests that drive the running service over HTTP
```

Create a package only when the first backlog item needs it.

### What runs in the service

The HTTP handlers and background jobs share PostgreSQL. The daily scheduler
and the event dispatcher run independently. A due verification retry does not
wait for the next daily run.

```text
cmd/civiclevy
  |-- HTTP (internal/wiring) --> domain services --> PostgreSQL
  |
  |-- daily scheduler (including startup catch-up)
  |     |-- registration: recheck clearance, open promotion transfers, ...
  |     |     `-- Filing daily hook: periods, reminders, batches, assessments and reports
  |     |-- Filing: repair stale registration views from snapshots
  |     `-- clearance: escalate overdue unacknowledged task notices
  |
  `-- event dispatcher --> registry, Filing, Accounting and Enforcement outboxes
        `-- after each poll
              |-- Customs holds, owner notices and deregistration Filing work
              |-- company lookups and due verification checks
              `-- due joint risk alerts (recheck sharing authority)
```

The [retry evidence map](docs/testing/r11c-r12b-evidence-map.md) distinguishes
tests of the retry rules from tests of the running dispatcher.

### Import rules (enforced by depguard)

- `internal/domain` imports the standard library only.
- Domain slices never import each other.
  If registration needs to create a taxpayer, registration declares a small interface it needs and `internal/wiring` wires the taxpayer implementation into it.
- Domain slices never import `internal/server`.
- Only `cmd/civiclevy` and tests import `internal/external/stub`.
- No web frameworks, routers, ORMs, `database/sql` drivers or `lib/pq`: standard `net/http` and `pgx/v5` only.

## 3. Layers inside a slice

| File | Does | Never does |
| --- | --- | --- |
| `handler.go` | Decode the request, read the principal from context, call one service method, write JSON or a problem | SQL, transactions, business rules |
| `model.go`, `state.go` | Plain types, validation, guarded state transitions, explainable decisions | `net/http`, pgx, `time.Now`, any I/O |
| `service.go` | Orchestrate one use case inside `store.WithTx`: authority, revision check, state change, history, audit, outside calls | Raw HTTP, building SQL strings |
| `store.go`, `queries.sql` | Parameterised SQL against a `DBTX` (pool or transaction) | Starting transactions, business rules |

## 4. Rules that are not negotiable

### Errors are RFC 9457 problems

Every non-2xx response is `application/problem+json`, written by one helper in `internal/api`.
Domain code returns sentinel or typed errors; only handlers map them to status codes.
Validation failures list each field with a JSON Pointer (`/applicant/national_id`), a machine reason and a safe detail.
Problem bodies never reveal candidate records, internal flags or other parties (specification principle 5).

### The service owns the transaction

A use case that touches more than one row runs inside one `store.WithTx`.
The specification requires that every write checks authority, expected revision, current state and effective rules in the same commit as the change and its history.
A refused command leaves business state unchanged and records the refusal.
For example, if a reservation blocks a later tax-type application or a type
closure, the service rolls back the attempted writes before recording the refusal.
The `409` leaves no new application or closure request to clean up.

### State machines are explicit

Each lifecycle has a transition table (`map[Status][]Status`) and a pure `Transition` method that returns the history event to persist.
Only transitions listed in the specification exist.
Rows carry an integer `revision`; updates use `WHERE id = $1 AND revision = $2` and set `revision = revision + 1`.
Zero affected rows is a conflict (409).
Valid states and separation of duties (`decided_by IS DISTINCT FROM` every contributor) are also enforced by database constraints, not only in Go.

### History and audit are append-only

Every state change writes its history row in the same transaction.
Every protected read and every refusal writes an audit record with actor, office, request id and reason.
History and audit tables are never updated or deleted; a trigger rejects it.

### Country rules come from the pack

Formats, thresholds, tax types, offices and routing live in the country pack, never in Go.
Every rule evaluation returns a decision with outcome, rule id, pack version and reasons, and that decision is stored with the record it affected.
The service refuses to start with an invalid pack.
Follow [tax rule review](CONTRIBUTING.md#tax-rule-review) for pack and specification changes.

### Idempotent writes

Mutating endpoints accept an `Idempotency-Key`.
A replay with the same content returns the stored result; the same key with different content is a conflict.

### Time is injected

Code asks a `clock.Clock` for the time; tests use `clock.FixedClock`.
Day boundaries and expiry use the instants the specification defines (inclusive start, exclusive end).
For correctable facts, preserve both the effective day and the recording instant. Apply one cutoff across the whole read and check access today ([ADR 0002](docs/adr/0002-effective-dates-and-as-of-reads.md)).

### Shared mechanisms have one implementation

Reuse exact money arithmetic, dated pack lookup, approval checks and job claims. Keep business transitions and data with the owning module ([ADR 0003](docs/adr/0003-shared-core.md)).

### Accounting owns postings

Give each movement kind one writer. Append balanced entries and reverse errors by reference. Never infer settlement from delivery or zero from a failed read ([ADR 0004](docs/adr/0004-ledger.md)).

### PostgreSQL records for clearance

Each child table below uses `registration` to reference the tax-type
registration, not the taxpayer's TIN. One registration can have many rows
in each table.

```text
type_registration.reference
  |-- type_registration_status_request.registration  proposed change
  `-- suspension_case.registration                   clearance and decision
```

The registry stores no balances. It asks the Accounting ledger for each
registration's balance at the evaluation instant, and a clearance counts the
answer only when its cutoff falls on the evaluation day. An unreadable or
incomplete answer is never a zero balance. Migration 00206 dropped the table of
pushed snapshots that migration 00197 created.

[Migration 00198](internal/store/migrations/00198_type_status_suspension_terms.sql)
stores `reason_code`, `end_date` and `evidence_references` on the proposal.
An end date requires a non-blank reason code. Approval copies the terms to
the suspension case for expiry review; it does not by itself suspend the type.

### Bound background work

Publish committed facts, claim resumable batches and serve dated reports outside the live write path. Reserve connection and worker capacity for interactive traffic ([ADR 0005](docs/adr/0005-peak-load-and-reporting.md)).

### Logging

Use `log/slog` with the `*Context` methods and a static message plus typed attributes.
Request id, actor and office are attached by middleware.
Never log national identifiers, bank details, tokens or secrets; sensitive types implement `slog.LogValuer` and redact themselves.

## 5. Tests

- Domain rules and state machines: table-driven unit tests with `clock.FixedClock`, no database, no HTTP.
- Stores and services: integration tests against a real PostgreSQL database.
  Each test creates its own uniquely named database, migrates it, and drops it in `t.Cleanup`, so tests can run with `t.Parallel()`.
  Never mock the database and never use SQLite.
- Use small builders for test data so each test states only the fields it asserts on.
- Use `t.Context()` in tests.
- Journeys J1 onwards from the specification live in `test/e2e` and run the real service on an ephemeral port.
- Every acceptance test in a backlog item must exist and pass before that item is done.

## 6. Code generation (introduced when first needed)

- **SQL:** `sqlc` generates typed pgx/v5 code from `queries.sql` files, checked against the migrations, starting with the first domain table.
- **HTTP contract:** the OpenAPI 3.1 document in `api/openapi.yaml` is the source of truth once the first business endpoint lands; `oapi-codegen` generates the strict `net/http` server interface, and the document is embedded to serve the reference page.
- Tools are pinned as Go tool dependencies in `go.mod` (`go get -tool`), so no global installs are needed.
- Generated files carry `// Code generated ... DO NOT EDIT.` and are never edited by hand.

## 7. Do not

- Do not call `time.Now` outside `internal/clock`.
- Do not call `http.Error`, `fmt.Print*` or `log.Print*`.
- Do not edit a migration that has been merged; add a new numbered one.
- Do not add global mutable state or `init()` side effects.
- Do not add a dependency without saying why in the pull request.
- Do not put real personal data, real identifiers or secrets anywhere, including tests; all data is synthetic.
- Do not weaken, skip or delete a test or check to make CI pass; fix the cause.

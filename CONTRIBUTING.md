# Contributing to CivicLevy

Thank you for helping. CivicLevy is a Go and PostgreSQL taxpayer registry core, released under the Apache License 2.0.
Please read the [Code of Conduct](CODE_OF_CONDUCT.md) first. Report security problems as described in [SECURITY.md](SECURITY.md), not in public issues.

## Where to start

- [`ARCHITECTURE.md`](ARCHITECTURE.md) explains package layout, import rules and the non-negotiable design rules. Read it before your first change.
- [`specs/registry-build-pack.md`](specs/registry-build-pack.md) is the build specification and [`specs/roadmap-v1.2.md`](specs/roadmap-v1.2.md) is the backlog. When code and specification disagree on behaviour, the specification wins; raise the conflict in your pull request.
- [`GOVERNANCE.md`](GOVERNANCE.md) says who decides, how the AI-assisted workflow is governed and how a contributor can become a maintainer. [`ROADMAP.md`](ROADMAP.md) outlines what is next.
- Open an issue before starting a large change so the approach can be agreed first.

## Development setup

You need:

- Go, at the version in [`go.mod`](go.mod)
- PostgreSQL 18 (the version CI uses)
- For the registration browser journeys, install Chrome and `chrome-devtools-axi@0.1.39` on PATH. CI installs the driver and pins its Chrome DevTools MCP companion. Run `go test -count=1 ./test/e2e -run TestRegistrationKeyboard` with the test database configured.
- [golangci-lint](https://golangci-lint.run/) v2

Start a disposable database with Docker. The local test targets use the default 100 connections.

```sh
docker run -d --rm --name civiclevy-pg -e POSTGRES_HOST_AUTH_METHOD=trust \
  -p 5432:5432 postgres:18
```

Build and run the service (see the [README](README.md#quick-start) for the full quick start):

```sh
make build
```

## Running the tests

Use `make test` for the full suite. Both test targets limit Go to one package at a time with two parallel tests. Each test can run several module and worker pools, and packages retain reset connections between tests. Unbounded `go test ./...` scales both levels with CPU count and can exhaust PostgreSQL on larger machines. CI uses four packages and eight parallel tests on its dedicated 500-connection server. Set `CIVICLEVY_TEST_DATABASE_URL` to a PostgreSQL server where tests may create and drop disposable databases named `civiclevy_test_*`.

Without that URL, store-level database tests skip by default. CI sets `CIVICLEVY_REQUIRE_DB=1` to make them fail instead. The `test/e2e` journeys deliberately fail without the URL regardless of that setting.

```sh
export CIVICLEVY_TEST_DATABASE_URL="postgres://postgres@localhost:5432/postgres?sslmode=disable"
export CIVICLEVY_REQUIRE_DB=1
go test -p 1 -parallel 2 -count=1 ./...
```

For a local server reached over a Unix socket, use a URL such as `postgres:///postgres?host=/var/run/postgresql`.

Coverage:

```sh
make cover
go tool cover -func=coverage.out
```

CI enforces the roadmap's 85% per-package minimum for `internal/filing/...`, `internal/simulated/...`, `internal/accounting/...` and `internal/payments/...` from the existing `coverage.out` profile, in addition to SonarQube Cloud's 80% new-code gate.

### Test time budget

The single CI job has a 10-minute limit. Aim for seven minutes or less by reducing setup costs while keeping the full test suite.

`storetest.New(t)` clones a sealed template with the Registry, Filing, Accounting, Enforcement, Payments and Audit migrations already applied. Use `storetest.MigratedURL(t)` when multiple stores need the same database. Use `storetest.URL(t)` when testing migrations from a blank database.

CI turns off durability and autovacuum on its throwaway PostgreSQL server. To do the same on a disposable local server, add `-c fsync=off -c synchronous_commit=off -c full_page_writes=off -c autovacuum=off` to the `docker run` command above.

### The demo

`make demo` builds [`demo/Dockerfile`](demo/Dockerfile), starts the stack in [`demo/compose.yaml`](demo/compose.yaml) and runs the walkthrough in [`internal/demo`](internal/demo). It needs only Docker with the compose plugin. The walkthrough is a client of the HTTP API, so a change that breaks a step it takes breaks it.

CI runs the same walkthrough as `TestDemoWalkthroughRunsToTheEnd` in `test/e2e`, against the production wiring and the shared test database. It takes about a second beside the other journeys. CI does not build the image or start the compose stack, because that would add minutes to the single job, so run `make demo` yourself when you change `demo/`, the `Makefile` or `CIVICLEVY_DEMO_CLOCK_FILE` handling. Keep demo-only settings out of the service's defaults: the demonstration clock and the synthetic principals must stay opt-in.

## Style and checks

Run all of these and make them pass before you open a pull request:

```sh
gofmt -l .          # must print nothing
go vet ./...
golangci-lint run   # also enforces package boundaries (depguard)
go build ./...
go test -p 1 -parallel 2 -count=1 ./...
```

Write the failing test first, then the code. Migrations in `internal/store/migrations` are append-only: never edit one after it has merged. Do not hand-edit generated files or `go.sum`.
Use only synthetic data. Do not add real personal data, real credentials or real tax rules to tests, fixtures or packs.

## Pull requests

- Branch from `main` and target `main`. Keep each pull request to one coherent change.
- Describe what changed and why, and name the specification item or issue it implements.
- Add or update tests for the behaviour you changed, and update [`api/openapi.yaml`](api/openapi.yaml) and [`api/guide.md`](api/guide.md) when you change the HTTP interface. Drift tests check the contract against the router.
- CI must pass: gofmt, go vet, golangci-lint, build, and the full PostgreSQL test suite.
- The SonarQube Cloud quality gate must pass, including at least 80% coverage on new code. Fix findings rather than suppressing them.
- If you used an AI coding agent, you are responsible for the result: review it, run the checks above, and say so in the pull request.

Maintainers review for correctness, consistency with ARCHITECTURE.md and test quality. Expect requests for changes; they are about the code, not about you.

## Tax rule review

For a country-pack rule or a specification that determines obligations, eligibility, dates, amounts or approvals, identify the affected requirement and rule IDs in the pull request. Include the effective window, rationale and worked examples on both sides of a boundary. Include a correction or missing-policy case where applicable.

Require an independent human tax expert to check the interpretation and expected outcomes before accepting the specification as authoritative or enabling the pack. Record the reviewer, date, decision, specification revision and pack edition and checksum where applicable. A change to the reviewed rule, examples or edition requires renewed approval. Unresolved disagreements block adoption. Passing tests, pack validation and agent reviews cannot supply this sign-off.

Keep the Republic of Example illustrative and label any pending review explicitly. Use synthetic examples here. Adopting teams retain legal sources and jurisdiction-specific approvals in their own release records.

## Licence

By contributing you agree that your contribution is licensed under the Apache License 2.0, as in [LICENSE](LICENSE).

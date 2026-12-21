# CivicLevy

CivicLevy is an open-source taxpayer registry and tax administration core that any revenue authority can configure for its own country.

It answers three questions about a party: who has been verified, which activities they may undertake today, and what evidence supports that answer.
One permanent TIN doubles as the trader identifier for customs and excise.

## Status

Early development, started at the WeMakeDevs Night Shift hackathon (16 to 23 December 2026).
Not ready for live data.

## Design

- **Country pack, not country code.** TIN format and check digit, identity documents, legal forms, tax types, thresholds, activity codes, languages and address format are configuration.
  The only pack shipped is the fictional Republic of Example, so nothing claims to describe a real country's law.
- **Integration through ports.** Civil registry, company registry, bank account check, customs system and risk engine are interfaces with stub adapters.
- **Register integrity.** Duplicate prevention at entry, lifecycle states with automatic dormancy, and no silent deletion: every change is kept in the history.
- **Stack.** A single Go binary using standard-library HTTP, with PostgreSQL.

The build specification is in [`specs/registry-build-pack.md`](specs/registry-build-pack.md). Architecture and contributor rules are in [`ARCHITECTURE.md`](ARCHITECTURE.md).

## Provenance

CivicLevy is a new open-source registry design informed by the author's earlier private OpenTax system.
Before the event we studied registration behaviour, field meanings, validation, approval and test scenarios, and described them in plain language.
The project owner's international interoperability and data-quality brief supplied the shared trader identity, risk and lifecycle goals.
The Republic of Example and all demonstration policies are fictional.
Standards references describe intended mappings; they do not establish certification, regulatory compliance or endorsement.

No OpenTax code, fixtures or migrations are part of this repository.

## AI tools used

The product code and tests in this repository were written by AI coding agents, with a person directing the work, reviewing results and deciding what merges.

- **Tirion** writes all product code and tests: Go services, SQL migrations, OpenAPI, the guide and the acceptance suites.
  Each backlog item is one Tirion run on its own `night/<item>` branch.
  From 21 December, daytime Tirion runs moved to a developer workstation, built on the `develop` branch and merged into main the same day: E7d (effective beneficial ownership) and SonarQube cleanup refactors that clear complexity, duplicated-literal and long-parameter-list findings without changing behaviour.
  - Build, plan, ask and utility roles run on **DeepSeek V4.1 Flash through Command Code** (`deepseek/deepseek-v4.1-flash`) since 20 December 2026.
  - Earlier runs used DeepSeek Flash through the DeepSeek API (from 17 December) and through Openference (19 to 20 December).
  - A five-item trial on 17 December ran Tirion on OpenAI `gpt-6.3-astra`.
  - Tirion's orchestrate role is configured for DeepSeek V4 Pro through the DeepSeek API.
  - Tirion reads SonarQube Cloud findings through a read-only MCP connection.
- **Omega** (`@future-agi/omega-core`) runs the unattended night crew in [civiclevy-nightshift](https://github.com/mtjikuzu/civiclevy-nightshift): it picks the next item, plans it with a DeepSeek Flash agent, supervises the Tirion run, verifies the result, opens the pull request and writes the morning report.
  Each night is a crash-recoverable Omega workflow.
- **Firstmate**, an agent orchestrator running on Claude Code (Anthropic Claude), drives the daytime builds.
  It writes the Tirion task prompts, launches and watches runs, runs the checks, opens and merges pull requests, and wrote this section.
- **Codex** workers (OpenAI `gpt-6.3-astra`), dispatched and reviewed by Firstmate, wrote planning and specification changes in this repository (for example the roadmap split into E items) and later changes to the night crew in civiclevy-nightshift, including its crash-recoverable Omega workflow, parallel-build tooling, and Command Code and SonarQube wiring.

Every change passes gofmt, go vet, golangci-lint, the full PostgreSQL test suite and the SonarQube Cloud quality gate before it merges.

## Development

Build the service:

```sh
go build ./...
```

Run the unit tests without a database (the integration tests are skipped):

```sh
go test ./...
```

Run all tests against a local PostgreSQL database (the integration tests create a disposable database):

```sh
CIVICLEVY_TEST_DATABASE_URL="postgres:///postgres?host=/var/run/postgresql" go test -count=1 ./...
```

Lint the code:

```sh
golangci-lint run
```

See test coverage:

```sh
go test -count=1 -coverprofile=coverage.out -covermode=atomic ./...
go tool cover -func=coverage.out
```

## Limited customs pass

`POST /api/v1/registrations/light` accepts `kind`, `profile` (the light draft profile) and `pass_reason` (`non_resident` or `occasional_trade`). Declare economic activity, sector and import/export intent; omit bank, domestic financial fields and tax selections. A passport must cover every day of the pass. Alternatively submit a saved light draft with `revision` and `pass_reason` at `POST /api/v1/registrations/{id}/submit`.

An independent office checker uses the registration review queue and `POST /api/v1/registrations/{id}/approve` or `/reject` with the current revision (and a reason for rejection). The applicant and authorised staff can read `GET /api/v1/registrations/{id}`. The completed application includes `pass` with identifier, party, reason, state, inclusive `starts` and exclusive `ends`. In the example pack a `TEMP` pass covers 30 UTC calendar days including issue day; it is not a TIN and creates no domestic registration.

Pass reads and replays show current validity even before daily processing records expiry. Under `/api/v1/registrations/{id}/pass`, POST `{"revision":1,"reason":"..."}` with the current **pass** revision to:

- `/use` as the owner to record a presentation, not a clearance.
- `/revocation` as an office maker to document a request.
- `/revocation/approve` as an independent office checker to revoke the live pass.

Scoped staff can inspect `pass_history` on the registration GET. Expiry and revocation retain the identifier, prior presentations and decisions; there is no renewal.

To convert a live or expired pass, the owner posts the current pass `revision`, `kind`, complete full-registration `profile` and optional `selections` to `POST /api/v1/registrations/{id}/pass/convert`. Use the original light application ID and the same verified identity and evidence reference. The response is a separate application for independent review. Approval of that application assigns the permanent TIN to the existing party and retires the pass without changing its end date. Selected types, including customs/excise, still need separate approval.

## Licence

Apache License 2.0. See [LICENSE](LICENSE).

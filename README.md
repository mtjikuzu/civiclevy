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

## Licence

Apache License 2.0. See [LICENSE](LICENSE).

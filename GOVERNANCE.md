# Governance

This note says plainly how CivicLevy is run today and how that is expected to change.

## Who decides today

CivicLevy has a single maintainer, the repository owner. They decide what the project builds, review and merge every change, cut releases and answer security reports.
There is no steering committee, foundation or paid team. Nothing in this note should be read as a larger structure than the one that exists.

## How decisions are made

- **Issues and pull requests.** Discussion happens in public on GitHub. Open an issue before a large change so the approach can be agreed first, as [CONTRIBUTING.md](CONTRIBUTING.md) asks. Small changes can go straight to a pull request.
- **Architecture decision records.** A decision that changes module boundaries, data ownership, event contracts or a rule the whole codebase relies on is written down as an ADR in [`docs/adr`](docs/adr/README.md), with its context, the decision and its consequences. An accepted ADR is changed only by a later ADR that says so.
- **Specifications.** The build specification and the backlogs under [`specs/`](specs/) say what behaviour is intended. When code and specification disagree, the specification wins and the conflict is raised in the pull request.
- **Disagreement.** The maintainer makes the final call and gives the reason in the issue or pull request. A decision can be reopened with new evidence.

## How the AI-assisted workflow is governed

Much of the code and many of the tests are written with AI coding agents under human direction, as the [README](README.md#provenance-and-ai-assistance) says. The rules are:

- Agents propose changes as ordinary pull requests. An agent never merges its own work and has no standing of its own in this project.
- Every change, whoever or whatever wrote it, passes the same gates before it merges: gofmt, go vet, golangci-lint, the full PostgreSQL test suite and the SonarQube Cloud quality gate with no open issues. These checks are not skipped, retried away or relaxed to get a change through.
- The maintainer is accountable for everything that merges, including agent-written code. Contributors who use an agent are accountable for their own pull requests in the same way, as [CONTRIBUTING.md](CONTRIBUTING.md#pull-requests) states.
- Changes that decide tax outcomes need an independent human tax expert, and agent review cannot stand in for one (see [tax rule review](CONTRIBUTING.md#tax-rule-review)).
- Only synthetic data is used. The history shows how each change was made.

## Becoming a maintainer

There is no fixed quota or timetable. A contributor can become a maintainer by showing, over time, that they:

- land changes that pass review with few corrections and follow [ARCHITECTURE.md](ARCHITECTURE.md);
- review other people's pull requests carefully and kindly;
- keep to the [Code of Conduct](CODE_OF_CONDUCT.md) and the rules on synthetic data and security reports.

The maintainer proposes the invitation in a public issue or invites a contributor who asks for it. A new maintainer gets merge rights, takes part in decisions and is named in this file.
Maintainers who stop being active can step back, and their rights are then removed.

## Protecting the licence and the country-pack boundary

- **Licence.** CivicLevy is licensed under the [Apache License 2.0](LICENSE). Contributions come in under the same licence and there is no contributor agreement that would let the project be relicensed privately. A proposal to change the licence would need a public issue and the agreement of the contributors affected.
- **Country packs.** Country law lives in the country pack, never in Go code ([ARCHITECTURE.md](ARCHITECTURE.md#country-rules-come-from-the-pack)). The only pack shipped is the fictional Republic of Example, and nothing here claims to describe a real country's law. A pack for a real jurisdiction is added only through the pack seam, with the independent tax expert sign-off that [CONTRIBUTING.md](CONTRIBUTING.md#tax-rule-review) requires, and its legal sources and approvals stay in the adopting team's own records.
- **Claims.** Standards and certification references describe intended mappings. They do not establish certification, regulatory compliance or endorsement, and the project does not say they do.

## Security and conduct

Vulnerabilities are reported privately as described in [SECURITY.md](SECURITY.md). Conduct reports follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## How this will change

This is a single-maintainer project and this note will widen as contributors join. When there is more than one maintainer, expect written rules for review sign-off, for releasing and for resolving a disagreement between maintainers. Changes to this file are made by pull request like any other change.

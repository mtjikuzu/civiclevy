# Security policy

## Supported versions

CivicLevy is in early development and has no tagged releases. Only the current `main` branch is supported; security fixes land there.
The project is not ready for live data, and the demonstration country pack is fictional.

## Reporting a vulnerability

Please do not open a public issue for a security problem.

Report it privately through GitHub private vulnerability reporting:

1. Go to the [Security tab of the repository](https://github.com/mtjikuzu/civiclevy/security).
2. Choose **Report a vulnerability** and describe the problem.

Please include what you found, the affected route, package or commit, steps to reproduce, and the impact you expect. Use synthetic data only; do not include real personal or tax data.

You can expect an acknowledgement as soon as a maintainer is able to respond, then updates as the issue is assessed and fixed. This is a volunteer-run project, so we cannot promise fixed response times. We will credit reporters in the advisory unless you ask us not to.

## Scope

In scope: the Go service and its HTTP API, authentication and authorisation checks, separation of duties, office scoping, audit history, the handling of protected fields, and the SQL migrations.

Out of scope: vulnerabilities in third-party dependencies that are not exploitable through CivicLevy (report those upstream), and the synthetic principals feature, which is a local evaluation aid that must stay disabled outside local use.

# Hosting a public demo

This kit puts the one-command demo (`make demo`, see the README's "Try the demo") on a machine that stays up, so you can link to it from an application or a web page. It adds a rate-limiting reverse proxy, resource caps, restart policies and a nightly reset. It does not name any host, domain or account: everything specific to your machine stays on your machine.

All the demo's data is fictional and its safety rests on that. The service runs with synthetic principals (a request header chooses which fictional officer you are, with no password), a demonstration clock, a simulated Payments sender and a stand-in virus scanner. Never put real data in it, and do not reuse this kit for anything but a demonstration.

## What it runs

```text
visitor -> your tunnel or TLS front end -> 127.0.0.1:8080 -> proxy -> civiclevy -> db
```

| Container | What it does | Memory cap | CPU cap |
| --- | --- | --- | --- |
| `proxy` | nginx. The only published port, on the loopback interface. Serves the landing page and the API description, forwards an allowlist of paths to the service, and rate-limits. | 128 MiB | 0.5 |
| `civiclevy` | The service. Reachable on the compose network only. | 1 GiB | 1.5 |
| `db` | PostgreSQL 18 with no password, no published port, and its data in memory (tmpfs, 1 GiB). | 1.5 GiB | 1.0 |

The caps add up to 2.6 GiB and 3 CPUs, which leaves clear headroom on a 4 CPU, 8 GB machine for the operating system and a tunnel agent. Containers restart unless stopped, so they return after a crash and after a reboot (the database comes back empty after a reboot, because it lives in memory; the next nightly reset also restores the demo clock). Logs rotate at 10 MiB, three files.

The proxy is the public surface. A visitor can reach:

- `/`: a short page that says what the demo is, that all data is fictional, that it resets nightly, and how to try it. Its source is [`site/index.html`](site/index.html).
- `/openapi.yaml` and `/guide.md`: the API description and guide from the checkout the demo was built from.
- `/healthz`, `/readyz`, `/lookup`, `/register`, `/register/micro`, `/register/ussd`, `/credentials/status`, `/v/{serial}` and everything under `/api/v1/`, forwarded to the service. Bulk import under `/api/v1/migrations/` is refused.

Anything else answers `404` from the proxy. The service has no metrics, profiling or debug route, and the allowlist keeps it that way if one is ever added.

### Rate limits

All limits are per client and are set in [`nginx.conf`](nginx.conf); over a limit the proxy answers `429` with a `Retry-After` header.

- Any request: 20 per second with a burst of 40, and at most 20 open connections.
- Writes (`POST`, `PUT`, `PATCH`, `DELETE`): 5 per second per client with a burst of 20, and 30 per second across all clients with a burst of 60. This bounds how fast a visitor can fill the in-memory database.
- Request bodies are capped at 1 MiB, and slow clients are cut off after 10 seconds.

The limits are loose enough that the guided walkthrough runs through the proxy without a single `429`. Behind a tunnel, the client address is read from the `CF-Connecting-IP` header, which is safe only because the proxy listens on loopback and so only the local tunnel agent can reach it. If your front end sets a different header, change the first `map` in `nginx.conf`. The service's own public lookup limiter sees the proxy's address for every visitor, so it behaves as one shared limit for the whole demo.

## Install

You need Docker with Compose 2.24 or later (for `!reset`), outbound network access for the first build, and a front end that can forward to a loopback port. The first build downloads the base images and Go modules and takes a few minutes.

1. Put the repository where the machine can keep it, for example `/opt/civiclevy`.
2. Start the demo:

   ```sh
   demo/hosting/reset.sh
   ```

   It removes any old containers and database, starts a fresh stack and waits until every container is healthy. Set `CIVICLEVY_DEMO_PORT` to use a loopback port other than 8080.

   If the build cannot resolve names such as `proxy.golang.org`, the machine is probably using a `docker-container` buildx builder that does not inherit its DNS. Build once with the default builder, then run the script: `BUILDX_BUILDER=default docker compose -f demo/compose.yaml -f demo/hosting/compose.yaml build`.
3. Point your tunnel or front end at `http://127.0.0.1:8080`.
4. Install the nightly reset. The unit expects the repository at `/opt/civiclevy`; if it is elsewhere, change `ExecStart` with `systemctl edit`.

   ```sh
   sudo install -m 0644 demo/hosting/systemd/civiclevy-demo-reset.service demo/hosting/systemd/civiclevy-demo-reset.timer /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now civiclevy-demo-reset.timer
   ```

   The timer runs at 03:00 UTC. A reset takes about half a minute, during which visitors get a `503` with a `Retry-After` header. If you change the port, set `CIVICLEVY_DEMO_PORT` in the unit with `systemctl edit`.

To deploy a new revision, update the checkout and run `docker compose -f demo/compose.yaml -f demo/hosting/compose.yaml build`, then `demo/hosting/reset.sh`.

## What a reset does

`reset.sh` runs `docker compose down --volumes` and then `up --wait`. That deletes the in-memory database, and the service recreates its schema and loads the fictional country pack when it starts, so there is nothing to seed. The demonstration clock is a file inside the service container, so the new container has it back at 15 December 2026. A lock stops two resets overlapping. It exits non-zero, with the container logs, if the stack does not become healthy.

## What a visitor can and cannot do

A visitor can use every documented route as any fictional officer: register a taxpayer, review and approve it, activate VAT, and read the results. They cannot move the demo clock, because it is a file inside the server and no route changes it. So the walkthrough steps that need a closed VAT period (filing, payment, closure) cannot be driven from outside. The operator can run the whole walkthrough against the hosted service from the machine it runs on, which also leaves a used-up database until the next reset:

```sh
docker compose -f demo/compose.yaml -f demo/hosting/compose.yaml exec -T civiclevy civiclevy-demo walkthrough -server http://proxy:8080
```

Run `demo/hosting/reset.sh` afterwards so the next visitor finds a fresh demo.

## Checks

`demo/hosting/check.sh` needs no running stack. It runs shellcheck on the scripts, merges the compose files and asserts that only the proxy publishes a port, only on loopback, and that every container has memory and CPU caps and a restart policy, validates `nginx.conf` with the pinned nginx image, and verifies the systemd units where `systemd-analyze` is available. CI runs it on every change. Set `DEMO_PROXY_IMAGE` to pull the proxy image from a mirror.

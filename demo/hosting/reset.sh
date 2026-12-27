#!/bin/sh
# Wipe a hosted public demo back to fresh fictional state and start it again.
#
# It removes every container and the in-memory database, then starts the stack
# from the images already built, so the database is empty and the service
# recreates the demo clock file from the image (15 December 2026). Nothing else
# needs seeding: the service applies its own schema and loads its fictional
# country pack at start. Visitors see the demo unavailable for about half a
# minute while it runs.
#
# Run it from anywhere, as a user that can use Docker:
#
#   demo/hosting/reset.sh
#
# Set CIVICLEVY_DEMO_PORT to publish the proxy on another loopback port. The
# first run builds the service image, which needs network access; later runs
# reuse it. Set DEMO_RESET_LOCK to move the lock file.

set -eu

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

lock=${DEMO_RESET_LOCK:-${TMPDIR:-/tmp}/civiclevy-demo-reset.lock}
exec 9>"$lock"
if ! flock --nonblock 9; then
	echo "reset.sh: another reset is already running" >&2
	exit 1
fi

compose() {
	docker compose \
		--file "$repo/demo/compose.yaml" \
		--file "$here/compose.yaml" \
		"$@"
}

echo "reset.sh: removing the demo containers and database"
compose down --volumes --remove-orphans

echo "reset.sh: starting a fresh demo"
if ! compose up --detach --wait; then
	compose ps --all >&2 || true
	compose logs --tail=40 >&2 || true
	echo "reset.sh: the demo did not become healthy" >&2
	exit 1
fi

# The compose health checks cover the database, the service and the proxy. Ask
# the service once more through the proxy, which is the path visitors use, and
# confirm the clock is back at its seed.
compose exec -T proxy wget --quiet --output-document=- http://127.0.0.1:8080/readyz >/dev/null
clock=$(compose exec -T civiclevy cat /demo/clock)
echo "reset.sh: ready; demo clock is $clock"

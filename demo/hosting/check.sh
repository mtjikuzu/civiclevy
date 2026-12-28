#!/bin/sh
# Checks for the public-demo hosting kit that need no running stack: the shell
# scripts are shellcheck-clean, the compose files merge, the proxy configuration
# is valid, and the systemd units parse. CI runs it on every change.
#
#   demo/hosting/check.sh
#
# Needs shellcheck, Docker with the compose plugin, and the proxy image. Set
# DEMO_PROXY_IMAGE to pull the image from a mirror.

set -eu

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
echo "check.sh: shellcheck"
shellcheck "$here/reset.sh" "$here/check.sh"

echo "check.sh: the compose files merge"
merged=$(docker compose \
	--file "$repo/demo/compose.yaml" \
	--file "$here/compose.yaml" \
	config --format json)
# Only the proxy publishes a port, and only on loopback; every container is capped.
printf '%s' "$merged" | python3 -I -c '
import json, os, sys
services = json.load(sys.stdin)["services"]
assert set(services) == {"db", "civiclevy", "proxy"}, sorted(services)
for name, service in services.items():
    assert service.get("mem_limit"), name + " has no memory limit"
    assert service.get("cpus"), name + " has no CPU limit"
    assert service.get("restart") == "unless-stopped", name + " does not restart"
    for port in service.get("ports", []):
        assert name == "proxy" and port.get("host_ip") == "127.0.0.1", name + " publishes a port beyond loopback"
assert services["proxy"].get("ports"), "the proxy publishes nothing"
for volume in services["proxy"]["volumes"]:
    if volume["type"] == "bind":
        assert os.path.exists(volume["source"]), "missing mount source " + volume["source"]
'
image=$(printf '%s' "$merged" | python3 -I -c 'import json, sys; print(json.load(sys.stdin)["services"]["proxy"]["image"])')

echo "check.sh: proxy configuration"
docker run --rm --user 101:101 --read-only --tmpfs /tmp \
	--volume "$here/nginx.conf:/etc/nginx/nginx.conf:ro" \
	"$image" nginx -t

if command -v systemd-analyze >/dev/null 2>&1; then
	echo "check.sh: systemd units"
	# Only the syntax is checked; the install path in ExecStart need not exist here.
	systemd-analyze verify --man=no "$here"/systemd/*.service "$here"/systemd/*.timer 2>&1 |
		grep -v -e 'Command .* is not executable' -e 'No such file or directory' || true
fi

echo "check.sh: ok"

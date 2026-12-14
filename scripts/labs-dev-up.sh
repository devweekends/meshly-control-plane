#!/bin/bash
# A control plane and one lab machine on this Linux machine, for working on
# labs (contracts/labs-api.yaml): run it inside a Linux machine or VM with
# KVM (on a Mac with an M3 or later and macOS 15 or later: a Lima VM with
# nested virtualization, like the one the Meshly app makes). Both run as
# transient systemd services; the last line printed is a Labs API service key.
# Then, on any machine that reaches port 9080:
#
#   node sdk/labs-js/examples/try-labs.mjs "$PWD/sdk/labs-js/dist" cck_...
#
# Needs, built for this machine's CPU into bin/ (GOOS=linux GOARCH=amd64 or
# arm64, CGO_ENABLED=0): controlplane, agent and labguest. And:
#   FC      the firecracker binary
#   JAILER  Firecracker's jailer (default: jailer beside FC); every lab machine
#           runs jailed in a Podman container. LABS_JAIL=false runs them as
#           root on the host instead
#   KERNEL  an uncompressed guest kernel (vmlinux) with vsock
#   DB      PostgreSQL, default postgres://cc:cc@127.0.0.1:5432/cc_labs (the
#           user may create databases; the database is made anew each run)
#   ROOTFS  optional: an ext4 root filesystem with bash, the dev lab image
#           file:///var/lib/labs-dev/images/ubuntu:24.04 (try-labs.mjs's labs)
#   LABS_VM_IMAGES  optional: container images vm: true labs get loaded into
#           Docker, comma-separated (for example docker.io/library/busybox:1.36);
#           unset, the agent's default: the six Edorax's Docker labs use
#           (about 120 MB to download when a VM lab's image is first made)
# Lab images come from registries through Podman (install it), or as files.
# Usage: scripts/labs-dev-up.sh          start, or start again from scratch
#        scripts/labs-dev-up.sh down     stop both
set -euo pipefail
cd "$(dirname "$0")/.."
B="$(pwd)/bin"
S=/var/lib/labs-dev
DB=${DB:-postgres://cc:cc@127.0.0.1:5432/cc_labs}
ADMIN=admin-dev
stop() {
	sudo systemctl stop labs-dev-agent labs-dev-cp 2>/dev/null || true
	sudo systemctl reset-failed labs-dev-agent labs-dev-cp 2>/dev/null || true
}
if [ "${1:-}" = down ]; then
	stop
	exit 0
fi
: "${FC:?set FC to the firecracker binary}" "${KERNEL:?set KERNEL to a guest kernel}"
for f in controlplane agent labguest; do [ -x "$B/$f" ] || { echo "build $f into bin/ first" >&2; exit 1; }; done
stop
name=${DB##*/}
psql "${DB%/*}/postgres" -qc "DROP DATABASE IF EXISTS $name" >/dev/null
psql "${DB%/*}/postgres" -qc "CREATE DATABASE $name" >/dev/null
sudo mkdir -p "$S/images" "$S/agent"
sudo rm -f "$S/agent/identity.json" "$S/agent/state.json" # a new database: the machine joins again
# The dev lab image, named like a pinned image (labs need a tag or a digest).
[ -z "${ROOTFS:-}" ] || sudo cp --sparse=always "$ROOTFS" "$S/images/ubuntu:24.04"

sudo systemd-run --quiet --unit labs-dev-cp --property=WorkingDirectory=/tmp "$B/controlplane" \
	-addr 0.0.0.0:9080 -database-url "$DB" -admin-token "$ADMIN" -public-url http://127.0.0.1:9080 \
	-piko-secret dev -secrets-key MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY= -metrics-db /tmp/labs-dev-metrics.db -hold 2s
api() { curl -fsS -H "Authorization: Bearer $ADMIN" -H 'Content-Type: application/json' "$@"; }
for _ in $(seq 1 50); do api -o /dev/null http://127.0.0.1:9080/v1/info && break; sleep 0.2; done
join=$(api -X POST http://127.0.0.1:9080/v1/keys -d '{"uses":1,"ttl_hours":1}' | python3 -c 'import json,sys; print(json.load(sys.stdin)["key"])')

# A labs-only machine runs no containers: -runtime /bin/true lists none.
sudo systemd-run --quiet --unit labs-dev-agent "$B/agent" -cp http://127.0.0.1:9080 -key "$join" -name lab-1 \
	-state-dir "$S/agent" -runtime /bin/true -local "" -cpu 4000 -mem 4096 \
	-labs-firecracker "$FC" -labs-jailer "${JAILER:-$(dirname "$FC")/jailer}" -labs-jail="${LABS_JAIL:-true}" \
	-labs-kernel "$KERNEL" -labs-guest "$B/labguest" -labs-local-images "$S/images" \
	${LABS_VM_IMAGES+-labs-vm-images "$LABS_VM_IMAGES"} -labs-share
for _ in $(seq 1 100); do
	[ "$(psql "$DB" -tAc "SELECT count(*) FROM machines WHERE labs AND role = 'labs' AND status = 'online'" 2>/dev/null)" = 1 ] && break
	sleep 0.2
done
psql "$DB" -tAc "SELECT name, status, role, labs, arch, labs_error FROM machines"
api -X POST http://127.0.0.1:9080/v1/lab-keys -d '{"name":"dev"}' | python3 -c 'import json,sys; print(json.load(sys.stdin)["key"])'

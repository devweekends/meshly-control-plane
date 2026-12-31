#!/bin/bash
# release-bundle.sh OUT COMMIT: put what the live server installs in the new
# folder OUT: the control plane built from this checkout, the files of the
# meshly-agent release named in scripts/ops/agent-release, VERSION (that
# release's name, decision 0057), COMMIT, and SHA256SUMS over all of them.
# CI's release job runs it, and meshly-deploy.sh installs the result.
set -euo pipefail
[ $# = 2 ] || { echo "usage: release-bundle.sh OUT COMMIT" >&2; exit 2; }
out=$1 commit=$2
root=$(cd "$(dirname "$0")/../.." && pwd)
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "COMMIT must be a full commit ID" >&2; exit 1; }

pin() { sed -n "s/^$1=//p" "$root/scripts/ops/agent-release"; }
version=$(pin AGENT_RELEASE)
sums=$(pin AGENT_SUMS_SHA256)
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "AGENT_RELEASE isn't a release such as v0.2.0" >&2; exit 1; }
[[ $sums =~ ^[0-9a-f]{64}$ ]] || { echo "AGENT_SUMS_SHA256 isn't a SHA-256" >&2; exit 1; }

mkdir "$out" # fails if it exists: a leftover file would end up in the bundle
out=$(cd "$out" && pwd)

fetch() { # fetch NAME: one file of the agent's release
  curl --fail --silent --show-error --location --proto =https --proto-redir =https \
    --retry 3 --connect-timeout 10 --max-time 300 -o "$out/$1" \
    "https://github.com/devweekends/meshly-agent/releases/download/$version/$1"
}

# The pin covers the list, and the list covers every file.
fetch SHA256SUMS.txt
echo "$sums  $out/SHA256SUMS.txt" | sha256sum -c - >/dev/null ||
  { echo "SHA256SUMS.txt of $version isn't the one in scripts/ops/agent-release" >&2; exit 1; }
while read -r _ name; do
  [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || { echo "odd file name in SHA256SUMS.txt: $name" >&2; exit 1; }
  fetch "$name"
done <"$out/SHA256SUMS.txt"
(cd "$out" && sha256sum -c SHA256SUMS.txt)
rm "$out/SHA256SUMS.txt"

(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o "$out/controlplane" ./cmd/controlplane)
echo "$version" >"$out/VERSION"
echo "$commit" >"$out/COMMIT"
# Written outside OUT first, so the list doesn't hold itself.
list=$(cd "$out" && sha256sum -- *)
printf '%s\n' "$list" >"$out/SHA256SUMS"
echo "bundle: control plane ${commit:0:7} with meshly-agent $version"

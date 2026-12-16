#!/bin/bash
# Build the control plane, the admin CLI and the agent (from a meshly-agent
# checkout next to this one, or MESHLY_AGENT) inside WSL into /opt/fyp/bin.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=0 GOFLAGS=-mod=mod GOCACHE=/root/.cache/go-build GOPATH=/root/go
mkdir -p /opt/fyp/bin
[ -f go.sum ] || go mod tidy
go build -o /opt/fyp/bin/ ./cmd/controlplane ./cmd/fyp
(cd "${MESHLY_AGENT:-../meshly-agent}" && go build -o /opt/fyp/bin/ ./cmd/agent)
ln -sf /opt/fyp/bin/fyp /usr/local/bin/fyp
echo "built: $(ls /opt/fyp/bin | tr '\n' ' ')"

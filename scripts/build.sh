#!/bin/bash
# Build the control plane, agent and CLI inside WSL into /opt/fyp/bin.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=0 GOFLAGS=-mod=mod GOCACHE=/root/.cache/go-build GOPATH=/root/go
mkdir -p /opt/fyp/bin
[ -f go.sum ] || go mod tidy
go build -o /opt/fyp/bin/ ./cmd/controlplane ./cmd/agent ./cmd/fyp
ln -sf /opt/fyp/bin/fyp /usr/local/bin/fyp
echo "built: $(ls /opt/fyp/bin | tr '\n' ' ')"

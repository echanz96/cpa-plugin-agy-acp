#!/usr/bin/env bash
# Build the CLIProxyAPI dynamic plugin.
# Requires Go 1.26.10+ (CLIProxyAPI v8.1.14 needs it).
set -euo pipefail
cd "$(dirname "$0")"
go mod tidy
CGO_ENABLED=1 go build -buildmode=c-shared -o agy-acp.so .
echo "built: $(pwd)/agy-acp.so"

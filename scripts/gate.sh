#!/usr/bin/env bash
# Local gate before committing to main: formatting, vet, unit/contract tests, and thin-client boundary check.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

unfmt="$(gofmt -l .)"
if [ -n "$unfmt" ]; then
	echo "gate: unformatted Go files:" >&2
	printf '%s
' "$unfmt" >&2
	exit 1
fi

go vet ./...
go test -count=1 -race ./...
bash scripts/check-desktop.sh
echo "gate: ok"

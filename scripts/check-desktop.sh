#!/usr/bin/env bash
# Verifies that the desktop build is a thin client over the buildytech/factory Execution Plane contract:
# no server/, protocol/, internal/gopin, internal/rustpin, or local agent runtime packages linked.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
exe="${1:-}"
mod="$(go list -m)"
deps="$(go list -f '{{range .Deps}}{{println .}}{{end}}' ./desktop/cmd/vibechat)"
bad="$(printf '%s
' "$deps" | grep -E "^$mod/(server|protocol|internal/gopin|internal/rustpin)(/|$)" || true)"
if [ -n "$bad" ]; then
	echo "check-desktop: desktop links forbidden package(s):" >&2
	printf '%s
' "$bad" >&2
	exit 1
fi
if [ -n "$exe" ] && [ -f "$exe" ]; then
	if strings "$exe" | grep -qE "vibechat-desktop/(server|protocol|internal/gopin|internal/rustpin)"; then
		echo "check-desktop: binary $exe contains forbidden package markers" >&2
		exit 1
	fi
fi
echo "check-desktop: ok"

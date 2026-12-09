package provision

import "strings"

// ValidEgressLine reports whether s is an egress allowlist line: a host name, or name:port (ADR 0025).
func ValidEgressLine(s string) bool { return domainRe.MatchString(s) }

// EgressAllowScript (ADR 0026) runs on the host as root: it appends the allowlist lines read from stdin (one per
// line, already validated by the caller and checked again here) to /etc/vibechat/egress.domains when missing, then
// runs vibechat-egress, which rewrites the ACL and the container's /etc/hosts. Lines already present are reported.
const EgressAllowScript = `#!/bin/bash
set -euo pipefail
etc="${VIBECHAT_EGRESS_ETC:-/etc/vibechat}"
f="$etc/egress.domains"
apply="${VIBECHAT_EGRESS_APPLY:-/usr/local/sbin/vibechat-egress}"
if [ ! -f "$f" ] || [ ! -x "$apply" ]; then
	echo "egress-allow: this host has no egress allowlist of the setup wizard ($f)" >&2
	exit 3
fi
re='^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+(:[1-9][0-9]{0,4})?$'
changed=0
while IFS= read -r h; do
	[ -z "$h" ] && continue
	if ! [[ "$h" =~ $re ]]; then
		echo "egress-allow: refused $h (not a host name)" >&2
		exit 4
	fi
	if grep -qxF -- "$h" "$f"; then
		echo "already $h"
	else
		printf '%s\n' "$h" >> "$f"
		echo "added $h"
		changed=1
	fi
done
"$apply"
echo "egress-allow: changed=$changed"
`

// ParseEgressAllowOutput reads the "added x" / "already x" lines of EgressAllowScript.
func ParseEgressAllowOutput(out string) (added, already []string) {
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		switch f[0] {
		case "added":
			added = append(added, f[1])
		case "already":
			already = append(already, f[1])
		}
	}
	return added, already
}

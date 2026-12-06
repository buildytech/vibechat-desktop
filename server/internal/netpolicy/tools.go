package netpolicy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// UI8KitCLI is the ui8kit CLI the host runs for `ui8kit add` (3.7.2 tells a network failure from a missing item; 3.7.3 works with the read-only home of the tools jail).
const UI8KitCLI = "ui8kit@3.7.3"

// Limits of one install request.
const (
	MaxItems = 30
	MaxArgs  = 40
)

var (
	// ItemRe is a registry item name ("input", "kit-input", "lib/utils").
	ItemRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}(/[a-z0-9][a-z0-9-]{0,80})?$`)
	versionRe = regexp.MustCompile(`^[A-Za-z0-9.^~=+-]{1,64}$`)
	// ArgRe is what the helper script lets through (no shell or JSON metacharacters).
	ArgRe = regexp.MustCompile(`^[A-Za-z0-9@/._:^~=+-]{1,256}$`)
)

// ErrToolOff is a tool turned off in the project's settings.
var ErrToolOff = errors.New("turned off in this project's Network & tools settings")

// Command checks one install request (the helper's arguments) against the policy and the project, and answers the
// argv the host runs in the work folder (outside the agent's sandbox, with network). Errors are meant for the agent.
func (p Policy) Command(args []string, f NoteFacts) ([]string, error) {
	if len(args) == 0 {
		return nil, errors.New("usage: ui8kit add <item>... | bun add <package>[@<version>]... | font <family> [--variable]")
	}
	if len(args) > MaxArgs {
		return nil, fmt.Errorf("too many arguments (at most %d)", MaxArgs)
	}
	for _, a := range args {
		if !ArgRe.MatchString(a) {
			return nil, fmt.Errorf("unsupported argument %q", a)
		}
	}
	switch args[0] {
	case "ui8kit":
		if !p.Tools.UI8Kit {
			return nil, fmt.Errorf("ui8kit add is %w", ErrToolOff)
		}
		if !f.UI8Kit {
			return nil, errors.New("this project has no ui8kit.config.json")
		}
		if len(args) < 3 || args[1] != "add" {
			return nil, errors.New("usage: ui8kit add <item> [<item>...]")
		}
		items := args[2:]
		if len(items) > MaxItems {
			return nil, fmt.Errorf("too many items (at most %d)", MaxItems)
		}
		for _, it := range items {
			if !ItemRe.MatchString(it) {
				return nil, fmt.Errorf("invalid item name %q", it)
			}
		}
		// --no-cache: the tools jail mounts HOME read-only, so the CLI could not refresh ~/.ui8kit/cache and would
		// answer from a stale index (an item added to the registry since reads as "not found").
		return append(append([]string{"bun", "x", UI8KitCLI, "add"}, items...), "--yes", "--no-cache"), nil
	case "bun":
		if !p.Tools.BunAdd {
			return nil, fmt.Errorf("bun add is %w", ErrToolOff)
		}
		if !f.NPM {
			return nil, errors.New("this project has no package.json")
		}
		if len(args) < 3 || args[1] != "add" {
			return nil, errors.New("usage: bun add [--dev] <package>[@<version>] ...")
		}
		argv := []string{"bun", "add"}
		n := 0
		for _, a := range args[2:] {
			switch a {
			case "-d", "-D", "--dev":
				argv = append(argv, "--dev")
				continue
			case "--exact", "-E":
				argv = append(argv, "--exact")
				continue
			}
			name, version := splitSpec(a)
			if !PackageNameRe.MatchString(name) || (version != "" && !versionRe.MatchString(version)) {
				return nil, fmt.Errorf("invalid package %q", a)
			}
			if !p.AllowsPackage(name) {
				return nil, fmt.Errorf("package %s is not on this project's allowlist (the user can add it in Network & tools)", name)
			}
			argv = append(argv, a)
			n++
		}
		if n == 0 {
			return nil, errors.New("usage: bun add [--dev] <package>[@<version>] ...")
		}
		if n > MaxItems {
			return nil, fmt.Errorf("too many packages (at most %d)", MaxItems)
		}
		return argv, nil
	case "font":
		if !p.Tools.Fonts {
			return nil, fmt.Errorf("font installs are %w", ErrToolOff)
		}
		if !f.NPM {
			return nil, errors.New("this project has no package.json")
		}
		rest := args[1:]
		scope := "@fontsource/"
		var fam []string
		for _, a := range rest {
			if a == "--variable" {
				scope = "@fontsource-variable/"
				continue
			}
			fam = append(fam, strings.ToLower(a))
		}
		if len(fam) != 1 || !FontFamilyRe.MatchString(fam[0]) {
			return nil, errors.New("usage: font <family> [--variable], the family as @fontsource names it (ibm-plex-sans)")
		}
		if !p.AllowsFont(fam[0]) {
			return nil, fmt.Errorf("font %s is not on this project's font allowlist", fam[0])
		}
		return []string{"bun", "add", scope + fam[0]}, nil
	}
	return nil, fmt.Errorf("unknown tool %q (ui8kit, bun or font)", args[0])
}

// splitSpec splits "name@version" ("@scope/name@1.2" too).
func splitSpec(s string) (name, version string) {
	if i := strings.LastIndex(s, "@"); i > 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// InstallHelper is the POSIX sh helper the host writes to InstallScript in the work folder before every run. It puts
// a request into .vibechat/install/, waits for the host's answer (the tool's output and exit code) and prints it. The
// host checks every request again (Command); the helper only keeps shell and JSON metacharacters out.
const InstallHelper = `#!/bin/sh
# VibeChat host install helper, written by the host before every run (do not edit; see the host note).
#   sh .vibechat/install.sh ui8kit add <item> [<item>...]
#   sh .vibechat/install.sh bun add [--dev] <package>[@<version>] ...
#   sh .vibechat/install.sh font <family> [--variable]
# The host, which has network, runs the tool outside the sandbox in this work folder and answers here.
set -eu
dir="$(cd "$(dirname "$0")" && pwd)/install"
if [ "$#" -lt 1 ]; then sed -n '3,5p' "$0"; exit 2; fi
for a in "$@"; do
  case "$a" in
    ''|*[!A-Za-z0-9@/._:^~=+-]*) echo "install.sh: unsupported character in argument: $a" >&2; exit 2 ;;
  esac
done
mkdir -p "$dir"
id="$(date +%s)-$$"
json='{"args":['
sep=''
for a in "$@"; do json="$json$sep\"$a\""; sep=','; done
printf '%s]}\n' "$json" > "$dir/$id.tmp"
mv "$dir/$id.tmp" "$dir/$id.request.json"
echo "install.sh: waiting for the host: $*" >&2
i=0
while [ ! -f "$dir/$id.code" ]; do
  i=$((i + 1))
  if [ "$i" -gt 900 ]; then echo "install.sh: no answer from the host after 15 minutes (the run may have ended)" >&2; exit 1; fi
  sleep 1
done
[ -f "$dir/$id.out" ] && cat "$dir/$id.out"
code="$(cat "$dir/$id.code")"
rm -f "$dir/$id.out" "$dir/$id.code"
case "$code" in ''|*[!0-9]*) code=1 ;; esac
exit "$code"
`

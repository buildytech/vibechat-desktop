package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/buildytech/vibechat-desktop/internal/manifest"
)

// The Edition step (BUI-59): the configurator's edition.json (https://buildytech.github.io/configurator/) and the
// keys it names go to the server in the container: `factory-server edition apply --keys-stdin` writes contour.json,
// stores the keys in the data folder's credentials (0600, never in the environment, never in a script or a log line),
// installs the pinned Node and Pi it needs (downloaded here on the host, checked by the server: the container has no
// egress to nodejs.org) and keeps a copy of the edition. The egress step then adds the provider hosts the contour
// names (`factory-server egress-domains`, host:port when not 443). Without an edition the step does nothing.
//
// Safe to repeat on a server in use (ApplyEdition): projects, sites, the database, the token and the agent settings
// are not touched; the server restarts.

// Pinned Node and Pi loaded from the declarative toolchains.manifest.json
// (synced from buildytech/factory). The server checks the sha256 and sha512 integrity itself.
var (
	NodeURL string
	PiURL   string
)

func init() {
	m := manifest.MustDefault()
	if m.Runtimes.Pi != nil {
		PiURL = m.Runtimes.Pi.Tarball
		if m.Runtimes.Pi.NodeRuntime != nil {
			NodeURL = m.Runtimes.Pi.NodeRuntime.URL
		}
	}
}

// CursorKeyName is the Cursor key's name in an edition's key list (cursorSdk.keyEnv).
const CursorKeyName = "CURSOR_API_KEY"

var keyNameRe = regexp.MustCompile(`^(FACTORY|VIBECHAT)_[A-Z0-9_]{1,48}_KEY$`)

// maxEdition is the largest edition.json the app takes.
const maxEdition = 256 << 10

// EditionInfo is what the app reads from an edition.json (the server checks the rest, fail-closed).
type EditionInfo struct {
	Edition  string
	Profile  string
	Contour  string
	Pi       bool
	KeyNames []string // provider keys (with Pi) and CURSOR_API_KEY (with cursor-sdk), in order
}

// ParseEdition reads the parts of an edition.json the wizard needs: the runtimes and the key names.
func ParseEdition(raw []byte) (EditionInfo, error) {
	var info EditionInfo
	if len(raw) == 0 || len(raw) > maxEdition {
		return info, errors.New("edition.json is empty or larger than 256 KiB")
	}
	var e struct {
		SchemaVersion int      `json:"schemaVersion"`
		Edition       string   `json:"edition"`
		Profile       string   `json:"profile"`
		Contour       string   `json:"contour"`
		Runtimes      []string `json:"runtimes"`
		Providers     []struct {
			ID     string `json:"id"`
			KeyEnv string `json:"keyEnv"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return info, fmt.Errorf("edition.json: %v", err)
	}
	if e.SchemaVersion != 1 {
		return info, fmt.Errorf("edition.json: schemaVersion %d is not supported (1)", e.SchemaVersion)
	}
	switch e.Profile {
	case "private-server", "private-browser":
	default:
		return info, fmt.Errorf("edition.json: profile %q is not a private server edition (private-server or private-browser)", e.Profile)
	}
	info.Edition, info.Profile, info.Contour = e.Edition, e.Profile, e.Contour
	info.Pi = slices.Contains(e.Runtimes, "pi")
	if info.Pi {
		for _, p := range e.Providers {
			if !keyNameRe.MatchString(p.KeyEnv) {
				return info, fmt.Errorf("edition.json: provider %s: keyEnv %q is not VIBECHAT_<NAME>_KEY", p.ID, p.KeyEnv)
			}
			if !slices.Contains(info.KeyNames, p.KeyEnv) {
				info.KeyNames = append(info.KeyNames, p.KeyEnv)
			}
		}
	}
	if slices.Contains(e.Runtimes, "cursor-sdk") {
		info.KeyNames = append(info.KeyNames, CursorKeyName)
	}
	return info, nil
}

// checkEditionInput: the keys are exactly names of the edition, each one line without blanks inside.
func checkEditionInput(raw []byte, keys map[string]string) error {
	if len(raw) == 0 {
		if len(keys) > 0 {
			return errors.New("keys without an edition")
		}
		return nil
	}
	info, err := ParseEdition(raw)
	if err != nil {
		return err
	}
	for name, v := range keys {
		if !slices.Contains(info.KeyNames, name) {
			return fmt.Errorf("%s is not a key of this edition", name)
		}
		if strings.ContainsAny(v, "\r\n") || len(v) > 8192 {
			return fmt.Errorf("the value of %s is not one line", name)
		}
	}
	return nil
}

// keysStdin is the NAME=value lines for `edition apply --keys-stdin` (stdin only; never in a script).
func keysStdin(keys map[string]string) []byte {
	names := make([]string, 0, len(keys))
	for n, v := range keys {
		if strings.TrimSpace(v) != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		b.WriteString(n + "=" + strings.TrimSpace(keys[n]) + "\n")
	}
	return []byte(b.String())
}

// givenKeyNames are the key names of the edition that got a value in this run, in the edition's order. A key left
// empty is skipped: the server names it as not set yet and Pi lists only the providers whose key is stored.
func givenKeyNames(info EditionInfo, keys map[string]string) []string {
	var out []string
	for _, n := range info.KeyNames {
		if strings.TrimSpace(keys[n]) != "" {
			out = append(out, n)
		}
	}
	return out
}

func (w *wizard) editionVars() map[string]string {
	info, _ := ParseEdition(w.cfg.Edition)
	pi := "0"
	if info.Pi {
		pi = "1"
	}
	return map[string]string{
		// WANT is the file the server writes: the edition without surrounding space and one newline.
		"EDITION": string(w.cfg.Edition), "WANT": sha(strings.TrimSpace(string(w.cfg.Edition)) + "\n"), "PI": pi,
		"NODE_URL": NodeURL, "PI_URL": PiURL, "NAMES": strings.Join(givenKeyNames(info, w.cfg.Keys), " "),
	}
}

// editionCheck: the same edition is applied, Pi is installed for it and every key given in this run is stored.
const editionCheck = `
D=/var/lib/vibechat
ct() { incus exec "$C" -- "$@" </dev/null; }
got="$(ct sha256sum "$D/edition.json" 2>/dev/null | awk '{print $1}')" || exit 3
[ "$got" = "$WANT" ] || exit 3
if [ "$PI" = 1 ]; then
	ct test -x /opt/factory/node/bin/node || exit 3
	ct test -f /opt/factory/pi/.vibechat-pi.json || exit 3
fi
for n in $NAMES; do
	if [ "$n" = CURSOR_API_KEY ]; then
		ct test -s "$D/secrets/cursor-key" || exit 3
	else
		ct test -s "$D/secrets/credentials/$n" || ct test -s "/etc/vibechat/credentials/$n" || exit 3
	fi
done
`

// editionApply: stdin is the keys (NAME=value lines), passed straight to the server.
const editionApply = `
ct() { incus exec "$C" -- "$@" </dev/null; }
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
stage=/root/vibechat-pi-stage
ct rm -rf "$stage"
args=(--keys-stdin)
if [ "$PI" = 1 ]; then
	ct install -d -m 700 "$stage"
	for u in "$NODE_URL" "$PI_URL"; do
		curl -fsSL --retry 3 --connect-timeout 20 -o "$work/${u##*/}" "$u" || { echo "download of $u failed" >&2; exit 1; }
		incus file push -q "$work/${u##*/}" "$C$stage/${u##*/}"
	done
	args+=(--pi-from "$stage")
else
	args+=(--no-pi)
fi
printf '%s' "$EDITION" > "$work/edition.json"
incus file push -q --mode 0600 "$work/edition.json" "$C/root/vibechat-edition.json"
incus exec "$C" -- factory-server edition apply "${args[@]}" /root/vibechat-edition.json
ct rm -rf "$stage" /root/vibechat-edition.json
ct systemctl try-restart factory-server.service
`

func (w *wizard) editionStepCheck(ctx context.Context) (bool, error) {
	if len(w.cfg.Edition) == 0 {
		return true, nil
	}
	if w.cfg.ForceEdition && !w.editionApplied {
		return false, nil
	}
	return w.checkScript(ctx, script(StepEdition, "check", w.vars(w.editionVars()), editionCheck), nil)
}

func (w *wizard) editionStepApply(ctx context.Context) error {
	res, err := w.r.Run(ctx, script(StepEdition, "apply", w.vars(w.editionVars()), editionApply), keysStdin(w.cfg.Keys))
	if err != nil {
		return err
	}
	for _, l := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			w.h.Log("provision: edition: " + l)
		}
	}
	if res.Code != 0 {
		return fmt.Errorf("exit %d: %s", res.Code, tail(res.Stderr))
	}
	w.editionApplied = true
	return nil
}

// egressNames is the egress allowlist of this run: the defaults, the lines already on the host (a rerun keeps what
// was there) and, when this run carries an edition, the provider hosts of the contour it wrote.
const egressNamesBody = `
if [ -r /etc/vibechat/egress.domains ]; then grep -vE '^(#|$)' /etc/vibechat/egress.domains || true; fi
if [ "$EDITION_HOSTS" = 1 ]; then
	echo "# edition"
	incus exec "$C" -- runuser -u vibechat -- env VIBECHAT_DATA_DIR=/var/lib/vibechat factory-server egress-domains </dev/null
fi
`

func (w *wizard) egressDomains(ctx context.Context) ([]string, error) {
	if w.domains != nil {
		return w.domains, nil
	}
	ed := "0"
	if len(w.cfg.Edition) > 0 {
		ed = "1"
	}
	res, err := w.sh(ctx, script(StepEgress, "names", w.vars(map[string]string{"EDITION_HOSTS": ed}), egressNamesBody), nil)
	if err != nil {
		return nil, fmt.Errorf("egress names: %v", err)
	}
	out := append([]string(nil), w.cfg.Domains...)
	edition := false
	for _, l := range strings.Split(string(res.Stdout), "\n") {
		l = strings.TrimSpace(l)
		if l == "# edition" {
			edition = true
			continue
		}
		if l == "" || strings.HasPrefix(l, "#") || slices.Contains(out, l) {
			continue
		}
		if !domainRe.MatchString(l) {
			if edition {
				return nil, fmt.Errorf("the contour names %q, not a host name", l)
			}
			w.h.Log("provision: egress: dropped the line " + quote(l) + " of /etc/vibechat/egress.domains (not a host name)")
			continue
		}
		out = append(out, l)
	}
	w.domains = out
	return out, nil
}

func (w *wizard) egressStepCheck(ctx context.Context) (bool, error) {
	d, err := w.egressDomains(ctx)
	if err != nil {
		return false, err
	}
	return w.checkScript(ctx, script(StepEgress, "check", w.vars(w.egressVarsFor(d)), egressCheck), nil)
}

func (w *wizard) egressStepApply(ctx context.Context) error {
	d, err := w.egressDomains(ctx)
	if err != nil {
		return err
	}
	_, err = w.sh(ctx, script(StepEgress, "apply", w.vars(w.egressVarsFor(d)), egressApply(w.egressFilesFor(d))), nil)
	return err
}

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
	"github.com/buildytech/vibechat-desktop/server/internal/contour"
	"github.com/buildytech/vibechat-desktop/server/internal/credentials"
	"github.com/buildytech/vibechat-desktop/server/internal/providergw"
	"github.com/buildytech/vibechat-desktop/server/internal/secrets"
)

// piPaths are the contour's "pi" block: where ensure-pi installed Node and Pi ("" = the environment's).
type piPaths struct{ node, dir string }

// An edition (ADR 0003, docs/adr/0003-editions.md) is the configurator's edition.json. A private server applies it
// once: `vibechat-server edition apply edition.json` checks it (fail-closed) and writes the contour.json it implies.
// SaaS editions are refused here: their cells get contour.json from the control plane.

var editionKeyEnv = regexp.MustCompile(`^VIBECHAT_[A-Z0-9_]{1,48}_KEY$`)

type editionModel struct {
	ID            string          `json:"id"`
	Label         string          `json:"label"`
	Upstream      string          `json:"upstream,omitempty"`
	ContextWindow int             `json:"contextWindow,omitempty"`
	MaxTokens     int             `json:"maxTokens,omitempty"`
	Price         json.RawMessage `json:"price,omitempty"` // the control plane's; not part of a cell's contour
}

type editionProvider struct {
	ID           string            `json:"id"`
	Label        string            `json:"label,omitempty"`
	Jurisdiction string            `json:"jurisdiction"`
	BaseURL      string            `json:"baseUrl"`
	KeyEnv       string            `json:"keyEnv"`
	Headers      map[string]string `json:"headers,omitempty"`
	Quirks       json.RawMessage   `json:"quirks,omitempty"`
	Body         json.RawMessage   `json:"body,omitempty"`
	Models       []editionModel    `json:"models"`
	// GigaChat marks Sber's GigaChat API (its own OAuth with an authorization key and scope, the Russian Trusted Root
	// CA built in): written as the contour's "gigachat" block, not as an "openai" one. Private editions only.
	GigaChat *editionGigaChat `json:"gigachat,omitempty"`
}

type editionGigaChat struct {
	Scope string `json:"scope"` // GIGACHAT_API_PERS, GIGACHAT_API_B2B or GIGACHAT_API_CORP
}

// edition is the part of edition.json a server reads; the SaaS keys are accepted only to be refused by profile.
type edition struct {
	SchemaVersion int               `json:"schemaVersion"`
	Edition       string            `json:"edition"`
	Profile       string            `json:"profile"`
	Contour       string            `json:"contour"`
	DataRegion    string            `json:"dataRegion"`
	Channel       string            `json:"channel"`
	Runtimes      []string          `json:"runtimes"`
	Providers     []editionProvider `json:"providers"`
	Templates     []string          `json:"templates"`
	Branding      json.RawMessage   `json:"branding,omitempty"`
	Legal         json.RawMessage   `json:"legal,omitempty"`
	License       string            `json:"license,omitempty"`   // regular | extended (ADR 0004)
	Security      string            `json:"security,omitempty"`  // basic | hardware | max (ADR 0004)
	CursorSdk     json.RawMessage   `json:"cursorSdk,omitempty"` // {keyEnv: CURSOR_API_KEY}, private + cursor-sdk
	Auth          json.RawMessage   `json:"auth,omitempty"`
	Access        json.RawMessage   `json:"access,omitempty"`
	Billing       json.RawMessage   `json:"billing,omitempty"`
	Plans         json.RawMessage   `json:"plans,omitempty"`
	CreditPacks   json.RawMessage   `json:"creditPacks,omitempty"`
}

// parseEdition decodes edition.json strictly and applies the ADR's rules; any doubt is an error.
func parseEdition(raw []byte) (edition, error) {
	var e edition
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return e, fmt.Errorf("edition.json: %w", err)
	}
	if e.SchemaVersion != 1 {
		return e, fmt.Errorf("edition.json: schemaVersion %d is not supported (1)", e.SchemaVersion)
	}
	switch e.Profile {
	case "private-server", "private-browser":
	case "saas-ru", "saas-eu":
		return e, fmt.Errorf("edition.json: profile %s runs on the control plane (buildytech/control-plane), not on one server", e.Profile)
	default:
		return e, fmt.Errorf("edition.json: unknown profile %q", e.Profile)
	}
	switch e.License {
	case "", "regular", "extended":
	default:
		return e, fmt.Errorf("edition.json: unknown license tier %q (regular or extended)", e.License)
	}
	switch e.Security {
	case "", "basic", "hardware", "max":
	default:
		return e, fmt.Errorf("edition.json: unknown security level %q (basic, hardware or max)", e.Security)
	}
	if len(e.Runtimes) == 0 {
		return e, errors.New("edition.json: no runtime")
	}
	pi := false
	for _, r := range e.Runtimes {
		switch r {
		case "pi":
			pi = true
		case "cursor-sdk":
		default:
			return e, fmt.Errorf("edition.json: unknown runtime %q", r)
		}
	}
	if e.Contour == "ru" {
		if len(e.Runtimes) != 1 || !pi {
			return e, errors.New("edition.json: the ru contour runs Pi only")
		}
		if e.DataRegion != "ru" {
			return e, errors.New("edition.json: the ru contour keeps data in ru")
		}
	}
	if pi && len(e.Providers) == 0 {
		return e, errors.New("edition.json: Pi needs at least one provider")
	}
	gigachats := 0
	for _, p := range e.Providers {
		if e.Contour == "ru" && p.Jurisdiction != "ru" {
			return e, fmt.Errorf("edition.json: provider %s (%s) is not allowed in the ru contour", p.ID, p.Jurisdiction)
		}
		if !editionKeyEnv.MatchString(p.KeyEnv) {
			return e, fmt.Errorf("edition.json: provider %s: keyEnv %q is not VIBECHAT_<NAME>_KEY", p.ID, p.KeyEnv)
		}
		if !strings.HasPrefix(p.BaseURL, "https://") {
			return e, fmt.Errorf("edition.json: provider %s: baseUrl must be https", p.ID)
		}
		if len(p.Models) == 0 {
			return e, fmt.Errorf("edition.json: provider %s has no model", p.ID)
		}
		if p.GigaChat != nil {
			if gigachats++; gigachats > 1 {
				return e, errors.New("edition.json: one GigaChat provider at most")
			}
			if p.KeyEnv != contour.EnvGigaChatKey {
				return e, fmt.Errorf("edition.json: provider %s: the GigaChat authorization key is %s", p.ID, contour.EnvGigaChatKey)
			}
			if p.Jurisdiction != "ru" {
				return e, fmt.Errorf("edition.json: provider %s: GigaChat is of the ru jurisdiction", p.ID)
			}
		}
	}
	return e, nil
}

// contourOf is the contour.json of an edition (checked again by the contour package itself).
func contourOf(e edition, pi piPaths) ([]byte, error) {
	type model struct {
		ID            string `json:"id"`
		Label         string `json:"label"`
		Upstream      string `json:"upstream,omitempty"`
		ContextWindow int    `json:"contextWindow,omitempty"`
		MaxTokens     int    `json:"maxTokens,omitempty"`
	}
	type block struct {
		ID      string            `json:"id"`
		Label   string            `json:"label,omitempty"`
		BaseURL string            `json:"baseUrl"`
		KeyEnv  string            `json:"keyEnv"`
		Headers map[string]string `json:"headers,omitempty"`
		Quirks  json.RawMessage   `json:"quirks,omitempty"`
		Body    json.RawMessage   `json:"body,omitempty"`
		// Jurisdiction: the Providers editor and the server's ru check read it from the contour.
		Jurisdiction string  `json:"jurisdiction,omitempty"`
		Models       []model `json:"models"`
	}
	type giga struct {
		Scope   string  `json:"scope"`
		BaseURL string  `json:"baseUrl,omitempty"`
		Models  []model `json:"models"`
	}
	// All the runtimes the edition allows (the owner enables them in Settings > Agents) and the first as the default.
	out := map[string]any{"contour": e.Contour, "runtime": e.Runtimes[0], "runtimes": e.Runtimes}
	if pi.node != "" || pi.dir != "" {
		out["pi"] = map[string]string{"node": pi.node, "dir": pi.dir}
	}
	if len(e.Providers) > 0 && slices.Contains(e.Runtimes, "pi") {
		var bs []block
		for i, p := range e.Providers {
			var ms []model
			for _, m := range p.Models {
				ms = append(ms, model{m.ID, m.Label, m.Upstream, m.ContextWindow, m.MaxTokens})
			}
			if p.GigaChat != nil {
				g := giga{Scope: p.GigaChat.Scope, Models: ms}
				if strings.TrimRight(p.BaseURL, "/") != providergw.GigaChatBaseURL {
					g.BaseURL = p.BaseURL
				}
				out["gigachat"] = g
				if i == 0 {
					out["provider"] = "gigachat"
				}
				continue
			}
			bs = append(bs, block{ID: p.ID, Label: p.Label, BaseURL: p.BaseURL, KeyEnv: p.KeyEnv, Headers: p.Headers, Quirks: p.Quirks, Body: p.Body, Jurisdiction: p.Jurisdiction, Models: ms})
		}
		if _, ok := out["provider"]; !ok {
			out["provider"] = "openai"
		}
		if len(bs) > 0 {
			out["openai"] = bs
		}
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	if _, err := contour.Parse(raw, "edition"); err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// editionCmd: `vibechat-server edition check <file>` | `vibechat-server edition apply [flags] <file>`.
//
// apply is safe to run again on a server in use (the desktop app's Edition step and its Apply edition do): it only
// writes contour.json (the previous one kept as contour.json.prev), a copy of the edition (<data>/edition.json, no
// secret), the keys read with --keys-stdin and, for Pi, the pinned Node and Pi (ensure-pi). Projects, sites, the
// database, the host token and the agent settings are not touched. Restart the server afterwards.
func editionCmd(p paths, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: vibechat-server edition check <edition.json> | edition apply [--keys-stdin] [--pi-from <dir>] [--no-pi] <edition.json>")
		return 2
	}
	if len(args) < 2 || (args[0] != "check" && args[0] != "apply") {
		return usage()
	}
	fs := flag.NewFlagSet("edition "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	keysStdin := fs.Bool("keys-stdin", false, "read NAME=value lines (VIBECHAT_*_KEY, CURSOR_API_KEY) from stdin and store them")
	piFrom := fs.String("pi-from", "", "folder with the pinned Node and Pi tarballs (ensure-pi --from)")
	noPi := fs.Bool("no-pi", false, "do not install Node and Pi")
	piDir := fs.String("pi-root", piRoot, "folder ensure-pi installs into")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 1 {
		return usage()
	}
	file := fs.Arg(0)
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "edition:", err)
		return 1
	}
	e, err := parseEdition(raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	usesPi := slices.Contains(e.Runtimes, "pi")
	var pp piPaths
	if usesPi {
		pp.node, pp.dir = piDirs(*piDir)
		if *noPi && !piInstalled(pp) {
			pp = piPaths{} // --no-pi and no Pi in the folder: the environment's (VIBECHAT_PI_DIR)
		}
	}
	c, err := contourOf(e, pp)
	if err != nil {
		fmt.Fprintln(stderr, "edition: contour:", err)
		return 1
	}
	if args[0] == "check" {
		fmt.Fprintf(stdout, "edition %s (%s, contour %s): ok\n", e.Edition, e.Profile, e.Contour)
		return 0
	}
	var keys map[string]string
	if *keysStdin {
		if keys, err = readKeys(stdin); err != nil {
			fmt.Fprintln(stderr, "edition: keys:", err)
			return 1
		}
	}
	if usesPi && !*noPi {
		msg, err := installPi(*piDir, *piFrom)
		if err != nil {
			fmt.Fprintln(stderr, "edition: ensure-pi:", err)
			return 1
		}
		fmt.Fprintln(stdout, msg)
	}
	dst := p.contourFile()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		fmt.Fprintln(stderr, "edition:", err)
		return 1
	}
	if old, err := os.ReadFile(dst); err == nil && !bytes.Equal(old, c) {
		if err := privfile.Write(dst+".prev", old); err == nil {
			_ = ownLikeData(p.data, dst+".prev")
		}
	}
	for _, w := range []struct {
		path string
		raw  []byte
	}{{dst, c}, {filepath.Join(p.data, "edition.json"), append(bytes.TrimSpace(raw), '\n')}} {
		if err := privfile.Write(w.path, w.raw); err != nil {
			fmt.Fprintln(stderr, "edition:", err)
			return 1
		}
		if err := ownLikeData(p.data, w.path); err != nil {
			fmt.Fprintln(stderr, "edition:", err)
			return 1
		}
	}
	fmt.Fprintf(stdout, "edition %s (%s): wrote %s\n", e.Edition, e.Profile, dst)
	if err := storeKeys(p, keys, stdout); err != nil {
		fmt.Fprintln(stderr, "edition: keys:", err)
		return 1
	}
	creds, _ := credentials.Load(credentials.Dirs(p.data)...)
	var missing []string
	for _, name := range editionKeyNames(e) {
		if name == secretsCursorEnv {
			if k, _ := p.keys().Key(); k == "" {
				missing = append(missing, name)
			}
			continue
		}
		if !creds.Has(name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(stdout, "edition: keys not set yet: %s (Settings > Agents, or edition apply --keys-stdin)\n", strings.Join(missing, ", "))
	} else {
		fmt.Fprintln(stdout, "edition: every key of the edition is set")
	}
	fmt.Fprintln(stdout, "edition: restart the server (systemctl restart vibechat-server); open the provider hosts of `vibechat-server egress-domains` in the egress allowlist")
	return 0
}

// secretsCursorEnv is the Cursor key's name in an edition (cursorSdk.keyEnv) and on --keys-stdin.
const secretsCursorEnv = "CURSOR_API_KEY"

// editionKeyNames are the key names the edition needs: one per provider, and the Cursor key with cursor-sdk.
func editionKeyNames(e edition) []string {
	var out []string
	for _, p := range e.Providers {
		if !slices.Contains(out, p.KeyEnv) && slices.Contains(e.Runtimes, "pi") {
			out = append(out, p.KeyEnv)
		}
	}
	if slices.Contains(e.Runtimes, "cursor-sdk") {
		out = append(out, secretsCursorEnv)
	}
	return out
}

// readKeys reads NAME=value lines; only VIBECHAT_*_KEY and CURSOR_API_KEY names, at most 64 KiB.
func readKeys(r io.Reader) (map[string]string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, 64<<10+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 64<<10 {
		return nil, errors.New("more than 64 KiB on stdin")
	}
	out := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d is not NAME=value", i+1)
		}
		if name != secretsCursorEnv && !credentials.NameRe.MatchString(name) {
			return nil, fmt.Errorf("line %d: %q is not VIBECHAT_<NAME>_KEY or %s", i+1, name, secretsCursorEnv)
		}
		if v = strings.TrimSpace(v); v != "" {
			out[name] = v
		}
	}
	return out, nil
}

// storeKeys writes provider keys to the data folder's credentials (0600, the service user's) and the Cursor key to its
// secrets file; it prints names only.
func storeKeys(p paths, keys map[string]string, stdout io.Writer) error {
	names := make([]string, 0, len(keys))
	for n := range keys {
		names = append(names, n)
	}
	slices.Sort(names)
	dir := credentials.DataDir(p.data)
	for _, n := range names {
		if n == secretsCursorEnv {
			if err := secrets.CheckFormat(keys[n]); err != nil {
				return fmt.Errorf("%s: %v", n, err)
			}
			if err := p.keys().Store(keys[n]); err != nil {
				return err
			}
			if err := ownLikeData(p.data, p.cursorKey()); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "edition: stored %s (%s)\n", n, p.cursorKey())
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := credentials.Write(dir, n, keys[n], -1, -1); err != nil {
			return err
		}
		if err := ownLikeData(p.data, filepath.Join(dir, n)); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "edition: stored %s (%s)\n", n, filepath.Join(dir, n))
	}
	return nil
}

func keyEnvs(e edition) string {
	var ks []string
	for _, p := range e.Providers {
		ks = append(ks, p.KeyEnv)
	}
	if len(ks) == 0 {
		return "none"
	}
	return strings.Join(ks, ", ")
}

// piInstalled: ensure-pi already put Node and Pi there (a re-apply with --no-pi keeps using them).
func piInstalled(pp piPaths) bool {
	if st, err := os.Stat(pp.node); err != nil || st.IsDir() {
		return false
	}
	st, err := os.Stat(pp.dir)
	return err == nil && st.IsDir()
}

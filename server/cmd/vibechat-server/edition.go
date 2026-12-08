package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
	"github.com/buildytech/vibechat-desktop/server/internal/contour"
)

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
	}
	return e, nil
}

// contourOf is the contour.json of an edition (checked again by the contour package itself).
func contourOf(e edition) ([]byte, error) {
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
		Models  []model           `json:"models"`
	}
	// All the runtimes the edition allows (the owner enables them in Settings > Agents) and the first as the default.
	out := map[string]any{"contour": e.Contour, "runtime": e.Runtimes[0], "runtimes": e.Runtimes}
	if len(e.Providers) > 0 {
		var bs []block
		for _, p := range e.Providers {
			b := block{ID: p.ID, Label: p.Label, BaseURL: p.BaseURL, KeyEnv: p.KeyEnv, Headers: p.Headers, Quirks: p.Quirks, Body: p.Body}
			for _, m := range p.Models {
				b.Models = append(b.Models, model{m.ID, m.Label, m.Upstream, m.ContextWindow, m.MaxTokens})
			}
			bs = append(bs, b)
		}
		out["provider"] = "openai"
		out["openai"] = bs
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

// editionCmd: `vibechat-server edition check <file>` | `vibechat-server edition apply <file>`.
func editionCmd(p paths, args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || (args[0] != "check" && args[0] != "apply") {
		fmt.Fprintln(stderr, "usage: vibechat-server edition check|apply <edition.json>")
		return 2
	}
	raw, err := os.ReadFile(args[1])
	if err != nil {
		fmt.Fprintln(stderr, "edition:", err)
		return 1
	}
	e, err := parseEdition(raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	c, err := contourOf(e)
	if err != nil {
		fmt.Fprintln(stderr, "edition: contour:", err)
		return 1
	}
	if args[0] == "check" {
		fmt.Fprintf(stdout, "edition %s (%s, contour %s): ok\n", e.Edition, e.Profile, e.Contour)
		return 0
	}
	dst := p.contourFile()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		fmt.Fprintln(stderr, "edition:", err)
		return 1
	}
	if err := privfile.Write(dst, c); err != nil {
		fmt.Fprintln(stderr, "edition:", err)
		return 1
	}
	fmt.Fprintf(stdout, "edition %s (%s): wrote %s; put the provider keys (%s) in /etc/vibechat/credentials (one 0600 file per name, or `vibechat-server credentials import <envfile>`) and restart\n", e.Edition, e.Profile, dst, keyEnvs(e))
	for _, r := range e.Runtimes {
		if r == "cursor-sdk" {
			fmt.Fprintln(stdout, "Set the Cursor key with vibechat-server set-key (or Studio Settings, Models and keys). The agent process receives it as CURSOR_API_KEY.")
			break
		}
	}
	return 0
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

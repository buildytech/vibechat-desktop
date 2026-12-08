package managed

import "github.com/buildytech/mcp/contract"

// Scopes are the managed starters' token scopes, from the shared MCP contract (github.com/buildytech/mcp): a :write
// scope implies the matching :read. The host checks a Studio request against them before it runs the site's command.
var Scopes = contract.Must().ScopeNames()

// Preset is a named set of scopes the Studio offers when it mints a token; Default marks the one it preselects.
type Preset struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Scopes      []string `json:"scopes"`
	Default     bool     `json:"default,omitempty"`
	Tools       []string `json:"tools"`
}

// Presets are the contract's presets (recommended, read, editor) with the tools each one grants.
func Presets() []Preset {
	c := contract.Must()
	out := make([]Preset, 0, len(c.Presets))
	for _, p := range c.Presets {
		tools := []string{}
		for _, t := range c.ToolsFor(p.Scopes) {
			tools = append(tools, t.Name)
		}
		out = append(out, Preset{ID: p.ID, Title: p.Title, Description: p.Description, Scopes: p.Scopes, Default: p.Default, Tools: tools})
	}
	return out
}

const (
	// DefaultTokenDays and MaxTokenDays bound a token's expiry (as the starter does).
	DefaultTokenDays = 90
	MaxTokenDays     = 365
)

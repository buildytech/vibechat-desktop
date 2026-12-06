package managed

// Scopes are the starter add-on's token scopes (fastygo/laravel-starter internal/managed/tokens.go): a :write scope
// implies the matching :read. The host checks a Studio request against them before it runs the site's command.
var Scopes = []string{
	"entries:read", "entries:write",
	"terms:read", "terms:write",
	"comments:read", "comments:write",
	"menus:read", "menus:write",
	"settings:read", "settings:write",
	"media:write",
	"graph:read",
	"revisions:read",
	"tokens:write",
}

const (
	// DefaultTokenDays and MaxTokenDays bound a token's expiry (as the starter does).
	DefaultTokenDays = 90
	MaxTokenDays     = 365
)

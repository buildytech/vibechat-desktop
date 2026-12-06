package netpolicy

import (
	"strings"
)

// InstallScript is the work-folder path of the host's install helper (installreq.go): the agent runs
// `sh .vibechat/install.sh <tool> <args>` and the host, which has network, does the install outside the sandbox.
const InstallScript = ".vibechat/install.sh"

// NoteFacts is what the network note needs to know about the run besides the policy.
type NoteFacts struct {
	// PerHostFilter: the runtime can enforce Allowlist (the Cursor SDK sandbox, or Pi's host-side egress proxy);
	// without it the shell is closed in Allowlist mode.
	PerHostFilter bool
	// UI8Kit: the project has ui8kit.config.json; NPM: it has package.json.
	UI8Kit, NPM bool
}

// Note is the "Network & tools" part of the agent's host note for every template: the shell's network now and how to
// install dependencies. It is the one place of this text; the project's .buildy/host-notes.md can take it over
// by replacing this function's output, the facts stay the host's.
func Note(p Policy, f NoteFacts) string {
	var b strings.Builder
	b.WriteString("[VibeChat host note] Network: ")
	mode := p.Mode
	if mode == Allowlist && !f.PerHostFilter {
		mode = Closed
	}
	switch mode {
	case Open:
		b.WriteString("your shell's network is open. ")
	case Allowlist:
		b.WriteString("your shell reaches only these hosts (through the sandbox proxy; anything else fails): " + strings.Join(p.Hosts, ", ") + ". ")
	default:
		b.WriteString("your shell has no network: npm, bun install, curl, git clone, pip and font CDNs all fail. " +
			"Do not retry them, do not ask for network or approvals, and do not hand-write a replacement for a package or registry item. ")
		if p.Mode == Allowlist {
			b.WriteString("(The project allows some hosts, but this agent runtime cannot filter by host, so its shell stays closed.) ")
		}
	}
	var tools []string
	if f.UI8Kit {
		if p.Tools.UI8Kit {
			tools = append(tools, "`sh "+InstallScript+" ui8kit add <item> [<item>...]` installs UI8Kit items from the project's registry "+
				"(ui8kit.config.json, registry.buildy.tw), for example `ui8kit add input textarea label`; use it for every kit component instead of writing one by hand")
		} else {
			tools = append(tools, "ui8kit add is turned off in the project's settings")
		}
	}
	if f.NPM {
		if p.Tools.BunAdd {
			allowed := "none yet (ask the user to add the package in the project's Network & tools settings)"
			if len(p.Packages) > 0 {
				allowed = strings.Join(p.Packages, ", ")
			}
			tools = append(tools, "`sh "+InstallScript+" bun add <package>[@<version>] ...` adds npm packages from the project's allowlist: "+allowed)
		} else {
			tools = append(tools, "bun add is turned off in the project's settings")
		}
		if p.Tools.Fonts {
			fonts := "any @fontsource family"
			if !p.AllowsFont("*") {
				fonts = strings.Join(p.Fonts, ", ")
				if fonts == "" {
					fonts = "none"
				}
			}
			tools = append(tools, "`sh "+InstallScript+" font <family> [--variable]` adds a font from @fontsource ("+fonts+"), for example "+
				"`font ibm-plex-sans`; then import its CSS (`import \"@fontsource/ibm-plex-sans/400.css\"`) and use the family in CSS")
		} else {
			tools = append(tools, "font installs are turned off in the project's settings")
		}
	}
	if len(tools) > 0 {
		b.WriteString("Install dependencies through the host, which has network, runs the tool outside your sandbox and writes the result into " +
			"this work folder (package.json, bun.lock, node_modules, the kit files): " + strings.Join(tools, "; ") + ". " +
			"Each call waits for the host and prints the tool's output; a real \"not found\" means the name does not exist.")
	}
	b.WriteString("\n\n")
	return b.String()
}

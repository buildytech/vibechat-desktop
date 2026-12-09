package main

import (
	"embed"
	"encoding/json"
	"strings"
)

// settingsRoute is the Settings screen of the server's Studio (studio apps/studio/src/settings, ADR 0007: it opens
// the first section; the connection is the Server section).
const settingsRoute = "/settings"

// settingsAccelerator opens Settings the way desktop apps do.
const settingsAccelerator = "CmdOrCtrl+,"

// The app's own menu texts live in locales/<lang>.json, looked up by key. A locale file is a flat map of keys; a
// new language is a new file plus its prefix in menuLocales.
//
//go:embed locales/*.json
var localeFS embed.FS

// menuLocales are the languages with a locale file besides the default en.
var menuLocales = []string{"ru"}

func localeText(lang, key string) string {
	for _, l := range []string{lang, "en"} {
		raw, err := localeFS.ReadFile("locales/" + l + ".json")
		if err != nil {
			continue
		}
		var m map[string]string
		if json.Unmarshal(raw, &m) == nil && m[key] != "" {
			return m[key]
		}
	}
	return key
}

// systemLocale is the language of the first set locale variable (LC_ALL, LC_MESSAGES, LANG, LANGUAGE) when the app
// has a locale file for it, else en.
func systemLocale(getenv func(string) string) string {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG", "LANGUAGE"} {
		if v := strings.ToLower(getenv(name)); v != "" {
			for _, l := range menuLocales {
				if strings.HasPrefix(v, l) {
					return l
				}
			}
			break
		}
	}
	return "en"
}

// settingsLabel is the menu item in the system language (locales/<lang>.json "menu.settings"), else "Settings…".
func settingsLabel(getenv func(string) string) string {
	return localeText(systemLocale(getenv), "menu.settings")
}

// menuLabels are the app's own menu items in the system language.
type menuLabels struct {
	Settings, AddServer, SwitchServer string
}

func labels(getenv func(string) string) menuLabels {
	lang := systemLocale(getenv)
	return menuLabels{Settings: localeText(lang, "menu.settings"), AddServer: localeText(lang, "menu.addServer"), SwitchServer: localeText(lang, "menu.switchServer")}
}

package bridge

import (
	"embed"
	"encoding/json"
)

// Diagnostic texts of the bridge live in locales/<lang>.json, looked up by key. The log language is Russian, as it
// was before the texts moved out of the code; en.json holds the same keys for a future switch.
//
//go:embed locales/*.json
var localeFS embed.FS

// messageLocale is the locale the bridge's diagnostics are written in.
const messageLocale = "ru"

var messages = loadMessages(messageLocale)

func loadMessages(lang string) map[string]string {
	m := map[string]string{}
	if raw, err := localeFS.ReadFile("locales/" + lang + ".json"); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// message is the text of key in the diagnostics locale, or the key itself when it is missing.
func message(key string) string {
	if s, ok := messages[key]; ok {
		return s
	}
	return key
}

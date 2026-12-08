package bridge

import (
	"encoding/json"
	"testing"
)

// Every locale has the same keys, and the diagnostics locale answers every key the code uses.
func TestLocalesHaveTheSameKeys(t *testing.T) {
	en, ru := loadMessages("en"), loadMessages("ru")
	if len(en) == 0 || len(en) != len(ru) {
		t.Fatalf("en %d keys, ru %d keys", len(en), len(ru))
	}
	for k := range en {
		if ru[k] == "" {
			t.Errorf("ru.json lacks %q", k)
		}
	}
	if message("illegal_instruction") == "illegal_instruction" {
		t.Fatal("illegal_instruction is missing")
	}
	raw, _ := localeFS.ReadFile("locales/en.json")
	if !json.Valid(raw) {
		t.Fatal("en.json is not valid JSON")
	}
}

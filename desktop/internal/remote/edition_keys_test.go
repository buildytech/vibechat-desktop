package remote

import (
	"strings"
	"testing"
)

const keysEdition = `{"schemaVersion":1,"edition":"ru-garage","profile":"private-server","contour":"ru","dataRegion":"ru","runtimes":["pi"],
"providers":[{"id":"gigachat","keyEnv":"VIBECHAT_GIGACHAT_AUTH_KEY","gigachat":{"scope":"GIGACHAT_API_PERS"}},{"id":"cloudru","keyEnv":"VIBECHAT_CLOUDRU_KEY"}],"templates":["svelte"]}`

// Keys may be left out (skipped); a value must belong to the edition.
func TestCheckEditionKeysAllowsASubset(t *testing.T) {
	if err := checkEditionKeys(keysEdition, nil); err != nil {
		t.Fatalf("no keys: %v", err)
	}
	if err := checkEditionKeys(keysEdition, map[string]string{"VIBECHAT_NOPE_KEY": "x"}); err == nil || !strings.Contains(err.Error(), "not a key") {
		t.Fatalf("foreign key: %v", err)
	}
}

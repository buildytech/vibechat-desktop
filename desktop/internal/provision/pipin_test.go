package provision

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The Edition step downloads on the host exactly the Node and Pi the server checks (pi.lock.json).
func TestPiPinsMatchTheServer(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "server", "internal", "codingagent", "pi", "pi.lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var l struct {
		Tarball     string `json:"tarball"`
		NodeRuntime struct {
			URL string `json:"url"`
		} `json:"nodeRuntime"`
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	if l.Tarball != PiURL || l.NodeRuntime.URL != NodeURL {
		t.Fatalf("pi.lock.json %s / %s, provision %s / %s", l.Tarball, l.NodeRuntime.URL, PiURL, NodeURL)
	}
}

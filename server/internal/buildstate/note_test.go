package buildstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoteAppendsOneLineToBuildLog(t *testing.T) {
	dir := t.TempDir()
	Note(dir, "preview data reset:\n the data was wiped ")
	Note(dir, "")
	Note(dir, strings.Repeat("x", 1000))
	raw, err := os.ReadFile(filepath.Join(dir, Dir, LogFile))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "=== preview data reset: the data was wiped (20") || !strings.HasSuffix(lines[0], "Z) ===") {
		t.Fatalf("lines: %q", lines)
	}
	if len(lines[1]) > 340 {
		t.Fatalf("a note is cut: %d bytes", len(lines[1]))
	}
}

// A note goes through os.Root: a .vibechat that is a link out of the project is replaced, never followed.
func TestNoteNeverFollowsALinkedFolder(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, Dir)); err != nil {
		t.Skip("no symlinks here:", err)
	}
	Note(dir, "x")
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote outside the project: %v", entries)
	}
}

package host

import (
	"strings"
	"testing"
)

func TestRustImportNeedsDiskRoom(t *testing.T) {
	old := freeMiB
	t.Cleanup(func() { freeMiB = old })
	freeMiB = func(string) (int64, bool) { return 1024, true }
	err := rustRoom(t.TempDir())
	if err == nil || ImportErrorStatus(err) != 507 || !strings.Contains(err.Error(), "Not enough disk for a Rust project") || !strings.Contains(err.Error(), "1.0 GiB free") {
		t.Fatalf("1 GiB free: %v", err)
	}
	freeMiB = func(string) (int64, bool) { return 6 * 1024, true }
	if err := rustRoom(t.TempDir()); err != nil {
		t.Fatalf("6 GiB free: %v", err)
	}
	freeMiB = func(string) (int64, bool) { return 0, false }
	if err := rustRoom(t.TempDir()); err != nil {
		t.Fatalf("unknown: %v", err)
	}
}

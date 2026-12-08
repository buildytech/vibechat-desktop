package isolate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCargoJobsFollowsMemory(t *testing.T) {
	for _, c := range []struct{ mib, want int }{{0, 2}, {1480, 1}, {2048, 1}, {3071, 1}, {3072, 2}, {16384, 2}} {
		if got := cargoJobsFor(c.mib); got != c.want {
			t.Fatalf("%d MiB: %d jobs, want %d", c.mib, got, c.want)
		}
	}
	p := filepath.Join(t.TempDir(), "meminfo")
	_ = os.WriteFile(p, []byte("MemTotal:        1515520 kB\nMemFree: 1 kB\n"), 0o600)
	if got := memTotalMiB(p); got != 1480 {
		t.Fatalf("MemTotal: %d", got)
	}
	t.Setenv("CARGO_BUILD_JOBS", "3")
	if CargoJobs() != 3 {
		t.Fatal("CARGO_BUILD_JOBS of the server is not kept")
	}
	t.Setenv("CARGO_BUILD_JOBS", "x")
	if j := CargoJobs(); j < 1 || j > 2 {
		t.Fatalf("default: %d", j)
	}
}

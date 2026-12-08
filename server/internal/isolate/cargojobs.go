package isolate

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// CargoJobs is the CARGO_BUILD_JOBS of the server's Cargo runs (import verify, preview, publish, the agent's cargo):
// CARGO_BUILD_JOBS of the server's own environment when it is a positive number, else 1 below 3 GiB of memory and 2
// above (never more). A cold build of a Laravel Rust site peaks at 2.0-2.6 GiB with -j2 or more, and cargo's default
// is one job per CPU, which kills small servers (OOM) before the build ends.
func CargoJobs() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("CARGO_BUILD_JOBS"))); err == nil && v > 0 {
		return v
	}
	return cargoJobsFor(memTotalMiB("/proc/meminfo"))
}

func cargoJobsFor(mib int) int {
	if mib > 0 && mib < 3*1024 {
		return 1
	}
	return 2
}

// memTotalMiB reads MemTotal (in a container, lxcfs shows the container's limit there); 0 when unknown.
func memTotalMiB(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if rest, ok := strings.CutPrefix(s.Text(), "MemTotal:"); ok {
			kb, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(rest), " kB"))
			if err != nil {
				return 0
			}
			return kb / 1024
		}
	}
	return 0
}

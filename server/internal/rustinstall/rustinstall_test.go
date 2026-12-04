package rustinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/buildytech/vibechat-desktop/internal/rustpin"
)

// A fake rustup-init: makes the toolchain folder rustup would (cargo, rustc, rustfmt, cargo-clippy) and checks it
// got the pinned flags.
const fakeInit = `#!/bin/sh
set -e
case " $* " in *" --profile minimal "*) ;; *) echo "no minimal profile: $*" >&2; exit 3;; esac
case " $* " in *" --component rustfmt --component clippy "*) ;; *) echo "components: $*" >&2; exit 3;; esac
case " $* " in *" --no-modify-path "*) ;; *) echo "modifies PATH" >&2; exit 3;; esac
bin="$RUSTUP_HOME/toolchains/9.9.9-test-triple/bin"
mkdir -p "$bin" "$CARGO_HOME/bin"
printf '#!/bin/sh\necho "rustc 9.9.9 (abc 2026-11-25)"\n' > "$bin/rustc"
for t in cargo rustfmt cargo-clippy; do printf '#!/bin/sh\nexit 0\n' > "$bin/$t"; done
chmod +x "$bin"/*
`

func fakeRelease(t *testing.T, body string) (Release, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	sum := sha256.Sum256([]byte(body))
	return Release{Toolchain: "9.9.9", Triple: "test-triple", Init: srv.URL + "/rustup-init", SHA256: hex.EncodeToString(sum[:]),
		Size: int64(len(body)), Profile: "minimal", Components: []string{"rustfmt", "clippy"}}, &hits
}

func TestEnsureInstallsOnceAndSwapsIn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	rel, hits := fakeRelease(t, fakeInit)
	root := filepath.Join(t.TempDir(), "cache", "toolchain")
	msg, err := Ensure(context.Background(), root, rel, nil, nil)
	if err != nil || !strings.Contains(msg, "Installed Rust 9.9.9") {
		t.Fatalf("ensure: %q %v", msg, err)
	}
	if v := Installed(root, rel); v != "9.9.9" {
		t.Fatalf("installed %q", v)
	}
	if st, _ := os.Stat(root); st.Mode().Perm() != 0o755 {
		t.Fatalf("root mode %v", st.Mode().Perm())
	}
	msg, err = Ensure(context.Background(), root, rel, nil, nil)
	if err != nil || !strings.Contains(msg, "is installed") || hits.Load() != 1 {
		t.Fatalf("second ensure: %q %v, %d downloads", msg, err, hits.Load())
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(root), ".rust-new-*"))
	if len(left) != 0 {
		t.Fatalf("staging left: %v", left)
	}
}

func TestEnsureRefusesATamperedDownload(t *testing.T) {
	rel, _ := fakeRelease(t, fakeInit)
	rel.SHA256 = strings.Repeat("0", 64)
	root := filepath.Join(t.TempDir(), "toolchain")
	if _, err := Ensure(context.Background(), root, rel, nil, nil); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("want a sha256 error, got %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("a root appeared after a failed download")
	}
}

func TestPinnedAndCC(t *testing.T) {
	if rel, ok := Pinned(); ok {
		if rel.Toolchain != rustpin.Toolchain || rel.Profile != "minimal" || len(rel.SHA256) != 64 || rel.Size <= 0 ||
			!strings.HasPrefix(rel.Init, "https://static.rust-lang.org/rustup/archive/"+rustpin.Rustup+"/") {
			t.Fatalf("pinned %+v", rel)
		}
	}
	_, err := CC(func(string) (string, error) { return "", errors.New("missing") })
	if err == nil || !strings.Contains(err.Error(), "ensure-rust") {
		t.Fatalf("cc error should say how to fix it: %v", err)
	}
	if p, err := CC(func(string) (string, error) { return "/usr/bin/cc", nil }); err != nil || p != "/usr/bin/cc" {
		t.Fatal(p, err)
	}
	for _, d := range []string{"static.rust-lang.org", "crates.io", "index.crates.io", "static.crates.io"} {
		found := false
		for _, x := range rustpin.Domains {
			found = found || x == d
		}
		if !found {
			t.Errorf("rustpin.Domains lacks %s", d)
		}
	}
}

func TestServerPathPutsTheToolchainFirst(t *testing.T) {
	rel, ok := Pinned()
	if !ok {
		t.Skip("no pin for this platform")
	}
	got := strings.Split(ServerPath("/c", "/usr/bin:/bin"), ":")
	if len(got) != 4 || got[0] != Bin(rustpin.Dir, rel) || got[1] != Bin("/c/toolchain", rel) || got[2] != "/usr/bin" {
		t.Fatalf("path %v", got)
	}
	if again := ServerPath("/c", strings.Join(got, ":")); again != strings.Join(got, ":") {
		t.Fatalf("not idempotent: %s", again)
	}
}

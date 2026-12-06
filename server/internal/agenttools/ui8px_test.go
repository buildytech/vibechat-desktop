package agenttools

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEmbeddedUI8PXMatchesItsPin(t *testing.T) {
	// The starters' scripts/ui8px.sh build the same release: tag v0.5.0 at this commit.
	if UI8PXVersion != "0.5.0" || UI8PXCommit != "7e5eb9a65a9eacbbaab34778bc19dfd091e373c3" {
		t.Fatal("ui8px pin changed: update the starters' scripts/ui8px.sh and rebuild the archive with server/cmd/fetch-ui8px")
	}
	cache := t.TempDir()
	entry, err := EnsureUI8PX(context.Background(), cache)
	if err != nil {
		t.Fatal(err)
	}
	if entry != UI8PXEntry(cache) || !UI8PXReady(cache) {
		t.Fatalf("entry %q ready %v", entry, UI8PXReady(cache))
	}
	got, err := TreeDigest(UI8PXDir(cache))
	if err != nil || got != UI8PXTreeSHA256 {
		t.Fatalf("tree digest %s (%v), pinned %s", got, err, UI8PXTreeSHA256)
	}
	// Present: nothing is unpacked again.
	if err := os.Remove(filepath.Join(UI8PXDir(cache), "LICENSE")); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureUI8PX(context.Background(), cache); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(UI8PXDir(cache), "LICENSE")); err == nil {
		t.Fatal("a ready install was unpacked again")
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "*.part")); len(left) != 0 {
		t.Fatalf("leftovers: %v", left)
	}
}

func tgzOf(t *testing.T, files map[string]string, extra ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for n, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	for _, h := range extra {
		h := h
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

func TestExtractUI8PXRefusesATamperedOrUnsafeArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ui8px")
	good := map[string]string{"dist/index.js": "console.log(1)\n", "package.json": "{}\n"}
	src := t.TempDir()
	for n, b := range good {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(src, n)), 0o755)
		_ = os.WriteFile(filepath.Join(src, n), []byte(b), 0o644)
	}
	want, err := TreeDigest(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := extractUI8PX(tgzOf(t, good), dir, want); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, ui8pxMarker)); !strings.Contains(string(raw), want) {
		t.Fatalf("marker: %s", raw)
	}
	bad := filepath.Join(t.TempDir(), "ui8px")
	tampered := map[string]string{"dist/index.js": "require('child_process')\n", "package.json": "{}\n"}
	if err := extractUI8PX(tgzOf(t, tampered), bad, want); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("a changed file must fail the digest: %v", err)
	}
	if _, err := os.Stat(bad); err == nil {
		t.Fatal("a failed extraction left a folder behind")
	}
	for _, h := range []tar.Header{
		{Name: "../escape", Mode: 0o644, Size: 0, Typeflag: tar.TypeReg},
		{Name: "dist/link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink},
		{Name: "/abs", Mode: 0o644, Typeflag: tar.TypeReg},
	} {
		if err := extractUI8PX(tgzOf(t, good, h), bad, want); err == nil {
			t.Fatalf("%+v must be refused", h)
		}
	}
}

func TestUI8PXEnvAndAgentToolchain(t *testing.T) {
	cache := t.TempDir()
	env := UI8PXEnv(cache)
	if len(env) != 1 || env[0] != "UI8PX=node "+UI8PXEntry(cache) {
		t.Fatalf("env: %v", env)
	}
	if UI8PXEnv("") != nil || UI8PXEnv(filepath.Join(cache, "with space")) != nil {
		t.Fatal("UI8PX is word-split by the starters' script: an empty cache or a path with a space gets none")
	}
	tc := Agent("", nil, false, "", cache)
	if tc.UI8PX != UI8PXEntry(cache) {
		t.Fatalf("toolchain ui8px: %q", tc.UI8PX)
	}
	if !strings.Contains(strings.Join(tc.Env, "\n"), "UI8PX=node "+UI8PXEntry(cache)) {
		t.Fatalf("env: %v", tc.Env)
	}
	if !strings.Contains(strings.Join(tc.Read, "\n"), UI8PXDir(cache)) {
		t.Fatalf("the CLI is not read-only visible: %v", tc.Read)
	}
	for _, w := range tc.Write {
		if strings.HasPrefix(w, UI8PXDir(cache)) {
			t.Fatalf("the CLI must stay read-only: %v", tc.Write)
		}
	}
	if none := Agent("", nil, false, "", ""); none.UI8PX != "" {
		t.Fatalf("no cache: %+v", none)
	}
}

func TestNoteMentionsUI8PX(t *testing.T) {
	tc := Toolchain{UI8PX: "/x/ui8px-0.5.0/dist/index.js"}
	n := tc.NoteWith(false, false, false, true, true, true, true, "")
	for _, want := range []string{"ui8px 0.5.0 as $UI8PX", "scripts/ui8px.sh", "no clone or npm"} {
		if !strings.Contains(n, want) {
			t.Errorf("note lacks %q:\n%s", want, n)
		}
	}
	if strings.Contains(n, "/x/") {
		t.Errorf("the note carries a host path: %s", n)
	}
	if n := tc.NoteWith(false, false, false, true, true, true, false, ""); !strings.Contains(n, "no node") {
		t.Errorf("no node: %s", n)
	}
	if n := (Toolchain{}).NoteWith(false, false, false, true, true, true, true, ""); !strings.Contains(n, "no ui8px CLI") {
		t.Errorf("no cli: %s", n)
	}
	// A project without the gate script hears nothing about ui8px.
	if n := tc.NoteWith(false, false, true, false, true, true, true, ""); strings.Contains(n, "ui8px") {
		t.Errorf("ui8px in the note of a project without scripts/ui8px.sh:\n%s", n)
	}
}

func TestHasUI8PXStep(t *testing.T) {
	dir := t.TempDir()
	if HasUI8PXStep(dir) {
		t.Fatal("no script")
	}
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, UI8PXScript), []byte("#!/bin/sh\n"), 0o755)
	if !HasUI8PXStep(dir) {
		t.Fatal("scripts/ui8px.sh")
	}
}

// The pinned CLI lints offline, as the agent's shell runs it: through the UI8PX command line, no network, no npm.
func TestPinnedUI8PXLintsOffline(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node")
	}
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	cache := t.TempDir()
	if _, err := EnsureUI8PX(context.Background(), cache); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	run := func(html string) (string, error) {
		_ = os.WriteFile(filepath.Join(ws, "a.html"), []byte(html), 0o644)
		c := exec.Command("sh", "-c", `$UI8PX lint .`)
		c.Dir = ws
		c.Env = append([]string{"PATH=" + filepath.Dir(node) + ":/usr/bin:/bin", "HOME=" + ws}, UI8PXEnv(cache)...)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := run(`<div class="p-4 flex"></div>`); err != nil || !strings.Contains(out, "No ui8px lint violations") {
		t.Fatalf("clean file: %v\n%s", err, out)
	}
	if out, err := run(`<div class="p-3 flex"></div>`); err == nil || !strings.Contains(out, "UI8PX001") {
		t.Fatalf("p-3 must be refused (exit 1, UI8PX001): %v\n%s", err, out)
	}
}

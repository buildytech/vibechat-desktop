package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent/pi"
)

func tgz(t *testing.T, files map[string]string) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = zw.Close()
	return b.Bytes()
}

// ensure-pi takes bin/node only, and refuses a tarball that is not the pinned one.
func TestEnsurePiNodeTarball(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "node", "bin", "node")
	raw := tgz(t, map[string]string{"node-v1-linux-x64/bin/node": "#!/bin/sh\n", "node-v1-linux-x64/lib/x.js": "x", "../evil": "x"})
	if err := extractNode(raw, dst); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dst); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", err, st)
	}
	from := t.TempDir()
	_ = os.WriteFile(filepath.Join(from, path.Base(pi.PinnedLock().NodeRuntime.URL)), raw, 0o644)
	if _, err := installPi(t.TempDir(), from); err == nil || !strings.Contains(err.Error(), "does not match the pinned") {
		t.Fatalf("want a sha256 refusal, got %v", err)
	}
	if err := extractNode(tgz(t, map[string]string{"x/lib/node": "x"}), dst); err == nil {
		t.Fatal("a tarball without bin/node was accepted")
	}
}

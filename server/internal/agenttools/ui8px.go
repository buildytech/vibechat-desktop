package agenttools

// ui8px for the agent's offline shell (ADR 0011, amended in ADR 0013).
//
// ui8px (github.com/ui8kit/ui8px-cli) is a Node CLI with no runtime dependencies. The starters' scripts/ui8px.sh clone
// and build it unless UI8PX names a command, which needs git, npm and the network: none of them in the agent's shell.
// The host therefore carries the CLI itself: the compiled dist/ of the commit the starters pin (tag v0.5.0), packed into
// the server binary (ui8px-0.5.0.tgz, made by `go run ./server/cmd/fetch-ui8px`, which builds the pinned commit from
// source). Extracting it needs no network: it is unpacked into the tools cache, checked against UI8PXTreeSHA256, and
// shown to the agent read-only. UI8PX is "node <cache>/ui8px-0.5.0/dist/index.js" (the form the starters' own script
// uses); `node` is the one the agent's shell has already (Node, or Bun under that name: sandbox.EnsureNode).

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/golock"
)

// UI8PXVersion and UI8PXCommit are the pinned release: tag v0.5.0 of ui8kit/ui8px-cli, the same one the starters'
// scripts/ui8px.sh build.
const (
	UI8PXVersion = "0.5.0"
	UI8PXCommit  = "7e5eb9a65a9eacbbaab34778bc19dfd091e373c3"
	UI8PXRepo    = "https://github.com/ui8kit/ui8px-cli"
	// UI8PXTreeSHA256 is TreeDigest of the packed tree (package.json, LICENSE, dist/): what an extraction must equal.
	UI8PXTreeSHA256 = "0b2ffb2751f88d8c45499579053458ca0e094e20f9f36a60a51e4ffccfd6e76b"
)

//go:embed ui8px-0.5.0.tgz
var ui8pxArchive []byte

// UI8PXArchive is the packed tree (for the maintainer tool's reproducibility check).
func UI8PXArchive() []byte { return ui8pxArchive }

const ui8pxMarker = ".vibechat-ui8px.json"

// UI8PXDir is where the pinned CLI is unpacked in cache (it may not exist yet).
func UI8PXDir(cache string) string { return filepath.Join(cache, "ui8px-"+UI8PXVersion) }

// UI8PXEntry is the CLI's entry file.
func UI8PXEntry(cache string) string { return filepath.Join(UI8PXDir(cache), "dist", "index.js") }

// UI8PXReady reports whether the pinned CLI is unpacked and was verified (the marker names the pinned tree digest).
func UI8PXReady(cache string) bool {
	if cache == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(UI8PXDir(cache), ui8pxMarker))
	if err != nil || !strings.Contains(string(raw), UI8PXTreeSHA256) {
		return false
	}
	st, err := os.Stat(UI8PXEntry(cache))
	return err == nil && st.Mode().IsRegular()
}

// EnsureUI8PX unpacks the pinned CLI into cache when it is not there (verified, atomic, no network). It answers the
// entry file's path. Concurrent callers wait for each other.
func EnsureUI8PX(ctx context.Context, cache string) (string, error) {
	if cache == "" {
		return "", errors.New("no tools cache (the server user has no home folder)")
	}
	if UI8PXReady(cache) {
		return UI8PXEntry(cache), nil
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", err
	}
	release, err := golock.Lock(ctx, filepath.Join(cache, "ui8px.lock.d"))
	if err != nil {
		return "", err
	}
	defer release()
	if UI8PXReady(cache) {
		return UI8PXEntry(cache), nil
	}
	if err := extractUI8PX(ui8pxArchive, UI8PXDir(cache), UI8PXTreeSHA256); err != nil {
		return "", err
	}
	return UI8PXEntry(cache), nil
}

// extractUI8PX unpacks tgz into dir (replacing it): regular files and folders only, nothing that leaves dir, the
// tree must hash to want. The marker is written last.
func extractUI8PX(tgz []byte, dir, want string) error {
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return err
	}
	tmp := dir + ".part"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	tr := tar.NewReader(zr)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("ui8px archive: unsafe path %q", h.Name)
		}
		dst := filepath.Join(tmp, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > 16<<20 {
				return errors.New("ui8px archive: too large")
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, io.LimitReader(tr, h.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("ui8px archive: %q is not a regular file or folder", h.Name)
		}
	}
	got, err := TreeDigest(tmp)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("ui8px tree digest %s does not match the pinned %s", got, want)
	}
	if err := os.WriteFile(filepath.Join(tmp, ui8pxMarker), []byte(`{"version":"`+UI8PXVersion+`","commit":"`+UI8PXCommit+`","tree":"`+want+`"}`+"\n"), 0o644); err != nil {
		return err
	}
	_ = os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}

// TreeDigest is a SHA-256 over the regular files under dir: for each, in path order, "<slash path> <sha256 of the
// content>\n". File modes, times and the marker file do not count.
func TreeDigest(dir string) (string, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() == ui8pxMarker {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		sum := sha256.Sum256(raw)
		lines = append(lines, filepath.ToSlash(rel)+" "+hex.EncodeToString(sum[:]))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(lines)
	all := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	return hex.EncodeToString(all[:]), nil
}

// UI8PXEnv tells the starters' scripts/ui8px.sh to run the provided CLI instead of cloning and building one. UI8PX is
// a command line the script word-splits, so a cache path with whitespace cannot be used (nothing is set then).
func UI8PXEnv(cache string) []string {
	if cache == "" {
		return nil
	}
	entry := UI8PXEntry(cache)
	if strings.ContainsAny(entry, " \t\n'\"\\$`") {
		return nil
	}
	return []string{"UI8PX=node " + entry}
}

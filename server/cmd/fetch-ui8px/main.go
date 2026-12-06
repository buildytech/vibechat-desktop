// fetch-ui8px builds the pinned ui8px CLI from source and packs it for the server (ADR 0013): it clones
// github.com/ui8kit/ui8px-cli at the tag the starters pin, refuses a tree whose commit is not the pinned one, runs
// `npm ci` and `npm run build` there, and packs package.json, LICENSE and dist/ into a deterministic tar.gz that
// server/internal/agenttools embeds. The tree digest it prints is agenttools.UI8PXTreeSHA256.
//
// Usage: go run ./cmd/fetch-ui8px -out internal/agenttools/ui8px-0.5.0.tgz   build from source and write the archive
//
//	go run ./cmd/fetch-ui8px -check                                              rebuild and compare with the embedded one
//
// Needs git, node and npm, and the network. Maintainers only: the server never runs it.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/agenttools"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

func main() {
	out := flag.String("out", "", "write the archive here")
	check := flag.Bool("check", false, "rebuild from source and compare with the embedded archive and the pinned digest")
	src := flag.String("src", "", "use this already built checkout instead of cloning (dist/ present)")
	flag.Parse()
	log.SetFlags(0)
	if *out == "" && !*check {
		flag.Usage()
		os.Exit(2)
	}
	work, err := os.MkdirTemp("", "fetch-ui8px-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(work)
	checkout := *src
	if checkout == "" {
		checkout = filepath.Join(work, "ui8px-cli")
		build(checkout)
	}
	stage := filepath.Join(work, "stage")
	for _, f := range []string{"package.json", "LICENSE"} {
		cp(filepath.Join(checkout, f), filepath.Join(stage, f))
	}
	if err := copyTree(filepath.Join(checkout, "dist"), filepath.Join(stage, "dist")); err != nil {
		log.Fatal(err)
	}
	digest, err := agenttools.TreeDigest(stage)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("tree digest:", digest)
	if *check {
		if digest != agenttools.UI8PXTreeSHA256 {
			log.Fatalf("fetch-ui8px: the source builds to %s, the pinned digest is %s", digest, agenttools.UI8PXTreeSHA256)
		}
		emb := filepath.Join(work, "embedded")
		if err := unpack(agenttools.UI8PXArchive(), emb); err != nil {
			log.Fatal(err)
		}
		if d, err := agenttools.TreeDigest(emb); err != nil || d != digest {
			log.Fatalf("fetch-ui8px: the embedded archive has digest %s (%v), the source %s", d, err, digest)
		}
		fmt.Println("ok: the embedded archive is the build of", agenttools.UI8PXCommit)
	}
	if *out != "" {
		raw, err := pack(stage)
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*out, raw, 0o644); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("wrote %s (%d bytes)\n", *out, len(raw))
	}
}

func run(dir, name string, args ...string) string {
	c := procgroup.Command(name, args...)
	c.Dir = dir
	c.Stderr = os.Stderr
	o, err := c.Output()
	if err != nil {
		log.Fatalf("fetch-ui8px: %s %s: %v", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(o))
}

func build(dir string) {
	run("", "git", "-c", "advice.detachedHead=false", "clone", "-q", "--depth", "1", "--branch", "v"+agenttools.UI8PXVersion, agenttools.UI8PXRepo, dir)
	if got := run(dir, "git", "rev-parse", "HEAD"); got != agenttools.UI8PXCommit {
		log.Fatalf("fetch-ui8px: tag v%s is %s, expected %s: refusing to build", agenttools.UI8PXVersion, got, agenttools.UI8PXCommit)
	}
	run(dir, "npm", "ci", "--silent", "--no-audit", "--no-fund")
	run(dir, "npm", "run", "--silent", "build")
}

func cp(from, to string) {
	raw, err := os.ReadFile(from)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(to, raw, 0o644); err != nil {
		log.Fatal(err)
	}
}

func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		if !d.Type().IsRegular() || strings.HasSuffix(d.Name(), ".map") || strings.HasSuffix(d.Name(), ".d.ts") {
			return nil
		}
		cp(p, filepath.Join(to, rel))
		return nil
	})
}

// pack is a deterministic tar.gz of dir: sorted paths, no owners, times at the epoch, entry file executable.
func pack(dir string) ([]byte, error) {
	var names []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			names = append(names, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	tw := tar.NewWriter(zw)
	for _, n := range names {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(n)))
		if err != nil {
			return nil, err
		}
		mode := int64(0o644)
		if n == "dist/index.js" {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: mode, Size: int64(len(raw)), ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR, Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(raw); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func unpack(tgz []byte, dir string) error {
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			return err
		}
	}
}

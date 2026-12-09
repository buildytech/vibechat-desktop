package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent/pi"
)

// Where `vibechat-server ensure-pi` installs the Pi runtime on a packaged server (root; next to the pinned Go).
const (
	piRoot     = "/opt/vibechat"
	piMaxBytes = 128 << 20
)

func piDirs(root string) (node, dir string) {
	return filepath.Join(root, "node", "bin", "node"), filepath.Join(root, "pi")
}

// ensurePi installs the pinned Node (bin/node of the official linux-x64 tarball, sha256 checked) and the pinned Pi
// package (sha512 checked, pi.Extract) into <root>/node and <root>/pi; idempotent. --from takes both files from a
// folder (the desktop app's setup downloads them on the host and pushes them into the container, which has no egress
// to nodejs.org); without it they are downloaded.
func ensurePi(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ensure-pi", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", piRoot, "folder to install node/ and pi/ into")
	from := fs.String("from", "", "folder with the Node tarball and the Pi tarball (else they are downloaded)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	msg, err := installPi(*root, *from)
	if err != nil {
		fmt.Fprintln(stderr, "ensure-pi:", err)
		return 1
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

func installPi(root, from string) (string, error) {
	lock := pi.PinnedLock()
	nr := lock.NodeRuntime
	if nr.URL == "" || nr.SHA256 == "" {
		return "", errors.New("pi.lock.json has no nodeRuntime")
	}
	node, dir := piDirs(root)
	var did []string
	if v, err := pi.NodeVersion(node); err != nil || v != nr.Version {
		raw, err := piFile(from, nr.URL)
		if err != nil {
			return "", err
		}
		if got := sha256Hex(raw); got != nr.SHA256 {
			return "", fmt.Errorf("node tarball sha256 %s does not match the pinned %s", got, nr.SHA256)
		}
		if err := extractNode(raw, node); err != nil {
			return "", err
		}
		did = append(did, "node "+nr.Version)
	}
	if _, err := pi.Locate(lock, node, dir, exec.LookPath); err != nil {
		raw, err := piFile(from, lock.Tarball)
		if err != nil {
			return "", err
		}
		if err := pi.Extract(lock, raw, dir); err != nil {
			return "", err
		}
		did = append(did, "pi "+lock.Version)
	}
	in, err := pi.Locate(lock, node, dir, exec.LookPath)
	if err != nil {
		return "", err
	}
	if len(did) == 0 {
		return "pi: " + in.Describe() + " already in " + root, nil
	}
	return "pi: installed " + strings.Join(did, ", ") + " into " + root + " (" + in.Describe() + ")", nil
}

// piFile is the file of url: from the folder (its base name) or downloaded.
func piFile(from, url string) ([]byte, error) {
	if from != "" {
		raw, err := os.ReadFile(filepath.Join(from, path.Base(url)))
		if err != nil {
			return nil, err
		}
		return raw, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, piMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > piMaxBytes {
		return nil, fmt.Errorf("%s is too large", url)
	}
	return raw, nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// extractNode writes the tarball's <top>/bin/node (and nothing else) to dst, atomically.
func extractNode(tgz []byte, dst string) error {
	zr, err := gzip.NewReader(strings.NewReader(string(tgz)))
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("node tarball has no bin/node")
		}
		if err != nil {
			return err
		}
		parts := strings.Split(path.Clean(h.Name), "/")
		if len(parts) != 3 || parts[1] != "bin" || parts[2] != "node" || h.Typeflag != tar.TypeReg {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		tmp := dst + ".part"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, io.LimitReader(tr, piMaxBytes)); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Rename(tmp, dst)
	}
}

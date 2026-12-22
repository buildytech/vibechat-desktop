// Package manifest loads and validates the declarative FactorY toolchains and runtimes manifest.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	vibechat "github.com/buildytech/vibechat-desktop"
)

// Manifest is the declarative single source of truth for FactorY toolchains, agent runtimes,
// and default egress allowlist domains, synced from buildytech/factory toolchains.manifest.json.
type Manifest struct {
	Schema          string     `json:"$schema,omitempty"`
	SchemaVersion   int        `json:"schemaVersion"`
	Description     string     `json:"description,omitempty"`
	Sources         *Sources   `json:"sources,omitempty"`
	EgressAllowlist []string   `json:"egressAllowlist"`
	Toolchains      Toolchains `json:"toolchains"`
	Runtimes        Runtimes   `json:"runtimes"`
}

// Sources records the upstream origin of pinned versions.
type Sources struct {
	Repository string   `json:"repository"`
	Commit     string   `json:"commit"`
	Files      []string `json:"files"`
}

// Toolchains groups pinned language toolchains.
type Toolchains struct {
	Go   GoToolchain   `json:"go"`
	Rust RustToolchain `json:"rust"`
}

// GoToolchain describes the pinned Go distribution.
type GoToolchain struct {
	Version       string                `json:"version"`
	InstallDir    string                `json:"installDir"`
	Root          string                `json:"root"`
	Bin           string                `json:"bin"`
	Artifacts     map[string]GoArtifact `json:"artifacts"`
	EgressDomains []string              `json:"egressDomains"`
}

// GoArtifact is a verified downloadable Go tarball.
type GoArtifact struct {
	Archive string `json:"archive"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

// RustToolchain describes the pinned Rust and rustup distribution.
type RustToolchain struct {
	Toolchain     string              `json:"toolchain"`
	RustupVersion string              `json:"rustupVersion"`
	Profile       string              `json:"profile"`
	Components    []string            `json:"components"`
	InstallDir    string              `json:"installDir"`
	Inits         map[string]RustInit `json:"inits"`
	EgressDomains []string            `json:"egressDomains"`
}

// RustInit is a verified rustup-init binary for a platform.
type RustInit struct {
	Triple string `json:"triple"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Runtimes groups pinned agent runtimes.
type Runtimes struct {
	Pi           *PiRuntime           `json:"pi,omitempty"`
	CursorBridge *CursorBridgeRuntime `json:"cursorBridge,omitempty"`
}

// PiRuntime describes the pinned Pi coding agent runtime.
type PiRuntime struct {
	Package     string       `json:"package"`
	Version     string       `json:"version"`
	Tarball     string       `json:"tarball"`
	Integrity   string       `json:"integrity"`
	Entry       string       `json:"entry"`
	Node        string       `json:"node"`
	NodeRuntime *NodeRuntime `json:"nodeRuntime,omitempty"`
}

// NodeRuntime describes the pinned Node.js binary used by Pi.
type NodeRuntime struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

// CursorBridgeRuntime describes the pinned Cursor SDK bridge and baseline Bun runtime.
type CursorBridgeRuntime struct {
	Bridge struct {
		Version string            `json:"version"`
		URL     string            `json:"url"`
		SHA256  map[string]string `json:"sha256"`
	} `json:"bridge"`
	BaselineRuntime *BaselineBunRuntime `json:"baselineRuntime,omitempty"`
}

// BaselineBunRuntime describes the pinned baseline Bun archive used for container previews.
type BaselineBunRuntime struct {
	Bun       string            `json:"bun"`
	URL       string            `json:"url"`
	Platforms []string          `json:"platforms"`
	SHA256    map[string]string `json:"sha256"`
}

// BunArtifact is a resolved platform-specific Bun archive from BaselineRuntime.
type BunArtifact struct {
	Version string
	URL     string
	SHA256  string
}

var (
	defaultOnce sync.Once
	defaultMan  *Manifest
	defaultErr  error
)

// DefaultEmbed parses the embedded repository toolchains.manifest.json.
func DefaultEmbed() (*Manifest, error) {
	defaultOnce.Do(func() {
		defaultMan, defaultErr = LoadBytes(vibechat.DefaultManifestJSON)
	})
	return defaultMan, defaultErr
}

// MustDefault returns the embedded manifest or panics if it is malformed.
func MustDefault() *Manifest {
	m, err := DefaultEmbed()
	if err != nil {
		panic(err)
	}
	return m
}

// Load reads and validates a manifest file from disk.
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("manifest: read %s: %w", path, err)
	}
	return LoadBytes(data)
}

// LoadBytes parses and validates a JSON manifest payload.
func LoadBytes(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("manifest: decode json: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks required structural invariants on the manifest.
func (m *Manifest) Validate() error {
	if m.SchemaVersion != 1 {
		return fmt.Errorf("manifest: unsupported schemaVersion %d (expected 1)", m.SchemaVersion)
	}
	if strings.TrimSpace(m.Toolchains.Go.Version) == "" {
		return errors.New("manifest: toolchains.go.version is required")
	}
	if len(m.Toolchains.Go.Artifacts) == 0 {
		return errors.New("manifest: toolchains.go.artifacts must not be empty")
	}
	for plat, a := range m.Toolchains.Go.Artifacts {
		if a.URL == "" || len(a.SHA256) != 64 || a.Size <= 0 {
			return fmt.Errorf("manifest: invalid go artifact %q", plat)
		}
	}
	if strings.TrimSpace(m.Toolchains.Rust.Toolchain) == "" {
		return errors.New("manifest: toolchains.rust.toolchain is required")
	}
	if len(m.Toolchains.Rust.Inits) == 0 {
		return errors.New("manifest: toolchains.rust.inits must not be empty")
	}
	for plat, init := range m.Toolchains.Rust.Inits {
		if init.URL == "" || len(init.SHA256) != 64 || init.Size <= 0 {
			return fmt.Errorf("manifest: invalid rust init %q", plat)
		}
	}
	return nil
}

// EgressDomains returns the deduplicated, sorted union of manifest-level and toolchain-level egress domains.
func (m *Manifest) EgressDomains() []string {
	seen := make(map[string]struct{})
	add := func(list []string) {
		for _, d := range list {
			d = strings.ToLower(strings.TrimSpace(d))
			if d != "" {
				seen[d] = struct{}{}
			}
		}
	}
	add(m.EgressAllowlist)
	add(m.Toolchains.Go.EgressDomains)
	add(m.Toolchains.Rust.EgressDomains)
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// GoArtifact returns the pinned Go tarball metadata for goos/goarch (for example "linux", "amd64").
func (m *Manifest) GoArtifact(goos, goarch string) (GoArtifact, bool) {
	key := fmt.Sprintf("%s-%s", strings.ToLower(goos), strings.ToLower(goarch))
	a, ok := m.Toolchains.Go.Artifacts[key]
	return a, ok
}

// RustInit returns the pinned rustup-init metadata for goos/goarch.
func (m *Manifest) RustInit(goos, goarch string) (RustInit, bool) {
	key := fmt.Sprintf("%s-%s", strings.ToLower(goos), strings.ToLower(goarch))
	r, ok := m.Toolchains.Rust.Inits[key]
	return r, ok
}

// BunArtifact returns the pinned baseline Bun archive for a target (for example "linux-x64").
func (m *Manifest) BunArtifact(target string) (BunArtifact, bool) {
	if m.Runtimes.CursorBridge == nil || m.Runtimes.CursorBridge.BaselineRuntime == nil {
		return BunArtifact{}, false
	}
	br := m.Runtimes.CursorBridge.BaselineRuntime
	sum, ok := br.SHA256[target]
	if !ok || sum == "" || br.Bun == "" || br.URL == "" {
		return BunArtifact{}, false
	}
	return BunArtifact{
		Version: br.Bun,
		URL:     strings.ReplaceAll(br.URL, "{target}", target),
		SHA256:  sum,
	}, true
}

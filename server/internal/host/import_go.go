package host

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/buildytech/vibechat-desktop/internal/gopin"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// The go adapter: a Go project with main.go at the root (fastygo/laravel-starter and the same layout), imported
// into an Empty project. It is not the PocketBase templ starter (that stays with the templ adapter: go.mod +
// cmd/site/main.go). A UI8Kit config next to it (framework htmltemplate) does not hand the ZIP to the Vite
// adapters. The host's go profile has no files to fill in. Modules come from the Go proxy at install; Verify is
// `go build -o .vibechat/bin/site .` (the same binary the preview's go-dev runs).

type goAdapter struct{}

func (goAdapter) ID() string     { return "go" }
func (goAdapter) Runner() string { return "go-templ" }

func (goAdapter) Detect(in *importInput) bool {
	_, mod := in.by["go.mod"]
	_, main := in.by["main.go"]
	_, site := in.by["cmd/site/main.go"]
	_, cargo := in.by["Cargo.toml"]
	return mod && main && !site && !cargo
}

func (goAdapter) DataPaths() []string {
	return []string{"resources/", "templates/", "static/", "public/", "assets/", "manifest.json"}
}

func (goAdapter) Validate(_ context.Context, in *importInput, _ templates.Profile) error {
	for _, need := range []string{"go.mod", "go.sum", "main.go"} {
		if _, ok := in.by[need]; !ok {
			return importFail(http.StatusBadRequest, "A Go import needs "+need+" at the root")
		}
	}
	for _, f := range in.files {
		switch {
		case f.path == "go.work" || strings.HasPrefix(f.path, "go.work."):
			return importFail(http.StatusBadRequest, "A Go import must not include go.work")
		case f.path == "vendor" || strings.HasPrefix(f.path, "vendor/"):
			return importFail(http.StatusBadRequest, "A Go import must not include vendor/")
		}
	}
	mf, err := modfile.Parse("go.mod", in.by["go.mod"], nil)
	if err != nil {
		return importFail(http.StatusBadRequest, "go.mod is not valid: "+err.Error())
	}
	if mf.Module == nil || mf.Module.Mod.Path == "" {
		return importFail(http.StatusBadRequest, "go.mod has no module line")
	}
	if mf.Go != nil && !goVersionAllowed(mf.Go.Version) {
		return importFail(http.StatusBadRequest, "go.mod: go "+mf.Go.Version+" is not supported (this server builds with Go "+gopin.Version+", go 1.22 or newer)")
	}
	if mf.Toolchain != nil {
		v := strings.TrimPrefix(mf.Toolchain.Name, "go")
		if v == mf.Toolchain.Name || !goVersionAllowed(v) {
			return importFail(http.StatusBadRequest, "go.mod: toolchain "+mf.Toolchain.Name+" is not supported (this server has go"+gopin.Version+")")
		}
	}
	return nil
}

func (goAdapter) Fill(staging string, _ *importInput, _ templates.Profile) error {
	return templates.EnsureIgnored(staging, templates.GoIgnore)
}

func (goAdapter) Verify(ctx context.Context, dir string, tpl templates.Profile, log func(string)) (string, error) {
	if err := os.MkdirAll(filepath.Join(dir, ".vibechat", "bin"), 0o755); err != nil {
		return "", err
	}
	var out bytes.Buffer
	argv := append(append([]string{"go", "build"}, siteBuildOf(ctx).goArgs()...), "-o", ".vibechat/bin/site", ".")
	err := runProjectTool(ctx, dir, argv, toolSpec(tpl), log, &out)
	return strings.TrimSpace(out.String()), err
}

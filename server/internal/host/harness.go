package host

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/harness"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// The project's agent instructions (ADR 0014 superseded by 0016): AGENTS.md, CLAUDE.md, .cursor rules and skills,
// the brief and .buildy/host-notes.md in the project tree. Before every run the host maps them onto the chat's
// runtime (harness.Build): the Cursor SDK reads the project files itself and gets the host notes in front of the
// message; Pi gets always-apply rules and the host notes in front of the message, glob and description rules as
// skills (--skill), and --no-skills so only those paths load. Neither runtime gets a system prompt from the host.
// What the host generates for a run is written to .vibechat/harness in the work folder (excluded from git, refreshed
// every run). The host notes file is read from the work folder; if it is missing, the built-in default is used.

func (h *Host) notesKind(p store.Project) harness.NotesKind {
	return harness.NotesKind{PublicOrigin: h.publicOrigin(p), DevPreview: h.hasDevPreview(p)}
}

// notesSource is the host notes file in dir (the project folder or a chat's worktree), or the built-in default.
func (h *Host) notesSource(p store.Project, dir string) (text string, isDefault bool) {
	abs, ok := resolveInProject(dir, harness.NotesPath)
	if ok {
		if st, err := os.Lstat(abs); err == nil && st.Mode().IsRegular() && st.Size() <= harness.MaxBytes {
			if b, err := os.ReadFile(abs); err == nil {
				return string(b), false
			}
		}
	}
	return harness.DefaultNotes(h.notesKind(p)), true
}

// hostNotes is the rendered notes text the agent gets (no trailing blank line), for the default runtime in the project
// folder.
func (h *Host) hostNotes(p store.Project) string {
	rt := ""
	if h.opts.Agents != nil {
		rt = h.opts.Agents.Default()
	}
	return h.hostNotesFor(p, rt, p.Path)
}

// hostNotesFor is hostNotes for one runtime and work folder: {{network}} depends on both (network.go).
func (h *Host) hostNotesFor(p store.Project, runtime, dir string) string {
	src, _ := h.notesSource(p, dir)
	return harness.RenderNotes(src, h.notesKind(p), harness.NotesVars{Toolchain: h.toolchainNote(p), SeedData: h.dataNoteFor(p),
		Network: h.networkNote(h.opts.Store.Network(p.ID), runtime, dir)})
}

// projectHarnessFiles are the instruction files in dir (the project folder or a chat's worktree).
func (h *Host) projectHarnessFiles(dir string) []harness.File {
	seen := map[string]bool{}
	var out []harness.File
	add := func(rel string) {
		rel = filepath.ToSlash(rel)
		if seen[rel] {
			return
		}
		clean, _, err := harness.CleanPath(rel)
		if err != nil || clean != rel {
			return
		}
		abs, ok := resolveInProject(dir, rel)
		if !ok {
			return
		}
		st, err := os.Lstat(abs)
		if err != nil || !st.Mode().IsRegular() || st.Size() > harness.MaxBytes {
			return
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return
		}
		seen[rel] = true
		out = append(out, harness.File{Path: rel, Content: string(b)})
	}
	for _, f := range harness.DefaultProjectFiles {
		add(f)
	}
	rules := filepath.Join(dir, ".cursor", "rules")
	_ = filepath.WalkDir(rules, func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".mdc") {
			if rel, err := filepath.Rel(dir, full); err == nil {
				add(rel)
			}
		}
		return nil
	})
	if ents, err := os.ReadDir(filepath.Join(dir, ".cursor", "skills")); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				add(".cursor/skills/" + e.Name() + "/SKILL.md")
			}
		}
	}
	return out
}

// prepareHarness readies the work folder for a run and answers the prompt the runtime gets: the generated files of
// the plan written under .vibechat/harness, the host notes and (for Pi) always-apply rules in front of the message,
// and skill folders for Pi.
func (h *Host) prepareHarness(p store.Project, dir, runtime, text string) (codingagent.Prompt, error) {
	files := h.projectHarnessFiles(dir)
	pl := harness.Build(runtime, files, h.hostNotesFor(p, runtime, dir))
	if err := writeGenerated(dir, pl.Files); err != nil {
		return codingagent.Prompt{}, err
	}
	_ = excludeFromGit(p.Path, "/"+previewReportDir+"/")
	prompt := codingagent.Prompt{Text: pl.Prefix + text}
	if runtime == harness.RuntimePi {
		for _, d := range pl.SkillDirs {
			prompt.SkillPaths = append(prompt.SkillPaths, filepath.Join(dir, filepath.FromSlash(d)))
		}
	}
	return prompt, nil
}

// writeGenerated replaces .vibechat/harness in dir with the plan's files.
func writeGenerated(dir string, files []harness.Generated) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(previewReportDir); err == nil && !st.IsDir() {
		if err := root.Remove(previewReportDir); err != nil {
			return err
		}
	}
	if err := root.RemoveAll(filepath.FromSlash(harness.GenDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, g := range files {
		if !strings.HasPrefix(g.Path, harness.GenDir+"/") {
			continue
		}
		if err := root.MkdirAll(filepath.FromSlash(path.Dir(g.Path)), 0o755); err != nil {
			return err
		}
		if err := root.WriteFile(filepath.FromSlash(g.Path), []byte(g.Content), 0o444); err != nil {
			return err
		}
	}
	return nil
}

package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// recPreview records what the preview was asked, in order, so a test can tell that the data was wiped between the stop
// and the start.
type recPreview struct {
	fakePreview
	mu    sync.Mutex
	calls []string
	// onEnsure runs at the start of Ensure (a test reads the folder as the starting site would find it).
	onEnsure  func(dir string)
	ensureErr error
}

func (r *recPreview) Ensure(id, dir string, _ templates.Profile) (PreviewStatus, error) {
	r.mu.Lock()
	r.calls = append(r.calls, "ensure")
	r.mu.Unlock()
	if r.onEnsure != nil {
		r.onEnsure(dir)
	}
	if r.ensureErr != nil {
		return PreviewStatus{}, r.ensureErr
	}
	return r.st, nil
}
func (r *recPreview) Stop(string) { r.mu.Lock(); r.calls = append(r.calls, "stop"); r.mu.Unlock() }
func (r *recPreview) log() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.calls, ",")
}

// dataEnv is a host with a go-templ-like template (runner go-templ, so it has a PocketBase data folder) and a Rust-like
// one (runner cargo, SQLite files), next to the mini one.
func dataEnv(t *testing.T, fp *recPreview) testEnv {
	t.Helper()
	e := newEnv(t, pinnedSeam(t), false)
	g := miniTemplate
	g.ID, g.Name, g.Runner, g.Tool, g.Dev = "gotempl", "Go", "go-templ", "go", []string{"{self}", "go-dev"}
	lg := miniTemplate
	lg.ID, lg.Name, lg.Runner, lg.Tool, lg.Dev = "go", "Go (root main)", "go-templ", "go", []string{"{self}", "go-dev"}
	rs := miniTemplate
	rs.ID, rs.Name, rs.Runner, rs.Tool, rs.Dev, rs.PublicOrigin = "rust", "Rust", "cargo", "cargo", []string{"{self}", "cargo-dev"}, true
	e.host.opts.Templates = append(e.host.opts.Templates, g, lg, rs)
	e.host.opts.Preview = fp
	e.host.opts.LookPath = func(string) (string, error) { return "/usr/bin/tool", nil }
	return e
}

func dataProject(t *testing.T, e testEnv, tpl string) (id, dir string) {
	t.Helper()
	code, out := call(t, e.host, "POST", "/projects", map[string]any{"name": "site-" + tpl, "templateId": tpl})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id = out["project"].(map[string]any)["id"].(string)
	p, err := e.host.opts.Store.Project(id)
	if err != nil {
		t.Fatal(err)
	}
	return id, p.Path
}

func put(t *testing.T, dir, rel, body string) {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(dir, rel string) string {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func exists(dir, rel string) bool {
	_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

func TestResetGoStarterBacksUpWipesAndRestarts(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true, URL: "http://x/"}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "gotempl")
	put(t, dir, ".vibechat/pb_data/data.db", "ADMIN-EDITED")
	put(t, dir, ".vibechat/pb_data/data.db-wal", "wal")
	put(t, dir, ".vibechat/pb_data/storage/cover.webp", "img")
	put(t, dir, ".vibechat/pb_data/backups/pb-own.zip", "keepme")
	put(t, dir, ".vibechat/bin/site", "binary")
	put(t, dir, "internal/seed/seed.go", "seed source")
	fp.onEnsure = func(d string) {
		// What the starting site finds: no data, the pocketbase backups and the binary untouched.
		if exists(d, ".vibechat/pb_data/data.db") || exists(d, ".vibechat/pb_data/storage") || !exists(d, ".vibechat/pb_data/backups/pb-own.zip") || !exists(d, ".vibechat/bin/site") {
			t.Errorf("not wiped: db=%v storage=%v pbown=%v bin=%v", exists(d, ".vibechat/pb_data/data.db"), exists(d, ".vibechat/pb_data/storage"), exists(d, ".vibechat/pb_data/backups/pb-own.zip"), exists(d, ".vibechat/bin/site"))
		}
	}

	code, d := call(t, e.host, "GET", "/projects/"+id+"/preview-data", nil)
	if code != 200 || d["supported"] != true || d["kind"] != "pocketbase" || d["hasData"] != true || len(d["backups"].([]any)) != 0 || !strings.Contains(d["seed"].(string), "internal/seed") {
		t.Fatalf("preview-data: %d %v", code, d)
	}
	code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", map[string]any{})
	if code != 200 || out["ok"] != true || out["action"] != "reset" || out["restarted"] != true || out["status"] != "running" || out["removed"].(float64) != 3 {
		t.Fatalf("reset: %d %v", code, out)
	}
	if fp.log() != "stop,ensure" {
		t.Fatalf("the preview was asked %q", fp.log())
	}
	bk := out["backup"].(map[string]any)
	bid := bk["id"].(string)
	if bk["files"].(float64) != 3 || bk["reason"] != "reset" {
		t.Fatalf("backup: %v", bk)
	}
	if got := read(dir, ".vibechat/backups/"+bid+"/data/.vibechat/pb_data/data.db"); got != "ADMIN-EDITED" {
		t.Fatalf("the backup holds %q", got)
	}
	if exists(dir, ".vibechat/backups/"+bid+"/data/.vibechat/pb_data/backups") {
		t.Fatal("PocketBase's own backups are not part of the backup")
	}
	if read(dir, "internal/seed/seed.go") != "seed source" {
		t.Fatal("project files were touched")
	}
	// The build log says it, so the agent and the Studio see the reset next to the builds.
	if bl := read(dir, ".vibechat/build.log"); !strings.Contains(bl, "preview data reset") || !strings.Contains(bl, bid) {
		t.Fatalf("build.log: %q", bl)
	}
	_, st := call(t, e.host, "GET", "/projects/"+id+"/status", nil)
	data, _ := st["data"].(map[string]any)
	last, _ := data["last"].(map[string]any)
	if data["supported"] != true || data["backups"].(float64) != 1 || last["action"] != "reset" || last["backupId"] != bid {
		t.Fatalf("status data: %v", data)
	}
	// Restore brings the edited data back, and backs up what it replaces.
	fp.onEnsure = nil
	put(t, dir, ".vibechat/pb_data/data.db", "SEEDED-AGAIN")
	code, out = call(t, e.host, "POST", "/projects/"+id+"/preview-data/restore", map[string]any{})
	if code != 200 || out["action"] != "restore" || out["restoredFrom"] != bid {
		t.Fatalf("restore: %d %v", code, out)
	}
	if read(dir, ".vibechat/pb_data/data.db") != "ADMIN-EDITED" || read(dir, ".vibechat/pb_data/storage/cover.webp") != "img" {
		t.Fatal("the backup was not restored")
	}
	safe := out["backup"].(map[string]any)
	if safe["reason"] != "before-restore" || read(dir, ".vibechat/backups/"+safe["id"].(string)+"/data/.vibechat/pb_data/data.db") != "SEEDED-AGAIN" {
		t.Fatalf("safety backup: %v", safe)
	}
}

func TestResetRustStarterWipesTheSQLiteFilesOnly(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "rust")
	put(t, dir, "storage/app/database.sqlite", "DB")
	put(t, dir, "storage/app/database.sqlite-wal", "WAL")
	put(t, dir, "storage/app/database.sqlite-shm", "SHM")
	put(t, dir, "storage/app/app.key", "SECRET-KEY")
	put(t, dir, "storage/app/media/a.png", "media")
	code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
	if code != 200 || out["publicOrigin"] != true || out["removed"].(float64) != 3 {
		t.Fatalf("reset: %d %v", code, out)
	}
	for _, f := range []string{"database.sqlite", "database.sqlite-wal", "database.sqlite-shm"} {
		if exists(dir, "storage/app/"+f) {
			t.Fatalf("%s is still there", f)
		}
	}
	if read(dir, "storage/app/app.key") != "SECRET-KEY" || read(dir, "storage/app/media/a.png") != "media" {
		t.Fatal("the app key and the media are not preview data")
	}
	bid := out["backup"].(map[string]any)["id"].(string)
	if read(dir, ".vibechat/backups/"+bid+"/data/storage/app/database.sqlite-wal") != "WAL" {
		t.Fatal("the WAL file is part of the SQLite backup")
	}
	if exists(dir, ".vibechat/backups/"+bid+"/data/storage/app/app.key") {
		t.Fatal("the app key must not be copied into a backup")
	}
}

func TestResetWithoutDataStillRestarts(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "rust")
	code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
	if code != 200 || out["backup"] != nil || out["removed"].(float64) != 0 || out["restarted"] != true {
		t.Fatalf("%d %v", code, out)
	}
	if exists(dir, ".vibechat/backups") && len(readDirNames(t, filepath.Join(dir, ".vibechat/backups"))) != 1 { // only last.json
		t.Fatalf("no backup folder without data: %v", readDirNames(t, filepath.Join(dir, ".vibechat/backups")))
	}
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestBackupsKeepTheNewestFive(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "rust")
	var ids []string
	for i := 0; i < 7; i++ {
		put(t, dir, "storage/app/database.sqlite", "v"+string(rune('0'+i)))
		code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
		if code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		ids = append(ids, out["backup"].(map[string]any)["id"].(string))
		time.Sleep(2 * time.Millisecond)
	}
	// An unfinished folder (no manifest) is cleaned up on the next run and never offered.
	put(t, dir, ".vibechat/backups/20200101-000000-000/data/storage/app/database.sqlite", "half")
	put(t, dir, "storage/app/database.sqlite", "v7")
	call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
	_, d := call(t, e.host, "GET", "/projects/"+id+"/preview-data", nil)
	list := d["backups"].([]any)
	if len(list) != dataBackupsKeep {
		t.Fatalf("%d backups kept: %v", len(list), list)
	}
	if exists(dir, ".vibechat/backups/20200101-000000-000") {
		t.Fatal("the unfinished backup was not removed")
	}
	for _, old := range ids[:3] {
		if exists(dir, ".vibechat/backups/"+old) {
			t.Fatalf("the old backup %s was kept", old)
		}
	}
	if list[0].(map[string]any)["id"].(string) <= list[1].(map[string]any)["id"].(string) {
		t.Fatalf("newest first: %v", list)
	}
}

func TestResetIsRefusedWhileTheAgentWorksAndForOtherTemplates(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "gotempl")
	put(t, dir, ".vibechat/pb_data/data.db", "DATA")
	e.host.mu.Lock()
	e.host.runs["s1"] = &activeRun{projectID: id}
	e.host.mu.Unlock()
	if code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil); code != 409 || !strings.Contains(out["error"].(string), "agent is working") {
		t.Fatalf("%d %v", code, out)
	}
	if fp.log() != "" || read(dir, ".vibechat/pb_data/data.db") != "DATA" {
		t.Fatalf("nothing may change while the agent works (calls %q)", fp.log())
	}
	e.host.mu.Lock()
	delete(e.host.runs, "s1")
	e.host.mu.Unlock()

	// A template without a database: no action, 409; the status carries no data object.
	mid, _ := dataProject(t, e, "mini")
	if code, _ := call(t, e.host, "POST", "/projects/"+mid+"/preview-data/reset", nil); code != 409 {
		t.Fatalf("mini reset: %d", code)
	}
	if code, d := call(t, e.host, "GET", "/projects/"+mid+"/preview-data", nil); code != 200 || d["supported"] != false {
		t.Fatalf("mini data: %d %v", code, d)
	}
	if _, st := call(t, e.host, "GET", "/projects/"+mid+"/status", nil); st["data"] != nil {
		t.Fatalf("status data: %v", st["data"])
	}
	// A Vite-like template has a preview but no database.
	vite := miniTemplate
	vite.ID, vite.Runner, vite.Dev = "svelte", "vite-bun", []string{"vite"}
	e.host.opts.Templates = append(e.host.opts.Templates, vite)
	vid, _ := dataProject(t, e, "svelte")
	if code, _ := call(t, e.host, "POST", "/projects/"+vid+"/preview-data/reset", nil); code != 409 {
		t.Fatalf("vite reset: %d", code)
	}
}

func TestRestoreNeedsABackupAndChecksTheManifest(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "rust")
	if code, _ := call(t, e.host, "POST", "/projects/"+id+"/preview-data/restore", nil); code != 404 {
		t.Fatalf("restore without a backup: %d", code)
	}
	if fp.log() != "" {
		t.Fatalf("a refused restore must not stop the preview: %q", fp.log())
	}
	put(t, dir, "storage/app/database.sqlite", "DB")
	_, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
	bid := out["backup"].(map[string]any)["id"].(string)
	if code, _ := call(t, e.host, "POST", "/projects/"+id+"/preview-data/restore", map[string]any{"backupId": "20990101-000000-000"}); code != 404 {
		t.Fatalf("unknown backup: %d", code)
	}
	if code, _ := call(t, e.host, "POST", "/projects/"+id+"/preview-data/restore", map[string]any{"backupId": "../x"}); code != 404 {
		t.Fatalf("bad id: %d", code)
	}
	// A manifest that names a file outside the data is refused, and nothing is written there.
	mf := ".vibechat/backups/" + bid + "/manifest.json"
	raw := strings.Replace(read(dir, mf), "storage/app/database.sqlite", "src/main.rs", 1)
	put(t, dir, mf, raw)
	put(t, dir, ".vibechat/backups/"+bid+"/data/src/main.rs", "evil")
	code, errOut := call(t, e.host, "POST", "/projects/"+id+"/preview-data/restore", map[string]any{"backupId": bid})
	if code != 409 || exists(dir, "src/main.rs") || fp.log() != "stop,ensure" {
		t.Fatalf("tampered manifest: %d %v, main.rs %v, calls %q", code, errOut, exists(dir, "src/main.rs"), fp.log())
	}
	// A backup that lost a file is refused before the preview is stopped or the data is wiped.
	put(t, dir, mf, strings.Replace(raw, "src/main.rs", "storage/app/database.sqlite-wal", 1))
	put(t, dir, "storage/app/database.sqlite", "CURRENT")
	if code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/restore", map[string]any{"backupId": bid}); code != 409 || !strings.Contains(out["error"].(string), "incomplete") {
		t.Fatalf("incomplete backup: %d %v", code, out)
	}
	if read(dir, "storage/app/database.sqlite") != "CURRENT" || fp.log() != "stop,ensure" {
		t.Fatalf("an incomplete backup must change nothing (calls %q)", fp.log())
	}
}

func TestResetNeverFollowsLinksOutOfTheProject(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "gotempl")
	outside := t.TempDir()
	put(t, outside, "victim.txt", "outside data")
	put(t, outside, "dir/inner.txt", "outside inner")
	put(t, dir, ".vibechat/pb_data/data.db", "DB")
	if err := os.Symlink(filepath.Join(outside, "victim.txt"), filepath.Join(dir, ".vibechat/pb_data/link-file")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := os.Symlink(filepath.Join(outside, "dir"), filepath.Join(dir, ".vibechat/pb_data/link-dir")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if read(outside, "victim.txt") != "outside data" || read(outside, "dir/inner.txt") != "outside inner" {
		t.Fatal("a link led the reset out of the project")
	}
	if exists(dir, ".vibechat/pb_data/link-file") || exists(dir, ".vibechat/pb_data/link-dir") {
		t.Fatal("the links themselves are part of the wiped data")
	}
	bid := out["backup"].(map[string]any)["id"].(string)
	if out["backup"].(map[string]any)["files"].(float64) != 1 || exists(dir, ".vibechat/backups/"+bid+"/data/.vibechat/pb_data/link-file") {
		t.Fatalf("links must not be copied into a backup: %v", out["backup"])
	}

	// The whole data folder replaced by a link: the link goes, the target stays.
	if err := os.RemoveAll(filepath.Join(dir, ".vibechat/pb_data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, ".vibechat/pb_data")); err != nil {
		t.Skip(err)
	}
	if code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if read(outside, "victim.txt") != "outside data" || exists(dir, ".vibechat/pb_data") {
		t.Fatal("a linked data folder must be unlinked, never emptied")
	}
}

func TestResetReportsARestartThatFailed(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running"}}, ensureErr: errors.New("no port")}
	e := dataEnv(t, fp)
	id, dir := dataProject(t, e, "rust")
	put(t, dir, "storage/app/database.sqlite", "DB")
	code, out := call(t, e.host, "POST", "/projects/"+id+"/preview-data/reset", nil)
	if code != 200 || out["restarted"] != false || out["restartError"] != "no port" || out["backup"] == nil {
		t.Fatalf("%d %v", code, out)
	}
}

func TestAgentGetsTheSeedNoteOnlyForAProjectWithAPreviewDatabase(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	gid, _ := dataProject(t, e, "gotempl")
	lid, ldir := dataProject(t, e, "go")
	if err := os.WriteFile(filepath.Join(ldir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rid, _ := dataProject(t, e, "rust")
	mid, _ := dataProject(t, e, "mini")
	for _, tc := range []struct {
		pid  string
		want string // seed snippet, or empty when no note
	}{{gid, "internal/seed"}, {lid, "database/seeders (Go)"}, {rid, "database/seeders and the preset"}, {mid, ""}} {
		_, s := call(t, e.host, "POST", "/projects/"+tc.pid+"/agent/sessions", nil)
		sid := s["session"].(map[string]any)["id"].(string)
		before := len(e.agent.prompts)
		if code, out := prompt(t, e, tc.pid, sid, "hello"); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		got := e.agent.prompts[before]
		if has := strings.Contains(got, "Reset preview data"); has != (tc.want != "") {
			t.Fatalf("note in the prompt = %v, want %q: %q", has, tc.want, got)
		}
		if tc.want == "" {
			continue
		}
		if !strings.Contains(got, tc.want) || !strings.Contains(got, "never hardcode") {
			t.Fatalf("the note names the seed source %q: %q", tc.want, got)
		}
		if tc.want == "database/seeders (Go)" && strings.Contains(got, "internal/seed") {
			t.Fatalf("root-main Go note still names internal/seed: %q", got)
		}
		if tc.want == "internal/seed" && strings.Contains(got, "database/seeders (Go)") {
			t.Fatalf("templ note names the laravel-starter seed: %q", got)
		}
	}
}

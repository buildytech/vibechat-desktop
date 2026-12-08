package host

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/gitacct"
	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

const fakeToken = "ghp_FAKEtoken1234567890abcdef"

// fakeForge is a GitHub-like API over httptest with repositories as bare folders (file://).
func fakeForge(t *testing.T) (api *httptest.Server, web string) {
	t.Helper()
	root := t.TempDir()
	web = "file://" + root + "/"
	var mu sync.Mutex
	api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fakeToken {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/user":
			w.Header().Set("X-OAuth-Scopes", "repo, workflow")
			_, _ = w.Write([]byte(`{"id":42,"login":"octo","name":"Octo Cat"}`))
		case r.Method == "GET" && r.URL.Path == "/user/repos":
			_, _ = w.Write([]byte(`[{"full_name":"octo-org/site","clone_url":"x","private":true,"default_branch":"main","owner":{"login":"octo-org"},"permissions":{"push":true}}]`))
		case r.Method == "POST" && r.URL.Path == "/user/repos":
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			defer mu.Unlock()
			dir := filepath.Join(root, "octo", body.Name+".git")
			if out, err := exec.Command("git", "init", "-q", "--bare", dir).CombinedOutput(); err != nil {
				t.Errorf("%v %s", err, out)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": "octo/" + body.Name, "clone_url": web + "octo/" + body.Name + ".git", "private": true, "owner": map[string]any{"login": "octo"}})
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(api.Close)
	old := newGitProvider
	newGitProvider = func(kind, base string) (*gitacct.Provider, error) {
		p, err := gitacct.New(kind, base)
		if err != nil {
			return nil, err
		}
		return p.WithEndpoints(api.URL, web), nil
	}
	t.Cleanup(func() { newGitProvider = old })
	return api, web
}

func gitHost(t *testing.T) (*Host, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(dir, "p1")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(proj, "main.go"), []byte("package main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(proj, ".env"), []byte("SECRET=1\n"), 0o644)
	if err := gitx.InitCommit(t.Context(), proj, "init"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(store.Project{ID: "p1", Name: "p1", Path: proj, CreatedAt: store.Now(), UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	var lmu sync.Mutex
	h := New(Options{Seam: pinnedSeam(t), Version: "test", Store: st, Git: &GitOptions{Dir: filepath.Join(dir, "git")},
		Log: func(s string) { lmu.Lock(); logs.WriteString(s + "\n"); lmu.Unlock() }})
	return h, dir, &logs
}

func rawCall(t *testing.T, h *Host, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, "/runtime/v1"+path, strings.NewReader(body))
	req.Header.Set("content-type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestGitAccountsAndProjectFlow(t *testing.T) {
	fakeForge(t)
	h, dir, logs := gitHost(t)
	var answers strings.Builder
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		code, raw := rawCall(t, h, method, path, body)
		answers.WriteString(raw)
		if code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(raw), &out)
		return out
	}
	out := call("GET", "/git/accounts", "", 200)
	if out["available"] != true || len(out["providers"].([]any)) != 3 {
		t.Fatalf("accounts: %v", out)
	}
	call("POST", "/git/accounts", `{"provider":"github","token":"ghp_wrongtoken_000000"}`, 400)
	call("POST", "/git/accounts", `{"provider":"nope","token":"ghp_wrongtoken_000000"}`, 400)
	out = call("POST", "/git/accounts", `{"provider":"github","token":"`+fakeToken+`"}`, 200)
	acc := out["account"].(map[string]any)
	if acc["login"] != "octo" || acc["token"] != "\u2022\u2022\u2022\u2022cdef" || len(acc["scopes"].([]any)) != 2 {
		t.Fatalf("account: %v", acc)
	}
	id := acc["id"].(string)
	repos := call("GET", "/git/accounts/"+id+"/repos", "", 200)["repos"].([]any)
	if len(repos) != 1 || repos[0].(map[string]any)["fullName"] != "octo-org/site" {
		t.Fatalf("repos: %v", repos)
	}
	repo := call("POST", "/git/accounts/"+id+"/repos", `{"name":"smoke"}`, 200)["repo"].(map[string]any)
	if repo["fullName"] != "octo/smoke" {
		t.Fatalf("repo: %v", repo)
	}
	// bind: only this provider's repositories
	call("POST", "/projects/p1/git", `{"account":"`+id+`","repo":"https://evil.example/octo/smoke","branch":"main"}`, 400)
	call("POST", "/projects/p1/git", `{"account":"`+id+`","repo":"octo/smoke","branch":"a..b"}`, 400)
	out = call("POST", "/projects/p1/git", `{"account":"`+id+`","repo":"octo/smoke","branch":"main"}`, 200)
	if b := out["binding"].(map[string]any); b["repo"] != "octo/smoke" {
		t.Fatalf("binding: %v", out)
	}
	if st := out["status"].(map[string]any); st["remoteExists"] != false || st["localChanged"] != true {
		t.Fatalf("status before push: %v", st)
	}
	out = call("POST", "/projects/p1/git/push", `{"message":"First push"}`, 200)
	push := out["push"].(map[string]any)
	if push["sha"] == "" || len(push["excluded"].([]any)) != 1 {
		t.Fatalf("push: %v", push)
	}
	if st := out["status"].(map[string]any); st["localChanged"] != false || st["remoteChanged"] != false {
		t.Fatalf("status after push: %v", st)
	}
	bare := filepath.Join(strings.TrimPrefix(fakeWeb(t, out), "file://"))
	if got, _ := exec.Command("git", "-C", bare, "log", "-1", "--format=%an <%ae>|%s", "main").Output(); strings.TrimSpace(string(got)) != "octo <42+octo@users.noreply.github.com>|First push" {
		t.Fatalf("pushed commit: %q", got)
	}
	if files, _ := exec.Command("git", "-C", bare, "ls-tree", "-r", "--name-only", "main").Output(); strings.Contains(string(files), ".env\n") {
		t.Fatalf(".env pushed: %s", files)
	}
	// a change in the repository, then pull
	clone := filepath.Join(t.TempDir(), "c")
	if o, err := exec.Command("git", "clone", "-q", "-b", "main", bare, clone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	_ = os.WriteFile(filepath.Join(clone, "README.md"), []byte("from the repo\n"), 0o644)
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=X", "-c", "user.email=x@example.invalid", "commit", "-q", "-m", "readme"}, {"push", "-q", "origin", "HEAD:main"}} {
		if o, err := exec.Command("git", append([]string{"-C", clone}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, o)
		}
	}
	if st := call("GET", "/projects/p1/git", "", 200)["status"].(map[string]any); st["remoteChanged"] != true {
		t.Fatalf("status with a newer branch: %v", st)
	}
	call("POST", "/projects/p1/git/push", `{}`, 409)
	out = call("POST", "/projects/p1/git/pull", `{}`, 200)
	if pull := out["pull"].(map[string]any); pull["files"] != float64(1) {
		t.Fatalf("pull: %v", pull)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "p1", "README.md")); string(b) != "from the repo\n" {
		t.Fatalf("README not pulled: %q", b)
	}
	// deploy needs sites
	call("POST", "/projects/p1/git/deploy", `{}`, 409)
	call("DELETE", "/git/accounts/"+id, "", 409)
	call("DELETE", "/projects/p1/git", "", 200)
	call("DELETE", "/git/accounts/"+id, "", 200)

	// the token is nowhere: answers, logs, files of the git folder, the project's repository config
	if strings.Contains(answers.String(), fakeToken) || strings.Contains(logs.String(), fakeToken) {
		t.Fatal("token in an answer or a log")
	}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || info.Size() > 1<<20 {
			return nil
		}
		b, _ := os.ReadFile(p)
		if bytes.Contains(b, []byte(fakeToken)) {
			t.Errorf("token in %s", p)
		}
		return nil
	})
}

// fakeWeb answers the bare folder of the bound repository from an answer.
func fakeWeb(t *testing.T, out map[string]any) string {
	t.Helper()
	return out["binding"].(map[string]any)["url"].(string)
}

func TestGitOffWithoutOptions(t *testing.T) {
	h, _ := sitesHost(t)
	code, raw := rawCall(t, h, "GET", "/git/accounts", "")
	if code != 200 || !strings.Contains(raw, `"available":false`) {
		t.Fatalf("%d %s", code, raw)
	}
	if code, _ := rawCall(t, h, "POST", "/git/accounts", `{"provider":"github","token":"x1234567890"}`); code != 409 {
		t.Fatalf("add without git: %d", code)
	}
}

package gitacct

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoURL(t *testing.T) {
	gh, _ := New(GitHub, "")
	for in, want := range map[string]string{
		"octo/site": "https://github.com/octo/site.git", "https://github.com/octo/site": "https://github.com/octo/site.git",
		"https://github.com/octo/site.git": "https://github.com/octo/site.git", "https://GitHub.com/octo/site/": "https://github.com/octo/site.git",
	} {
		if got, _, err := gh.RepoURL(in); err != nil || got != want {
			t.Errorf("%q -> %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "octo", "https://gitlab.com/octo/site", "http://github.com/octo/site", "https://u:p@github.com/octo/site",
		"octo/../x", "a/b/c", "https://github.com.evil.example/octo/site", "-x/y"} {
		if _, _, err := gh.RepoURL(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	gl, err := New(GitLab, "https://git.example.org/gitlab/")
	if err != nil {
		t.Fatal(err)
	}
	if got, full, err := gl.RepoURL("https://git.example.org/gitlab/grp/sub/site"); err != nil || got != "https://git.example.org/gitlab/grp/sub/site.git" || full != "grp/sub/site" {
		t.Errorf("gitlab: %q %q %v", got, full, err)
	}
	if _, err := New(GitLab, "http://git.example.org"); err == nil {
		t.Error("http GitLab accepted")
	}
	gv, _ := New(GitVerse, "")
	if gv.GitPrefix() != "https://gitverse.ru/" {
		t.Error(gv.GitPrefix())
	}
}

func TestHeader(t *testing.T) {
	gh, _ := New(GitHub, "")
	h := gh.Header("tok12345")
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Authorization: Basic "))
	if string(raw) != "x-access-token:tok12345" {
		t.Fatal(h)
	}
	gl, _ := New(GitLab, "")
	raw, _ = base64.StdEncoding.DecodeString(strings.TrimPrefix(gl.Header("tok12345"), "Authorization: Basic "))
	if string(raw) != "oauth2:tok12345" {
		t.Fatal(string(raw))
	}
}

func TestGitVerseWhoamiFallsBackToTheRepoList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.gitverse.object+json;version=1" {
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/user":
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":{"code":"FORBIDDEN","message":"Access denied"}}`))
		case "/user/repos":
			_, _ = w.Write([]byte(`[{"full_name":"org/a","private":true,"owner":{"login":"org"}}]`))
		}
	}))
	defer srv.Close()
	p, _ := New(GitVerse, "")
	p = p.WithEndpoints(srv.URL, "https://gitverse.ru/")
	id, err := p.Whoami(t.Context(), "token-123456")
	if err != nil || id.Login != "" || !strings.Contains(id.Note, "1 repositories") {
		t.Fatalf("%+v %v", id, err)
	}
}

func TestErrorsDoNotCarryTheToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	}))
	defer srv.Close()
	p, _ := New(GitHub, "")
	p = p.WithEndpoints(srv.URL, "https://github.com/")
	_, err := p.Whoami(t.Context(), "SECRET-token-xyz")
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatal(err)
	}
}

func TestVaultSealsTokens(t *testing.T) {
	dir := t.TempDir()
	v, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, err := v.Put(Account{ID: NewID(), Provider: GitHub, Login: "octo"}, "ghp_SECRETvalue_123456")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "SECRETvalue") {
		t.Fatal("token in clear")
	}
	if st, _ := os.Stat(filepath.Join(dir, "accounts.json")); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	v2, _ := Open(dir)
	_, tok, err := v2.Token(a.ID)
	if err != nil || tok != "ghp_SECRETvalue_123456" {
		t.Fatalf("%q %v", tok, err)
	}
	if pub := a.Public(); pub["token"] != "\u2022\u2022\u2022\u20223456" || pub["sealed"] != nil {
		t.Fatalf("%v", pub)
	}
	// another key cannot open it
	_ = os.Remove(filepath.Join(dir, "vault.key"))
	v3, _ := Open(dir)
	if _, _, err := v3.Token(a.ID); err == nil {
		t.Fatal("opened with another key")
	}
}

func TestVaultWithAGivenKey(t *testing.T) {
	dir := t.TempDir()
	key := strings.Repeat("ab", 32)
	v, err := OpenWithKey(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := v.Put(Account{ID: NewID(), Provider: GitHub}, "tok-123456789")
	if _, err := os.Stat(filepath.Join(dir, "vault.key")); err == nil {
		t.Fatal("a key file was written although a key was given")
	}
	v2, _ := OpenWithKey(dir, key)
	if _, tok, err := v2.Token(a.ID); err != nil || tok != "tok-123456789" {
		t.Fatal(tok, err)
	}
	if _, err := OpenWithKey(dir, "short"); err == nil {
		t.Fatal("bad key accepted")
	}
}

func TestGitHubNoReplyKeepsLargeIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "repo")
		_, _ = w.Write([]byte(`{"id":103308700,"login":"octo","name":"Octo"}`))
	}))
	defer srv.Close()
	p, _ := New(GitHub, "")
	p = p.WithEndpoints(srv.URL, "https://github.com/")
	id, err := p.Whoami(t.Context(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.NoReplyEmail(id.Login, id.UserID); got != "103308700+octo@users.noreply.github.com" {
		t.Fatalf("no-reply %q", got)
	}
}

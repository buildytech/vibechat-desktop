package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
	"github.com/buildytech/vibechat-desktop/server/internal/gitacct"
	"github.com/buildytech/vibechat-desktop/server/internal/gitsync"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// GitOptions turn on git accounts and repository binding (ADR 0021): Dir keeps the sealed accounts, their key and
// the projects' bindings (vibechat-server: <data>/git).
type GitOptions struct {
	Dir string
	// Key is the vault key in hex (the VIBECHAT_GITVAULT_KEY credential); "" = Dir/vault.key.
	Key string
}

// gitBinding is a project's repository.
type gitBinding struct {
	Account     string    `json:"account"`
	Provider    string    `json:"provider"`
	Repo        string    `json:"repo"`
	URL         string    `json:"url"`
	WebURL      string    `json:"webUrl,omitempty"`
	Branch      string    `json:"branch"`
	Synced      string    `json:"synced,omitempty"`
	AuthorName  string    `json:"authorName,omitempty"`
	AuthorEmail string    `json:"authorEmail,omitempty"`
	BoundAt     time.Time `json:"boundAt"`
	LastAction  string    `json:"lastAction,omitempty"` // push | pull | deploy
	LastAt      time.Time `json:"lastAt,omitempty"`
	LastError   string    `json:"lastError,omitempty"`
}

type gitState struct {
	vault *gitacct.Vault
	mu    sync.Mutex // the bindings file
	busy  map[string]string
	err   string
}

func (h *Host) registerGit() {
	h.git.busy = map[string]string{}
	if h.opts.Git != nil {
		v, err := gitacct.OpenWithKey(h.opts.Git.Dir, h.opts.Git.Key)
		if err != nil {
			h.git.err = "Git accounts are off: " + err.Error()
			h.logf("git: %v", err)
		} else {
			h.git.vault = v
		}
	}
	h.router.Handle("GET /git/accounts", h.gitAccounts)
	h.router.Handle("POST /git/accounts", h.addGitAccount)
	h.router.Handle("POST /git/accounts/:account/check", h.checkGitAccount)
	h.router.Handle("DELETE /git/accounts/:account", h.deleteGitAccount)
	h.router.Handle("GET /git/accounts/:account/repos", h.gitRepos)
	h.router.Handle("POST /git/accounts/:account/repos", h.createGitRepo)
	h.router.Handle("GET /projects/:id/git", h.projectGit)
	h.router.Handle("POST /projects/:id/git", h.bindGit)
	h.router.Handle("DELETE /projects/:id/git", h.unbindGit)
	h.router.Handle("POST /projects/:id/git/push", h.pushGit)
	h.router.Handle("POST /projects/:id/git/pull", h.pullGit)
	h.router.Handle("POST /projects/:id/git/deploy", h.deployGit)
}

func (h *Host) gitOff(w http.ResponseWriter) bool {
	if h.git.vault != nil {
		return false
	}
	msg := h.git.err
	if msg == "" {
		msg = "Git accounts are not available on this host"
	}
	WriteError(w, http.StatusConflict, msg)
	return true
}

var gitProviders = []map[string]any{
	{"id": gitacct.GitHub, "label": "GitHub", "tokenUrl": "https://github.com/settings/personal-access-tokens/new",
		"tokenHelp": "A fine-grained token with Contents: read and write (and Administration: write to create repositories), or a classic token with the repo scope."},
	{"id": gitacct.GitVerse, "label": "GitVerse", "tokenUrl": "https://gitverse.ru/settings/tokens",
		"tokenHelp": "A GitVerse access token with repository rights; one token covers your personal and organisation repositories."},
	{"id": gitacct.GitLab, "label": "GitLab", "baseUrl": true, "tokenUrl": "https://gitlab.com/-/user_settings/personal_access_tokens",
		"tokenHelp": "A personal access token with api (or read_api + write_repository) scope; self-hosted: enter the instance address."},
}

// newGitProvider makes a provider (a test points it at a fake API).
var newGitProvider = gitacct.New

func (h *Host) gitAccountsAnswer() map[string]any {
	out := map[string]any{"available": h.git.vault != nil, "providers": gitProviders, "accounts": []any{}}
	if h.git.vault == nil {
		out["reason"] = h.git.err
		return out
	}
	list, err := h.git.vault.List()
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	acc := make([]any, 0, len(list))
	for _, a := range list {
		acc = append(acc, a.Public())
	}
	out["accounts"] = acc
	return out
}

func (h *Host) gitAccounts(w http.ResponseWriter, r *http.Request, _ Params) {
	WriteJSON(w, http.StatusOK, h.gitAccountsAnswer())
}

func applyIdentity(a *gitacct.Account, id gitacct.Identity) {
	if id.Login != "" || a.Login == "" {
		a.Login, a.Name, a.UserID = id.Login, id.Name, id.UserID
	}
	a.Scopes, a.ExpiresAt, a.Note = id.Scopes, id.ExpiresAt, id.Note
	a.CheckedAt, a.CheckErr = time.Now().UTC(), ""
}

func (h *Host) addGitAccount(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.gitOff(w) {
		return
	}
	var body struct {
		Provider string `json:"provider"`
		BaseURL  string `json:"baseUrl"`
		Token    string `json:"token"`
	}
	if err := readJSON(r, 16<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Send { provider, token }")
		return
	}
	token := strings.TrimSpace(body.Token)
	if err := gitacct.CheckToken(token); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	prov, err := newGitProvider(body.Provider, body.BaseURL)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	id, err := prov.Whoami(ctx, token)
	if err != nil {
		writeProviderError(w, http.StatusBadRequest, "The token was not saved: "+err.Error(), prov, err)
		return
	}
	a := gitacct.Account{ID: gitacct.NewID(), Provider: prov.Kind, BaseURL: prov.BaseURL, CreatedAt: time.Now().UTC()}
	applyIdentity(&a, id)
	if a, err = h.git.vault.Put(a, token); err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not save the account: "+err.Error())
		return
	}
	h.logf("git: account %s added (%s %s)", a.ID, prov.Label(), a.Login)
	out := h.gitAccountsAnswer()
	out["account"] = a.Public()
	WriteJSON(w, http.StatusOK, out)
}

// gitAccount answers the account, its provider and token (never sent anywhere but the provider).
func (h *Host) gitAccount(id string) (gitacct.Account, *gitacct.Provider, string, error) {
	a, token, err := h.git.vault.Token(id)
	if err != nil {
		return a, nil, "", err
	}
	prov, err := newGitProvider(a.Provider, a.BaseURL)
	return a, prov, token, err
}

func (h *Host) accountOrFail(w http.ResponseWriter, id string) (gitacct.Account, *gitacct.Provider, string, bool) {
	a, prov, token, err := h.gitAccount(id)
	switch {
	case errors.Is(err, gitacct.ErrNotFound):
		WriteError(w, http.StatusNotFound, "No such git account")
		return a, nil, "", false
	case err != nil:
		WriteError(w, http.StatusConflict, err.Error())
		return a, nil, "", false
	}
	return a, prov, token, true
}

func (h *Host) checkGitAccount(w http.ResponseWriter, r *http.Request, prm Params) {
	if h.gitOff(w) {
		return
	}
	a, prov, token, ok := h.accountOrFail(w, prm["account"])
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	var checkErr error
	if id, err := prov.Whoami(ctx, token); err != nil {
		checkErr = err
		a.CheckedAt, a.CheckErr = time.Now().UTC(), err.Error()
	} else {
		applyIdentity(&a, id)
	}
	if _, err := h.git.vault.Put(a, ""); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := h.gitAccountsAnswer()
	out["account"] = a.Public()
	addEgressNeed(out, prov, checkErr)
	WriteJSON(w, http.StatusOK, out)
}

func (h *Host) deleteGitAccount(w http.ResponseWriter, r *http.Request, prm Params) {
	if h.gitOff(w) {
		return
	}
	id := prm["account"]
	if _, err := h.git.vault.Get(id); err != nil {
		WriteError(w, http.StatusNotFound, "No such git account")
		return
	}
	binds, _ := h.loadBindings()
	var used []string
	for pid, b := range binds {
		if b.Account == id {
			name := pid
			if p, err := h.opts.Store.Project(pid); err == nil {
				name = p.Name
			}
			used = append(used, name)
		}
	}
	if len(used) > 0 {
		WriteError(w, http.StatusConflict, "The account is used by: "+strings.Join(used, ", ")+". Unbind those projects first.")
		return
	}
	if err := h.git.vault.Delete(id); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.logf("git: account %s removed", id)
	WriteJSON(w, http.StatusOK, h.gitAccountsAnswer())
}

func (h *Host) gitRepos(w http.ResponseWriter, r *http.Request, prm Params) {
	if h.gitOff(w) {
		return
	}
	_, prov, token, ok := h.accountOrFail(w, prm["account"])
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	repos, err := prov.Repos(ctx, token)
	if err != nil {
		writeProviderError(w, http.StatusBadGateway, err.Error(), prov, err)
		return
	}
	if repos == nil {
		repos = []gitacct.Repo{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

func (h *Host) createGitRepo(w http.ResponseWriter, r *http.Request, prm Params) {
	if h.gitOff(w) {
		return
	}
	_, prov, token, ok := h.accountOrFail(w, prm["account"])
	if !ok {
		return
	}
	var body struct {
		Name    string `json:"name"`
		Private *bool  `json:"private"`
	}
	if err := readJSON(r, 8<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Send { name, private }")
		return
	}
	private := body.Private == nil || *body.Private
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	repo, err := prov.CreateRepo(ctx, token, strings.TrimSpace(body.Name), private)
	if err != nil {
		writeProviderError(w, http.StatusBadGateway, err.Error(), prov, err)
		return
	}
	h.logf("git: repository %s created on %s", repo.FullName, prov.Label())
	WriteJSON(w, http.StatusOK, map[string]any{"repo": repo})
}

// --- bindings ---

func (h *Host) bindingsFile() string { return filepath.Join(h.opts.Git.Dir, "projects.json") }

func (h *Host) loadBindings() (map[string]gitBinding, error) {
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	return h.loadBindingsLocked()
}

func (h *Host) loadBindingsLocked() (map[string]gitBinding, error) {
	out := map[string]gitBinding{}
	if h.opts.Git == nil {
		return out, nil
	}
	raw, err := privfile.Read(h.bindingsFile())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var f struct {
		Projects map[string]gitBinding `json:"projects"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return out, err
	}
	if f.Projects != nil {
		out = f.Projects
	}
	return out, nil
}

// updateBinding changes one binding (fn answers false to delete it).
func (h *Host) updateBinding(pid string, fn func(b *gitBinding) bool) error {
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	all, err := h.loadBindingsLocked()
	if err != nil {
		return err
	}
	b := all[pid]
	if fn(&b) {
		all[pid] = b
	} else {
		delete(all, pid)
	}
	raw, err := json.MarshalIndent(map[string]any{"projects": all}, "", "  ")
	if err != nil {
		return err
	}
	return privfile.Write(h.bindingsFile(), append(raw, '\n'))
}

// dropGit forgets a deleted project's binding.
func (h *Host) dropGit(pid string) {
	if h.git.vault == nil {
		return
	}
	_ = h.updateBinding(pid, func(*gitBinding) bool { return false })
}

func (h *Host) binding(pid string) (gitBinding, bool) {
	all, _ := h.loadBindings()
	b, ok := all[pid]
	return b, ok
}

func (h *Host) remoteOf(b gitBinding) (gitsync.Remote, *gitacct.Provider, gitacct.Account, error) {
	a, prov, token, err := h.gitAccount(b.Account)
	if errors.Is(err, gitacct.ErrNotFound) {
		return gitsync.Remote{}, nil, a, errors.New("the project's git account was removed: bind the project again")
	}
	if err != nil {
		return gitsync.Remote{}, nil, a, err
	}
	return gitsync.Remote{URL: b.URL, Prefix: prov.GitPrefix(), Header: prov.Header(token)}, prov, a, nil
}

func (h *Host) projectGitAnswer(ctx context.Context, p store.Project) map[string]any {
	out := map[string]any{"available": h.git.vault != nil, "binding": nil}
	if h.git.vault == nil {
		out["reason"] = h.git.err
		return out
	}
	h.git.mu.Lock()
	busy := h.git.busy[p.ID]
	h.git.mu.Unlock()
	if busy != "" {
		out["busy"] = busy
	}
	b, ok := h.binding(p.ID)
	if !ok {
		return out
	}
	bind := map[string]any{"account": b.Account, "provider": b.Provider, "repo": b.Repo, "url": b.URL, "branch": b.Branch,
		"authorName": b.AuthorName, "authorEmail": b.AuthorEmail, "boundAt": b.BoundAt}
	if b.WebURL != "" {
		bind["webUrl"] = b.WebURL
	}
	if b.LastAction != "" {
		bind["lastAction"], bind["lastAt"] = b.LastAction, b.LastAt
	}
	if b.LastError != "" {
		bind["lastError"] = b.LastError
	}
	if a, err := h.git.vault.Get(b.Account); err == nil {
		bind["accountLogin"] = a.Login
	}
	out["binding"] = bind
	status := map[string]any{"synced": b.Synced}
	if b.Synced != "" {
		if c, err := gitsync.CommitInfo(ctx, p.Path, b.Synced); err == nil {
			status["lastCommit"] = c
		}
	}
	if busy == "" {
		if changed, err := gitsync.LocalChanged(ctx, p.Path, b.Synced); err == nil {
			status["localChanged"] = changed
		}
		if rem, _, _, err := h.remoteOf(b); err != nil {
			status["error"] = err.Error()
		} else {
			rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			tip, err := gitsync.RemoteTip(rctx, p.Path, rem, b.Branch)
			cancel()
			if err != nil {
				status["error"] = err.Error()
			} else {
				status["remoteTip"] = tip
				status["remoteExists"] = tip != ""
				status["remoteChanged"] = tip != "" && tip != b.Synced
				status["foreign"] = tip != "" && b.Synced == ""
			}
		}
	}
	out["status"] = status
	return out
}

func (h *Host) projectGit(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, h.projectGitAnswer(r.Context(), p))
}

func (h *Host) bindGit(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok || h.gitOff(w) {
		return
	}
	var body struct {
		Account     string `json:"account"`
		Repo        string `json:"repo"`
		Branch      string `json:"branch"`
		AuthorName  string `json:"authorName"`
		AuthorEmail string `json:"authorEmail"`
	}
	if err := readJSON(r, 16<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Send { account, repo, branch }")
		return
	}
	a, prov, _, ok := h.accountOrFail(w, body.Account)
	if !ok {
		return
	}
	url, full, err := prov.RepoURL(body.Repo)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	branch := strings.TrimSpace(body.Branch)
	if branch == "" {
		branch = "main"
	}
	if err := gitsync.CheckBranch(branch); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	name, email := strings.TrimSpace(body.AuthorName), strings.TrimSpace(body.AuthorEmail)
	if strings.ContainsAny(name+email, "<>\n\r\x00") || len(name) > 100 || len(email) > 200 || (email != "" && !strings.Contains(email, "@")) {
		WriteError(w, http.StatusBadRequest, "The author is a name and an e-mail address")
		return
	}
	if h.gitBusy(p.ID) != "" {
		WriteError(w, http.StatusConflict, "A git action is running for this project")
		return
	}
	if _, err := gitsync.EnsureGitignore(p.Path); err != nil {
		h.logf("git: .gitignore of %s: %v", p.ID, err)
	}
	err = h.updateBinding(p.ID, func(b *gitBinding) bool {
		same := b.Account == a.ID && b.URL == url && b.Branch == branch
		synced := b.Synced
		if !same {
			synced = ""
		}
		*b = gitBinding{Account: a.ID, Provider: prov.Kind, Repo: full, URL: url, WebURL: strings.TrimSuffix(url, ".git"), Branch: branch,
			Synced: synced, AuthorName: name, AuthorEmail: email, BoundAt: time.Now().UTC()}
		return true
	})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.logf("git: project %s bound to %s %s (%s)", p.ID, prov.Label(), full, branch)
	WriteJSON(w, http.StatusOK, h.projectGitAnswer(r.Context(), p))
}

func (h *Host) unbindGit(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok || h.gitOff(w) {
		return
	}
	if h.gitBusy(p.ID) != "" {
		WriteError(w, http.StatusConflict, "A git action is running for this project")
		return
	}
	if err := h.updateBinding(p.ID, func(*gitBinding) bool { return false }); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, h.projectGitAnswer(r.Context(), p))
}

func (h *Host) gitBusy(pid string) string {
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	return h.git.busy[pid]
}

// gitLock marks a project busy with what; false when another action runs.
func (h *Host) gitLock(pid, what string) bool {
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	if h.git.busy[pid] != "" {
		return false
	}
	h.git.busy[pid] = what
	return true
}

func (h *Host) gitUnlock(pid string) {
	h.git.mu.Lock()
	delete(h.git.busy, pid)
	h.git.mu.Unlock()
}

// gitPrep loads what a push or pull needs, or writes the error.
func (h *Host) gitPrep(w http.ResponseWriter, p store.Project, what string) (gitBinding, gitsync.Remote, *gitacct.Provider, gitacct.Account, bool) {
	b, ok := h.binding(p.ID)
	if !ok {
		WriteError(w, http.StatusConflict, "Bind a repository first")
		return b, gitsync.Remote{}, nil, gitacct.Account{}, false
	}
	rem, prov, a, err := h.remoteOf(b)
	if err != nil {
		WriteError(w, http.StatusConflict, err.Error())
		return b, rem, nil, a, false
	}
	if h.siteBusy(p.ID) {
		WriteError(w, http.StatusConflict, "A publish is running: wait for it to finish")
		return b, rem, nil, a, false
	}
	if !h.gitLock(p.ID, what) {
		WriteError(w, http.StatusConflict, "A git action is running for this project")
		return b, rem, nil, a, false
	}
	return b, rem, prov, a, true
}

// gitFail records and writes a failed action. Divergence and refusals are 409, everything else 502.
func (h *Host) gitFail(w http.ResponseWriter, p store.Project, prov *gitacct.Provider, action string, err error) {
	msg := err.Error()
	_ = h.updateBinding(p.ID, func(b *gitBinding) bool {
		b.LastAction, b.LastAt, b.LastError = action, time.Now().UTC(), msg
		return b.URL != ""
	})
	h.logf("git: %s %s: %s", action, p.ID, msg)
	code := http.StatusBadGateway
	for _, e := range []error{gitsync.ErrForeign, gitsync.ErrRemoteAhead, gitsync.ErrLocalChanges, gitsync.ErrRewritten, gitsync.ErrNoBranch} {
		if errors.Is(err, e) {
			code = http.StatusConflict
		}
	}
	out := map[string]any{"error": msg}
	addEgressNeed(out, prov, err)
	WriteJSON(w, code, out)
}

func (h *Host) gitDone(p store.Project, action, synced string) {
	_ = h.updateBinding(p.ID, func(b *gitBinding) bool {
		b.LastAction, b.LastAt, b.LastError = action, time.Now().UTC(), ""
		if synced != "" {
			b.Synced = synced
		}
		return b.URL != ""
	})
}

func (h *Host) pushGit(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok || h.gitOff(w) {
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	_ = readJSON(r, 64<<10, &body)
	msg := strings.TrimSpace(body.Message)
	if len(msg) > 8000 || strings.ContainsRune(msg, 0) {
		WriteError(w, http.StatusBadRequest, "The commit message is too long")
		return
	}
	b, rem, prov, a, ok := h.gitPrep(w, p, "push")
	if !ok {
		return
	}
	author := gitsync.Author{Name: b.AuthorName, Email: b.AuthorEmail}
	if author.Name == "" {
		author.Name = a.Login
		if author.Name == "" {
			author.Name = "BuildY"
		}
	}
	if author.Email == "" {
		author.Email = prov.NoReplyEmail(a.Login, a.UserID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	res, err := gitsync.Push(ctx, p.Path, rem, b.Branch, b.Synced, msg, author)
	h.gitUnlock(p.ID)
	if err != nil {
		h.gitFail(w, p, prov, "push", err)
		return
	}
	h.gitDone(p, "push", res.SHA)
	h.logf("git: push %s to %s %s: %s (%d local-only files left out)", p.ID, b.Repo, b.Branch, short(res.SHA), len(res.Excluded))
	out := h.projectGitAnswer(r.Context(), p)
	out["push"] = res
	WriteJSON(w, http.StatusOK, out)
}

func short(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

// doPull pulls with the lock held by the caller.
func (h *Host) doPull(p store.Project, b gitBinding, rem gitsync.Remote, prov *gitacct.Provider) (gitsync.PullResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	return gitsync.Pull(ctx, p.Path, rem, b.Branch, b.Synced, prov.Label()+" "+b.Repo+" "+b.Branch)
}

func (h *Host) pullGit(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok || h.gitOff(w) {
		return
	}
	b, rem, prov, _, ok := h.gitPrep(w, p, "pull")
	if !ok {
		return
	}
	res, err := h.doPull(p, b, rem, prov)
	h.gitUnlock(p.ID)
	if err != nil {
		h.gitFail(w, p, prov, "pull", err)
		return
	}
	h.gitDone(p, "pull", res.SHA)
	h.logf("git: pull %s from %s %s: %s, %d files", p.ID, b.Repo, b.Branch, short(res.SHA), res.Files)
	out := h.projectGitAnswer(r.Context(), p)
	out["pull"] = res
	WriteJSON(w, http.StatusOK, out)
}

// deployGit pulls the branch, then starts the production Publish of ADR 0020 (202; poll GET domains).
func (h *Host) deployGit(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok || h.gitOff(w) {
		return
	}
	if h.opts.Sites == nil {
		WriteError(w, http.StatusConflict, "Publishing is not available on this host (no custom domains)")
		return
	}
	doms, _ := h.opts.Store.Domains()
	d, has := doms[p.ID]
	if why := h.publishBlocked(p, d, has); why != "" {
		WriteError(w, http.StatusConflict, why)
		return
	}
	b, rem, prov, _, ok := h.gitPrep(w, p, "deploy")
	if !ok {
		return
	}
	res, err := h.doPull(p, b, rem, prov)
	h.gitUnlock(p.ID)
	if err != nil {
		h.gitFail(w, p, prov, "deploy", fmt.Errorf("pull before deploy: %w", err))
		return
	}
	h.gitDone(p, "deploy", res.SHA)
	if code, msg := h.startPublish(p); code != 0 {
		WriteError(w, code, "Pulled "+short(res.SHA)+", but the publish did not start: "+msg)
		return
	}
	h.logf("git: deploy %s from %s %s at %s", p.ID, b.Repo, b.Branch, short(res.SHA))
	out := h.projectGitAnswer(r.Context(), p)
	out["pull"] = res
	out["site"] = h.domainsAnswer(r.Context(), p)["site"]
	WriteJSON(w, http.StatusAccepted, out)
}

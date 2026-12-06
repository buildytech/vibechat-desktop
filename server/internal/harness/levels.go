// Package harness is the agent harness of a project: the files that shape what a coding agent is told (AGENTS.md,
// CLAUDE.md, .cursor rules and skills, the brief, the host notes), each at one visibility level, and the mapping of
// that one source onto a runtime (the Cursor SDK reads the project's files itself; Pi gets skills and an appended
// system prompt). Nothing here touches git or HTTP: the host does that (server/internal/host/harness.go).
package harness

// Level is where a harness file lives and who sees it.
type Level string

const (
	// LevelRepo: committed in the project (the worktree, git, the ZIP export and the agent see it).
	LevelRepo Level = "repo"
	// LevelPrivate: in the project folder but gitignored by a host-managed block (the agent and the ZIP see it, git
	// does not). Handy for personal notes and rules.
	LevelPrivate Level = "private"
	// LevelSystem: never in the project; stored host-side per project and given to the agent by the host.
	LevelSystem Level = "system"
)

// LevelInfo says what a level means; the Studio shows it and a later level (a cursorignore-like "manual" folder: in
// the ZIP, hidden from git and the agent) is one more row here with Available false until the host serves it.
type LevelInfo struct {
	ID         Level `json:"id"`
	InWorktree bool  `json:"inWorktree"`
	InGit      bool  `json:"inGit"`
	InAgent    bool  `json:"inAgent"`
	InArchive  bool  `json:"inArchive"`
	Available  bool  `json:"available"`
}

// Levels is every level the host knows, in the order the Studio groups them.
var Levels = []LevelInfo{
	{ID: LevelRepo, InWorktree: true, InGit: true, InAgent: true, InArchive: true, Available: true},
	{ID: LevelPrivate, InWorktree: true, InGit: false, InAgent: true, InArchive: true, Available: true},
	{ID: LevelSystem, InWorktree: false, InGit: false, InAgent: true, InArchive: false, Available: true},
}

// ParseLevel answers a level the host serves.
func ParseLevel(s string) (Level, bool) {
	for _, l := range Levels {
		if string(l.ID) == s && l.Available {
			return l.ID, true
		}
	}
	return "", false
}

// InProject reports a level whose files sit in the project folder.
func (l Level) InProject() bool { return l == LevelRepo || l == LevelPrivate }

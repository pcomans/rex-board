package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/repos"
)

func (a *App) listRepos() []string { return repos.List(a.repos) }

// repoLabel is what a repo is called in Rex and the picker: its folder
// name, or its key when another repo in the picker has the same folder name.
func (a *App) repoLabel(repo string) string {
	n := 0
	for _, r := range a.listRepos() {
		if filepath.Base(r) == filepath.Base(repo) {
			n++
		}
	}
	if n > 1 {
		return a.repoKey(repo)
	}
	return filepath.Base(repo)
}

func (a *App) expandPath(p string) string { return repos.Expand(a.home, p) }

// isPath is true for what the user typed as a folder rather than a name.
func isPath(s string) bool {
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || strings.HasPrefix(s, ".")
}

// findRepo is the picker's repo with this path, key, or folder name (if
// only one has it).
func (a *App) findRepo(want string) (string, Status) {
	orig := want
	if strings.Contains(want, "/") || strings.HasPrefix(want, "~") {
		want = a.expandPath(want)
	}
	var named []string
	for _, r := range a.listRepos() {
		if r == want || a.repoKey(r) == want {
			return r, Status{}
		}
		if filepath.Base(r) == want {
			named = append(named, r)
		}
	}
	switch {
	case len(named) == 1:
		return named[0], Status{}
	case len(named) > 1:
		var keys []string
		for _, r := range named {
			keys = append(keys, a.repoKey(r))
		}
		return "", refuse("more than one repo is named '%s'; use its key: %s", orig, strings.Join(keys, ", "))
	}
	return "", refuse("no repo '%s' in the picker (see 'rex-board repo ls'); add it with: rex-board repo add PATH", orig)
}

// addRepo adds a folder's repo to the picker and returns the repo's main
// checkout.
func (a *App) addRepo(folder string) (string, Status) {
	dir := a.expandPath(folder)
	if !isDir(dir) {
		return "", refuse("%s isn't a folder", folder)
	}
	repo, ok := git.RepoOf(dir)
	if !ok {
		return "", refuse("%s isn't inside a git repo", folder)
	}
	if !git.HasOrigin(repo) {
		warnf("rex-board: warning: %s has no 'origin' remote, so New Workspace can't fetch it", filepath.Base(repo))
	}
	known := false
	for _, r := range a.listRepos() {
		if r == repo {
			known = true
		}
	}
	if !known {
		if err := appendLine(a.repos, repo); err != nil {
			return "", failure(err)
		}
		warnf("Added %s to the picker.", a.tilde(repo))
		a.startSpare(repo)
	}
	return repo, Status{}
}

// Repo is `rex-board repo add|rm|ls`.
func (a *App) Repo(args []string) Status {
	sub := "ls"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "add":
		if len(args) == 0 {
			return refuse("usage: rex-board repo add PATH...")
		}
		for _, p := range args {
			if _, st := a.addRepo(p); st.Failed() {
				return st
			}
		}
	case "rm", "remove":
		if len(args) != 1 {
			return refuse("usage: rex-board repo rm KEY|NAME|PATH")
		}
		target, st := a.findRepo(args[0])
		if st.Failed() {
			return st
		}
		if st := a.removeSpare(target); st.Failed() {
			return st
		}
		var keep strings.Builder
		for _, r := range a.listRepos() {
			if r != target {
				keep.WriteString(r + "\n")
			}
		}
		if keep.Len() == 0 {
			keep.WriteString("\n")
		}
		if err := records.WriteFile(a.repos, []byte(keep.String())); err != nil {
			return failure(err)
		}
		infof("Removed %s from the picker.", args[0])
	case "ls", "list":
		for _, r := range a.listRepos() {
			fmt.Printf("%-32s %s\n", a.repoKey(r), a.tilde(r))
		}
	default:
		return refuse("unknown repo command '%s' (add, rm, ls)", sub)
	}
	return Status{}
}

// pickRepo asks for a repo: from the picker, or a folder typed or pasted
// into it. A pasted PR URL comes back as "pr:URL".
func (a *App) pickRepo() (string, Status) {
	list := a.listRepos()
	cwd := env("WS_CWD", "")
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if here, ok := git.RepoOf(cwd); ok {
		for i, r := range list {
			if r == here {
				list = append([]string{here}, append(list[:i:i], list[i+1:]...)...)
				break
			}
		}
	}
	if len(list) == 0 {
		warnf("No repos in the picker yet.")
		fmt.Fprint(os.Stderr, "Folder path of a repo to add: ")
		choice, ok := a.readLine()
		if !ok {
			return "", shown
		}
		if choice == "" {
			return "", refuse("no repo chosen")
		}
		return a.addRepo(choice)
	}
	msg := ""
	for {
		var in strings.Builder
		for _, r := range list {
			fmt.Fprintf(&in, "%-24s %s\t%s\n", a.repoLabel(r), a.tilde(r), r)
		}
		header := "New workspace: pick a repo, type a folder to add one, or paste a PR URL"
		if msg != "" {
			header = msg + "\n" + header
		}
		query, chosen, ok := fzfPick(header, in.String())
		if !ok {
			return "", refuse("cancelled")
		}
		// A pasted PR URL means "workspace from this PR"; New takes it from here.
		if repos.IsPRURL(query) {
			return "pr:" + query, Status{}
		}
		// A typed path always means "add this", even if it fuzzy-matches a repo.
		if isPath(query) {
			return a.addRepo(query)
		}
		if chosen != "" {
			return chosen, Status{}
		}
		msg = fmt.Sprintf("Nothing matches '%s'.", query)
	}
}

// AddRepoUI asks for a folder to add, defaulting to the focused pane's repo.
func (a *App) AddRepoUI() Status {
	cwd := env("WS_CWD", "")
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	here, _ := git.RepoOf(cwd)
	if here != "" {
		fmt.Printf("Folder path of a repo to add (Enter = %s): ", a.tilde(here))
	} else {
		fmt.Print("Folder path of a repo to add: ")
	}
	choice, ok := a.readLine()
	if !ok {
		return shown
	}
	if choice == "" {
		choice = here
	}
	if choice == "" {
		return refuse("no folder given")
	}
	if _, st := a.addRepo(choice); st.Failed() {
		return st
	}
	fmt.Println("\nRepos in the picker:")
	return a.Repo([]string{"ls"})
}

// repoForGitHub is the picker's repo whose origin is github.com/<owner>/<repo>.
func (a *App) repoForGitHub(owner, name string) (string, bool) {
	for _, r := range a.listRepos() {
		url, ok := git.OriginURL(r)
		if ok && repos.IsGitHubOrigin(url, owner, name) {
			return r, true
		}
	}
	return "", false
}

package exporter

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
)

func TestRemoteURLHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:token@example.com/r.git": "https://example.com/r.git",
		"https://example.com/r.git":            "https://example.com/r.git",
		"git@example.com:org/r.git":            "git@example.com:org/r.git",
	} {
		if got := withoutCredentials(in); got != want {
			t.Errorf("withoutCredentials(%q) = %q, want %q", in, got, want)
		}
	}
	for repoURL, msg := range map[string]string{
		"https://ghp_TOKEN@example.com/r.git":   `Get "https://ghp_TOKEN@example.com/r.git/info/refs": refused`,
		"https://u:Secr3t%zz@example.com/r.git": `parse "https://u:Secr3t%zz@example.com/r.git": invalid URL escape`,
	} {
		if got := redact(msg, repoURL); strings.Contains(got, "TOKEN") || strings.Contains(got, "Secr3t") {
			t.Errorf("redact left credentials in %q", got)
		}
	}
	for u, want := range map[string]bool{
		"/srv/repo":                 true,
		"file:///srv/repo":          true,
		"https://example.com/r.git": false,
		"git@example.com:org/r.git": false,
	} {
		if got := isLocal(u); got != want {
			t.Errorf("isLocal(%q) = %v, want %v", u, got, want)
		}
	}
}

// gitRepo runs git in dir (created if needed); tests skip without git.
func gitRepo(t *testing.T, dir string, cmds ...[]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	for _, args := range append([][]string{{"init", "-q", "-b", "master"}}, cmds...) {
		base := []string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "protocol.file.allow=always"}
		if out, err := exec.Command("git", append(base, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestRemoteCredentials(t *testing.T) {
	root := gitRepo(t, t.TempDir(), []string{"remote", "add", "origin", "https://old:OLDTOKEN@example.invalid/org/r.git"})
	cfg := config.Config{RepoRootDir: root, RepoRemoteName: "origin", RepoBranch: "master"}

	t.Run("another repository is refused without printing credentials", func(t *testing.T) {
		cfg.RepoURL = "https://u:NEWTOKEN@example.invalid/org/other.git"
		err := syncRepo(cfg, log)
		if util.ExitCode(err) != util.ErrorFailedCloning || !strings.Contains(err.Error(), "not equal") {
			t.Fatalf("got %v, want a remote mismatch (60)", err)
		}
		if strings.Contains(err.Error(), "NEWTOKEN") {
			t.Errorf("credentials printed: %v", err)
		}
	})

	t.Run("new credentials for the same repository replace the old ones", func(t *testing.T) {
		cfg.RepoURL = "https://u:NEWTOKEN@example.invalid/org/r.git"
		err := syncRepo(cfg, log) // fails fetching example.invalid, after the remote check
		if util.ExitCode(err) != util.ErrorFailedCloning || strings.Contains(err.Error(), "not equal") {
			t.Fatalf("got %v, want a fetch failure (60)", err)
		}
		if strings.Contains(err.Error(), "NEWTOKEN") {
			t.Errorf("credentials printed: %v", err)
		}
		gitConfig, _ := os.ReadFile(filepath.Join(root, ".git", "config"))
		if !strings.Contains(string(gitConfig), cfg.RepoURL) || strings.Contains(string(gitConfig), "OLDTOKEN") {
			t.Errorf("remote not updated:\n%s", gitConfig)
		}
	})
}

// Like git's protocol.file.allow=user: a remote repository can't pull in host repositories.
func TestLocalSubmodules(t *testing.T) {
	host := gitRepo(t, t.TempDir(), []string{"commit", "-q", "--allow-empty", "-m", "host"})
	root := gitRepo(t, t.TempDir(), []string{"submodule", "add", "-q", host, "host"}, []string{"commit", "-q", "-m", "sub"})
	repo, err := git.PlainOpen(root)
	if err != nil {
		t.Fatal(err)
	}
	workTree, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}

	err = updateSubmodules(workTree, config.Config{RepoURL: "https://example.invalid/r.git"}, nil)
	if err == nil || !strings.Contains(err.Error(), "local URL") {
		t.Errorf("remote repository: got %v, want the local submodule refused", err)
	}
	if err := updateSubmodules(workTree, config.Config{RepoURL: root}, nil); err != nil {
		t.Errorf("local repository: %v", err)
	}
}

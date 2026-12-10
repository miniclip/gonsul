package exporter

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
)

// syncRepo leaves cfg.RepoRootDir checked out at the remote's latest cfg.RepoBranch,
// cloning on the first run. Its errors never show --repo-url's credentials.
func syncRepo(cfg config.Config, log *util.Logger) error {
	if err := checkout(cfg, log); err != nil {
		return util.Errorf(util.ErrorFailedCloning, "REPO: %s", redact(err.Error(), cfg.RepoURL))
	}
	return nil
}

func checkout(cfg config.Config, log *util.Logger) error {
	var auth transport.AuthMethod
	if cfg.RepoSSHUser != "" && cfg.RepoSSHKey != "" {
		keys, err := ssh.NewPublicKeysFromFile(cfg.RepoSSHUser, cfg.RepoSSHKey, "")
		if err != nil {
			return fmt.Errorf("loading SSH key: %w", err)
		}
		auth = keys
	}

	repo, err := git.PlainOpen(cfg.RepoRootDir)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		log.PrintDebug("REPO: cloning into " + cfg.RepoRootDir)
		repo, err = git.PlainClone(cfg.RepoRootDir, false, &git.CloneOptions{
			URL:        cfg.RepoURL,
			RemoteName: cfg.RepoRemoteName,
			Auth:       auth,
		})
	}
	if err != nil {
		return err
	}

	remote, err := repo.Remote(cfg.RepoRemoteName)
	if err != nil {
		return fmt.Errorf("remote %s: %w", cfg.RepoRemoteName, err)
	}
	urls := remote.Config().URLs
	if !slices.ContainsFunc(urls, func(u string) bool { return withoutCredentials(u) == withoutCredentials(cfg.RepoURL) }) {
		return fmt.Errorf("remote url is not equal to provided: %s", cfg.RepoURL)
	}
	if !slices.Contains(urls, cfg.RepoURL) { // credentials changed, e.g. a rotated token
		if err := setRemoteURL(repo, cfg.RepoRemoteName, cfg.RepoURL); err != nil {
			return fmt.Errorf("updating remote url: %w", err)
		}
	}

	log.PrintDebug("REPO: fetching " + cfg.RepoRemoteName)
	err = repo.Fetch(&git.FetchOptions{RemoteName: cfg.RepoRemoteName, Auth: auth, Force: true})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("fetching: %w", err)
	}

	log.PrintDebug("REPO: checking out: " + cfg.RepoBranch)
	workTree, err := repo.Worktree()
	if err != nil {
		return err
	}
	err = workTree.Checkout(&git.CheckoutOptions{
		Branch: plumbing.NewRemoteReferenceName(cfg.RepoRemoteName, cfg.RepoBranch),
		Force:  true,
	})
	if err != nil {
		return fmt.Errorf("checking out %s: %w", cfg.RepoBranch, err)
	}
	return updateSubmodules(workTree, cfg, auth)
}

// updateSubmodules checks out the submodules at their recorded commits; nested ones aren't
// fetched. Like git's protocol.file.allow=user, a remote repository can't pull in host
// repositories.
func updateSubmodules(workTree *git.Worktree, cfg config.Config, auth transport.AuthMethod) error {
	submodules, err := workTree.Submodules()
	if err != nil {
		return err
	}
	for _, sub := range submodules {
		u := sub.Config().URL
		if !strings.HasPrefix(u, "./") && !strings.HasPrefix(u, "../") {
			if isLocal(u) && !isLocal(cfg.RepoURL) {
				return fmt.Errorf("submodule %s: local URL %s in a remote repository", sub.Config().Name, u)
			}
		} else if err := refreshRelative(sub, u, cfg.RepoURL); err != nil {
			return fmt.Errorf("submodule %s: %w", sub.Config().Name, err)
		}
		err := sub.Update(&git.SubmoduleUpdateOptions{Init: true, RecurseSubmodules: git.NoRecurseSubmodules, Auth: auth})
		if err != nil {
			return fmt.Errorf("updating submodule %s: %w", sub.Config().Name, err)
		}
	}
	return nil
}

// refreshRelative points a relative submodule at the repository's current URL: go-git
// resolves it only when the submodule is first cloned, keeping that run's credentials.
func refreshRelative(sub *git.Submodule, rel, repoURL string) error {
	if err := sub.Init(); err != nil && !errors.Is(err, git.ErrSubmoduleAlreadyInitialized) {
		return err
	}
	repo, err := sub.Repository()
	if err != nil {
		return err
	}
	endpoint, err := transport.NewEndpoint(repoURL)
	if err != nil {
		return err
	}
	endpoint.Path = path.Join(endpoint.Path, rel)
	return setRemoteURL(repo, git.DefaultRemoteName, endpoint.String())
}

func setRemoteURL(repo *git.Repository, remote, url string) error {
	gitConfig, err := repo.Config()
	if err != nil {
		return err
	}
	gitConfig.Remotes[remote].URLs = []string{url}
	return repo.SetConfig(gitConfig)
}

func isLocal(u string) bool {
	endpoint, err := transport.NewEndpoint(u)
	return err == nil && endpoint.Protocol == "file"
}

// withoutCredentials drops user:token@ from URLs like https://user:token@host/repo.git.
func withoutCredentials(u string) string {
	if parsed, err := url.Parse(u); err == nil && parsed.User != nil {
		parsed.User = nil
		return parsed.String()
	}
	return u
}

// redact removes repoURL's user:token@ from s, even when repoURL doesn't parse.
func redact(s, repoURL string) string {
	_, rest, ok := strings.Cut(repoURL, "://")
	if !ok {
		return s
	}
	host, _, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(host, "@"); at >= 0 {
		return strings.ReplaceAll(s, host[:at+1], "")
	}
	return s
}

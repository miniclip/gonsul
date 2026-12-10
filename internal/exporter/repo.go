package exporter

import (
	"errors"
	"net/url"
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
// cloning on the first run.
func syncRepo(cfg config.Config, log *util.Logger) error {
	var auth transport.AuthMethod
	if cfg.RepoSSHUser != "" && cfg.RepoSSHKey != "" {
		keys, err := ssh.NewPublicKeysFromFile(cfg.RepoSSHUser, cfg.RepoSSHKey, "")
		if err != nil {
			return repoError("loading SSH key: %w", err)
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
		return repoError("%w", err)
	}

	remote, err := repo.Remote(cfg.RepoRemoteName)
	if err != nil {
		return repoError("remote %s: %w", cfg.RepoRemoteName, err)
	}
	urls := remote.Config().URLs
	if !slices.ContainsFunc(urls, func(u string) bool { return withoutCredentials(u) == withoutCredentials(cfg.RepoURL) }) {
		return repoError("remote url is not equal to provided: %s", withoutCredentials(cfg.RepoURL))
	}
	if !slices.Contains(urls, cfg.RepoURL) { // credentials changed, e.g. a rotated token
		gitConfig, err := repo.Config()
		if err == nil {
			gitConfig.Remotes[cfg.RepoRemoteName].URLs = []string{cfg.RepoURL}
			err = repo.SetConfig(gitConfig)
		}
		if err != nil {
			return repoError("updating remote url: %w", err)
		}
	}

	log.PrintDebug("REPO: fetching " + cfg.RepoRemoteName)
	err = repo.Fetch(&git.FetchOptions{RemoteName: cfg.RepoRemoteName, Auth: auth, Force: true})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return repoError("fetching: %w", err)
	}

	log.PrintDebug("REPO: checking out: " + cfg.RepoBranch)
	workTree, err := repo.Worktree()
	if err != nil {
		return repoError("%w", err)
	}
	err = workTree.Checkout(&git.CheckoutOptions{
		Branch: plumbing.NewRemoteReferenceName(cfg.RepoRemoteName, cfg.RepoBranch),
		Force:  true,
	})
	if err != nil {
		return repoError("checking out %s: %w", cfg.RepoBranch, err)
	}

	submodules, err := workTree.Submodules()
	for _, sub := range submodules {
		// Like git's protocol.file.allow=user: a remote repository can't pull in host repositories.
		u := sub.Config().URL
		if !strings.HasPrefix(u, "./") && !strings.HasPrefix(u, "../") && isLocal(u) && !isLocal(cfg.RepoURL) {
			return repoError("submodule %s: local URL %s in a remote repository", sub.Config().Name, u)
		}
	}
	if err == nil {
		err = submodules.Update(&git.SubmoduleUpdateOptions{Init: true, RecurseSubmodules: git.DefaultSubmoduleRecursionDepth, Auth: auth})
	}
	if err != nil {
		return repoError("updating submodules: %w", err)
	}
	return nil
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

func repoError(format string, args ...any) error {
	return util.Errorf(util.ErrorFailedCloning, "REPO: "+format, args...)
}

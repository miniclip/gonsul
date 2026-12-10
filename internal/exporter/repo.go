package exporter

import (
	"errors"
	"slices"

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
	if !slices.Contains(remote.Config().URLs, cfg.RepoURL) {
		return repoError("remote url is not equal to provided: %s", cfg.RepoURL)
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
	if err == nil {
		err = submodules.Update(&git.SubmoduleUpdateOptions{Init: true, RecurseSubmodules: git.DefaultSubmoduleRecursionDepth, Auth: auth})
	}
	if err != nil {
		return repoError("updating submodules: %w", err)
	}
	return nil
}

func repoError(format string, args ...any) error {
	return util.Errorf(util.ErrorFailedCloning, "REPO: "+format, args...)
}

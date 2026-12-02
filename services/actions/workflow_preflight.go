// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"fmt"
	"path"
	"strings"

	"gitea.dev/actionslib/pkg/model"
	actions_model "gitea.dev/models/actions"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// preflightSource is one workflow file read at a pinned commit.
type preflightSource struct {
	repoID    int64
	repo      *repo_model.Repository
	ownerName string
	repoName  string
	path      string
	commitSHA string
	content   []byte
}

func (s *preflightSource) nodeID() string {
	return fmt.Sprintf("%d@%s:%s", s.repoID, s.commitSHA, s.path)
}

// preflightGitLoader resolves reusable references through git, reusing the same permission
// rule as run-time expansion (CanReadWorkflowCrossRepo) so the preflight predicts what a
// real run could read. Every ref is resolved to a full commit SHA before graph keys are built,
// so a moving branch cannot mix new content into a report for a pinned root SHA.
type preflightGitLoader struct {
	rootRepo *repo_model.Repository
	// run only supplies the root-repo context used by CanReadWorkflowCrossRepo; it is never persisted.
	run *actions_model.ActionRun
}

func newPreflightGitLoader(rootRepo *repo_model.Repository) *preflightGitLoader {
	return &preflightGitLoader{
		rootRepo: rootRepo,
		run:      &actions_model.ActionRun{RepoID: rootRepo.ID},
	}
}

func (l *preflightGitLoader) LoadPreflightWorkflow(ctx context.Context, caller *preflightSource, ref *model.ReusableWorkflowUses) (*preflightSource, error) {
	if ref.IsLocal() {
		// `./` and `$/` resolve against the workflow file that contains the call, i.e. the caller's own repo and pinned commit.
		return l.readSource(ctx, caller.repo, caller.commitSHA, ref.Path)
	}

	unavailable := &preflightUnreadableError{owner: ref.Owner, repo: ref.Repo}
	target, err := repo_model.GetRepositoryByOwnerAndName(ctx, ref.Owner, ref.Repo)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, unavailable
	}
	if err != nil {
		return nil, fmt.Errorf("look up cross-repo workflow source %q: %w", ref.Owner+"/"+ref.Repo, err)
	}
	ok, err := access_model.CanReadWorkflowCrossRepo(ctx, target, l.run)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, unavailable
	}
	return l.readSource(ctx, target, ref.Ref, ref.Path)
}

func (l *preflightGitLoader) readSource(ctx context.Context, repo *repo_model.Repository, refOrSHA, workflowPath string) (*preflightSource, error) {
	source, err := readWorkflowFromRepo(ctx, repo, refOrSHA, workflowPath)
	if err != nil {
		return nil, err
	}
	return &preflightSource{
		repoID:    repo.ID,
		repo:      repo,
		ownerName: repo.OwnerName,
		repoName:  repo.Name,
		path:      workflowPath,
		commitSHA: source.commitSHA,
		content:   source.content,
	}, nil
}

// PreflightWorkflow resolves the reusable workflow call graph of workflowID at sha and returns
// the graph with bounded diagnostics. It is strictly read-only: no run, job or commit status is
// created, and no database write happens.
func PreflightWorkflow(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, workflowID, sha string) (*api.ActionWorkflowPreflight, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return nil, util.NewInvalidArgumentErrorf("sha query parameter is required")
	}

	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		return nil, util.NewInvalidArgumentErrorf("cannot resolve commit %q in %s: %v", sha, repo.FullName(), err)
	}
	rootSHA := commit.ID.String()

	folder, entries, err := actions_module.ListWorkflows(ctx, gitRepo, commit)
	if err != nil {
		return nil, fmt.Errorf("list workflows at commit %s: %w", rootSHA, err)
	}
	var entry *git.TreeEntry
	for _, candidate := range entries {
		if candidate.Name() == workflowID {
			entry = candidate
			break
		}
	}
	if entry == nil {
		return nil, util.NewNotExistErrorf("workflow %q not found at commit %s", workflowID, rootSHA)
	}
	content, err := actions_module.GetContentFromEntry(ctx, gitRepo, entry)
	if err != nil {
		return nil, fmt.Errorf("read workflow %s at %s: %w", workflowID, rootSHA, err)
	}

	rootPath := path.Join(folder, entry.Name())
	root := &preflightSource{
		repoID:    repo.ID,
		repo:      repo,
		ownerName: repo.OwnerName,
		repoName:  repo.Name,
		path:      rootPath,
		commitSHA: rootSHA,
		content:   content,
	}

	report := analyzePreflightGraph(ctx, root, newPreflightGitLoader(repo), DefaultPreflightOptions())
	report.SHA = rootSHA
	report.Workflow = rootPath
	return report, nil
}

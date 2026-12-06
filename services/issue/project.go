// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"slices"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	notify_service "gitea.dev/services/notify"
)

func AssignOrRemoveProjects(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, newProjectIDs []int64) error {
	var added, removed []int64
	err := db.WithTx(ctx, func(ctx context.Context) error {
		var err error
		added, removed, err = assignProjectsInTx(ctx, issue, doer, newProjectIDs)
		return err
	})
	if err != nil {
		return err
	}
	notify_service.IssueChangeProjects(ctx, doer, issue, added, removed)
	return nil
}

// AssignProjectsToIssues replaces the project set of every issue in one transaction.
// The per-issue WIP checks share the transaction and its project locks, so a batch that
// would overflow a limited default column is rejected as a whole instead of partially
// assigning the first issues.
func AssignProjectsToIssues(ctx context.Context, doer *user_model.User, issues []*issues_model.Issue, newProjectIDs []int64) error {
	type projectChange struct {
		issue             *issues_model.Issue
		addedProjectIDs   []int64
		removedProjectIDs []int64
	}
	changes := make([]projectChange, 0, len(issues))
	err := db.WithTx(ctx, func(ctx context.Context) error {
		for _, issue := range issues {
			added, removed, err := assignProjectsInTx(ctx, issue, doer, newProjectIDs)
			if err != nil {
				return err
			}
			changes = append(changes, projectChange{issue: issue, addedProjectIDs: added, removedProjectIDs: removed})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, change := range changes {
		notify_service.IssueChangeProjects(ctx, doer, change.issue, change.addedProjectIDs, change.removedProjectIDs)
	}
	return nil
}

// CheckProjectAssignmentWIP guards issue/PR creation, which inserts the new issue inside
// its own transaction and then assigns the projects directly.
func CheckProjectAssignmentWIP(ctx context.Context, issue *issues_model.Issue, newProjectIDs []int64) error {
	return checkNewProjectDefaultColumnsWIP(ctx, issue, newProjectIDs)
}

// assignProjectsInTx runs inside the caller's transaction: the WIP check and the
// project_issue inserts commit together.
func assignProjectsInTx(ctx context.Context, issue *issues_model.Issue, doer *user_model.User, newProjectIDs []int64) ([]int64, []int64, error) {
	if err := checkNewProjectDefaultColumnsWIP(ctx, issue, newProjectIDs); err != nil {
		return nil, nil, err
	}
	return issues_model.IssueAssignOrRemoveProject(ctx, issue, doer, newProjectIDs)
}

// checkNewProjectDefaultColumnsWIP checks the default column each newly added project
// lands in. Project locks are acquired in ascending project order so a batch touching
// several projects cannot deadlock against another batch in reverse order.
func checkNewProjectDefaultColumnsWIP(ctx context.Context, issue *issues_model.Issue, newProjectIDs []int64) error {
	oldProjectIDs, err := issue.ProjectIDs(ctx)
	if err != nil {
		return err
	}
	addedProjectIDs, _ := util.DiffSlice(oldProjectIDs, newProjectIDs)
	slices.Sort(addedProjectIDs)
	for _, projectID := range addedProjectIDs {
		project, err := project_model.GetProjectByID(ctx, projectID)
		if err != nil {
			return err
		}
		defaultColumn, err := project.MustDefaultColumn(ctx)
		if err != nil {
			return err
		}
		if err := project_model.CheckColumnWIPLimit(ctx, defaultColumn, []int64{issue.ID}); err != nil {
			return err
		}
	}
	return nil
}

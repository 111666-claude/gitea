// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"fmt"
	"strconv"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
)

// Watch mode values persisted as user settings. They mirror the watch menu
// ("all activity" / "participating and mentions" / "ignore"); an empty value
// means the user kept the instance-wide AUTO_WATCH_NEW_REPOS behavior.
const (
	UserWatchModeAll         = "all"
	UserWatchModeParticipate = "participate"
	UserWatchModeIgnore      = "ignore"
)

// IsValidUserWatchMode reports whether value is a persistable personal or
// per-organization default watch mode. The empty string is also valid and
// means "inherit" (instance default for the personal setting, personal
// default for an organization override).
func IsValidUserWatchMode(value string) bool {
	switch value {
	case "", UserWatchModeAll, UserWatchModeParticipate, UserWatchModeIgnore:
		return true
	}
	return false
}

func orgOverrideKey(orgID int64) string {
	return user_model.SettingsKeyDefaultWatchModeOrgPrefix + strconv.FormatInt(orgID, 10)
}

// GetPersonalDefaultWatchMode returns the user's personal default, empty when unset.
func GetPersonalDefaultWatchMode(ctx context.Context, userID int64) (string, error) {
	return user_model.GetUserSetting(ctx, userID, user_model.SettingsKeyDefaultWatchMode)
}

// GetOrgDefaultWatchMode returns the user's organization override, empty when
// unset or removed. Membership is not re-checked: the setting page only lists
// organizations the user is a member of, and stale overrides are simply
// ignored while the membership is gone.
func GetOrgDefaultWatchMode(ctx context.Context, userID, orgID int64) (string, error) {
	return user_model.GetUserSetting(ctx, userID, orgOverrideKey(orgID))
}

// SetOrgDefaultWatchMode stores or removes (when value is empty) the
// per-organization override for a user.
func SetOrgDefaultWatchMode(ctx context.Context, userID, orgID int64, value string) error {
	if !IsValidUserWatchMode(value) {
		return fmt.Errorf("SetOrgDefaultWatchMode: invalid watch mode %q", value)
	}
	key := orgOverrideKey(orgID)
	if value == "" {
		return user_model.DeleteUserSetting(ctx, userID, key)
	}
	return user_model.SetUserSetting(ctx, userID, key, value)
}

// resolveDefaultWatchMode resolves which mode applies when the user newly
// gains access to a repository. The returned mode is WatchModeNone when the
// user should not be subscribed (participating and mentions). The second
// return value is false when neither a personal default nor an organization
// override exists, in which case callers fall back to AUTO_WATCH_NEW_REPOS.
func resolveDefaultWatchMode(ctx context.Context, userID, repoOwnerID int64) (repo_model.WatchMode, bool, error) {
	personal, err := GetPersonalDefaultWatchMode(ctx, userID)
	if err != nil {
		return repo_model.WatchModeNone, false, fmt.Errorf("GetPersonalDefaultWatchMode: %w", err)
	}
	effective := personal
	owner, err := user_model.GetUserByID(ctx, repoOwnerID)
	if err != nil {
		return repo_model.WatchModeNone, false, fmt.Errorf("GetUserByID: %w", err)
	}
	if owner.IsOrganization() {
		override, err := GetOrgDefaultWatchMode(ctx, userID, repoOwnerID)
		if err != nil {
			return repo_model.WatchModeNone, false, fmt.Errorf("GetOrgDefaultWatchMode: %w", err)
		}
		if override != "" {
			effective = override
		}
	}
	if effective == "" {
		return repo_model.WatchModeNone, false, nil
	}
	switch effective {
	case UserWatchModeAll:
		return repo_model.WatchModeNormal, true, nil
	case UserWatchModeIgnore:
		return repo_model.WatchModeDont, true, nil
	default: // UserWatchModeParticipate: no watch row, mentions and participation still notify
		return repo_model.WatchModeNone, true, nil
	}
}

// ApplyDefaultWatch applies the user's default watch mode to a repository the
// user has just gained access to. It runs at most once per repository: any
// existing watch row is an explicit or previous choice and is never
// overwritten. Users without a personal default keep the historical
// AUTO_WATCH_NEW_REPOS behavior.
func ApplyDefaultWatch(ctx context.Context, user *user_model.User, repo *repo_model.Repository) error {
	if user_model.IsUserBlockedBy(ctx, user, repo.OwnerID) {
		return nil // a blocked user never gets a default subscription
	}
	watch, err := repo_model.GetWatch(ctx, user.ID, repo.ID)
	if err != nil {
		return fmt.Errorf("GetWatch: %w", err)
	}
	if watch.Mode != repo_model.WatchModeNone {
		return nil // an explicit or previously applied choice, never overwrite it
	}

	mode, configured, err := resolveDefaultWatchMode(ctx, user.ID, repo.OwnerID)
	if err != nil {
		return fmt.Errorf("resolveDefaultWatchMode: %w", err)
	}
	if !configured {
		if !setting.Service.AutoWatchNewRepos {
			return nil
		}
		mode = repo_model.WatchModeNormal
	}
	if mode == repo_model.WatchModeNone {
		return nil
	}
	opts := repo_model.WatchOptions{Mode: mode}
	if mode != repo_model.WatchModeDont {
		opts.WatchPullRequests, opts.WatchIssues, opts.WatchReleases = true, true, true
	}
	return repo_model.ApplyWatchOptions(ctx, watch, opts)
}

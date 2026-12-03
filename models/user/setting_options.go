// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

const (
	// SettingsKeyHiddenCommentTypes is the setting key for hidden comment types
	SettingsKeyHiddenCommentTypes = "issue.hidden_comment_types"
	// SettingsKeyDiffWhitespaceBehavior is the setting key for whitespace behavior of diff
	SettingsKeyDiffWhitespaceBehavior = "diff.whitespace_behaviour"
	// SettingsKeyShowOutdatedComments is the setting key whether or not to show outdated comments in PRs
	SettingsKeyShowOutdatedComments = "comment_code.show_outdated"

	// SignupIP is the IP address that the user signed up with
	SignupIP = "signup.ip"
	// SignupUserAgent is the user agent that the user signed up with
	SignupUserAgent = "signup.user_agent"

	SettingsKeyCodeViewShowFileTree = "code_view.show_file_tree"

	SettingsKeyEmailNotificationGiteaActions        = "email_notification.gitea_actions"
	SettingEmailNotificationGiteaActionsAll         = "all"
	SettingEmailNotificationGiteaActionsFailureOnly = "failure-only" // Default for actions email preference
	SettingEmailNotificationGiteaActionsDisabled    = "disabled"

	SettingsKeyActionsConfig = "actions.config"

	// SettingsKeyDefaultWatchMode is the user's personal default watch mode for repositories they newly gain access to.
	// Empty means the instance-wide AUTO_WATCH_NEW_REPOS behavior is kept.
	SettingsKeyDefaultWatchMode = "watch.default_mode"
	// SettingsKeyDefaultWatchModeOrgPrefix stores per-organization overrides, key suffix is the org ID.
	SettingsKeyDefaultWatchModeOrgPrefix = "watch.default_mode_org_"
)

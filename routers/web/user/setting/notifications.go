// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"

	"gitea.dev/models/organization"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/services/user"
)

const tplSettingsNotifications templates.TplName = "user/settings/notifications"

// OrgWatchDefault is one organization row with the user's override for the template
type OrgWatchDefault struct {
	Org       *organization.MinimalOrg
	WatchMode string
}

// Notifications render user's notifications settings
func Notifications(ctx *context.Context) {
	if !setting.Service.EnableNotifyMail {
		ctx.NotFound()
		return
	}

	ctx.Data["Title"] = ctx.Tr("notifications")
	ctx.Data["PageIsSettingsNotifications"] = true
	ctx.Data["EmailNotificationsPreference"] = ctx.Doer.EmailNotificationsPreference

	actionsEmailPref, err := user_model.GetUserSetting(ctx, ctx.Doer.ID, user_model.SettingsKeyEmailNotificationGiteaActions, user_model.SettingEmailNotificationGiteaActionsFailureOnly)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["ActionsEmailNotificationsPreference"] = actionsEmailPref

	personalWatchMode, err := repo_service.GetPersonalDefaultWatchMode(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if personalWatchMode == "" {
		personalWatchMode = "inherit"
	}
	ctx.Data["DefaultWatchMode"] = personalWatchMode

	orgs, err := organization.GetUserOrgsList(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	orgDefaults := make([]OrgWatchDefault, 0, len(orgs))
	for _, org := range orgs {
		mode, err := repo_service.GetOrgDefaultWatchMode(ctx, ctx.Doer.ID, org.ID)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return
		}
		if mode == "" {
			mode = "inherit"
		}
		orgDefaults = append(orgDefaults, OrgWatchDefault{Org: org, WatchMode: mode})
	}
	ctx.Data["OrgWatchDefaults"] = orgDefaults

	ctx.HTML(http.StatusOK, tplSettingsNotifications)
}

// NotificationsEmailPost set user's email notification preference
func NotificationsEmailPost(ctx *context.Context) {
	if !setting.Service.EnableNotifyMail {
		ctx.NotFound()
		return
	}

	preference := ctx.FormString("preference")
	if !(preference == user_model.EmailNotificationsEnabled ||
		preference == user_model.EmailNotificationsOnMention ||
		preference == user_model.EmailNotificationsDisabled ||
		preference == user_model.EmailNotificationsAndYourOwn) {
		ctx.Flash.Error(ctx.Tr("invalid_data", preference))
		ctx.Redirect(setting.AppSubURL + "/user/settings/notifications")
		return
	}
	opts := &user.UpdateOptions{
		EmailNotificationsPreference: optional.Some(preference),
	}
	if err := user.UpdateUser(ctx, ctx.Doer, opts); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.email_preference_set_success"))
	ctx.Redirect(setting.AppSubURL + "/user/settings/notifications")
}

// NotificationsActionsEmailPost set user's email notification preference on Gitea Actions
func NotificationsActionsEmailPost(ctx *context.Context) {
	if !setting.Actions.Enabled || unit.TypeActions.UnitGlobalDisabled() {
		ctx.NotFound()
		return
	}

	preference := ctx.FormString("preference")
	if !(preference == user_model.SettingEmailNotificationGiteaActionsAll ||
		preference == user_model.SettingEmailNotificationGiteaActionsDisabled ||
		preference == user_model.SettingEmailNotificationGiteaActionsFailureOnly) {
		ctx.Flash.Error(ctx.Tr("invalid_data", preference))
		ctx.Redirect(setting.AppSubURL + "/user/settings/notifications")
		return
	}
	if err := user_model.SetUserSetting(ctx, ctx.Doer.ID, user_model.SettingsKeyEmailNotificationGiteaActions, preference); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.email_preference_set_success"))
	ctx.Redirect(setting.AppSubURL + "/user/settings/notifications")
}

// NotificationsWatchDefaultPost sets the personal default watch mode for newly accessible repositories
func NotificationsWatchDefaultPost(ctx *context.Context) {
	form := web.GetForm[*forms.DefaultWatchModeForm](ctx)
	if ctx.Written() {
		return
	}
	mode := "" // inherit: fall back to the instance-wide AUTO_WATCH_NEW_REPOS behavior
	if form.Mode != "inherit" {
		mode = form.Mode
	}
	if err := user_model.SetUserSetting(ctx, ctx.Doer.ID, user_model.SettingsKeyDefaultWatchMode, mode); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.watch_default_set_success"))
	ctx.Redirect(setting.AppSubURL + "/user/settings/notifications")
}

// NotificationsOrgWatchDefaultPost sets or removes the per-organization override
func NotificationsOrgWatchDefaultPost(ctx *context.Context) {
	form := web.GetForm[*forms.OrgDefaultWatchModeForm](ctx)
	if ctx.Written() {
		return
	}
	isMember, err := organization.IsOrganizationMember(ctx, form.OrgID, ctx.Doer.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	if !isMember {
		ctx.NotFound()
		return
	}
	mode := "" // inherit: delete the override so the personal default applies again
	if form.Mode != "inherit" {
		mode = form.Mode
	}
	if err := repo_service.SetOrgDefaultWatchMode(ctx, ctx.Doer.ID, form.OrgID, mode); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.watch_default_set_success"))
	ctx.Redirect(setting.AppSubURL + "/user/settings/notifications")
}

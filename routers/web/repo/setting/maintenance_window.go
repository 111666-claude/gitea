// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"
	"strings"
	"time"

	git_model "gitea.dev/models/git"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/web"
	"gitea.dev/routers/web/repo"
	"gitea.dev/services/branchmaintenance"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
)

const tplMaintenanceWindows templates.TplName = "repo/settings/maintenance_windows"

const maintenanceTimeLayout = "2006-01-02T15:04"

type maintenanceWindowView struct {
	*git_model.BranchMaintenanceWindow
	AllowedUsers []*user_model.User
	StatusLabel  string
	StartInput   string
	EndInput     string
	AllowedNames string
}

type maintenanceEventView struct {
	*git_model.BranchMaintenanceWindowEvent
	BranchName  string
	ActorName   string
	ActionLabel string
}

// MaintenanceWindows renders the maintenance window management page for a repository.
func MaintenanceWindows(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("repo.settings.maintenance_windows.title")
	ctx.Data["PageIsSettingsBranches"] = true

	// Flip due windows so the page reflects the automatic recovery even before the cron runs.
	if _, err := branchmaintenance.ExpireDueWindows(ctx); err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	windows, err := branchmaintenance.ListWindows(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}

	views := make([]*maintenanceWindowView, 0, len(windows))
	for _, w := range windows {
		v := &maintenanceWindowView{
			BranchMaintenanceWindow: w,
			StatusLabel:             ctx.Locale.TrString("repo.settings.maintenance_windows.status_" + string(w.Status)),
			StartInput:              w.StartUnix.AsTime().Local().Format(maintenanceTimeLayout),
			EndInput:                w.EndUnix.AsTime().Local().Format(maintenanceTimeLayout),
		}
		names := make([]string, 0, len(w.AllowedUserIDs))
		for _, uid := range w.AllowedUserIDs {
			u, err := user_model.GetUserByID(ctx, uid)
			if err != nil {
				continue
			}
			v.AllowedUsers = append(v.AllowedUsers, u)
			names = append(names, u.Name)
		}
		v.AllowedNames = strings.Join(names, ", ")
		views = append(views, v)
	}
	ctx.Data["Windows"] = views

	events, err := branchmaintenance.ListEvents(ctx, ctx.Repo.Repository.ID, 50)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	userCache := make(map[int64]*user_model.User)
	windowByID := make(map[int64]*git_model.BranchMaintenanceWindow, len(windows))
	for _, w := range windows {
		windowByID[w.ID] = w
	}
	eventViews := make([]*maintenanceEventView, 0, len(events))
	for _, e := range events {
		ev := &maintenanceEventView{
			BranchMaintenanceWindowEvent: e,
			ActionLabel:                  ctx.Locale.TrString("repo.settings.maintenance_windows.action_" + string(e.Action)),
		}
		if w, ok := windowByID[e.WindowID]; ok {
			ev.BranchName = w.BranchName
		}
		if e.ActorID == 0 {
			ev.ActorName = ctx.Locale.TrString("repo.settings.maintenance_windows.system")
		} else if u, ok := userCache[e.ActorID]; ok {
			ev.ActorName = u.Name
		} else if u, err := user_model.GetUserByID(ctx, e.ActorID); err == nil {
			userCache[e.ActorID] = u
			ev.ActorName = u.Name
		} else {
			ev.ActorName = user_model.NewGhostUser().Name
		}
		eventViews = append(eventViews, ev)
	}
	ctx.Data["Events"] = eventViews

	repo.PrepareBranchList(ctx)
	if ctx.Written() {
		return
	}

	ctx.HTML(http.StatusOK, tplMaintenanceWindows)
}

// MaintenanceWindowStartPost creates or restarts the window of a branch.
func MaintenanceWindowStartPost(ctx *context.Context) {
	f := web.GetForm[*forms.MaintenanceWindowForm](ctx)
	end, err := parseMaintenanceFormTime(f.EndAt)
	if err != nil || end.IsZero() {
		maintenanceFlashRedirect(ctx, ctx.Locale.TrString("repo.settings.maintenance_windows.invalid_end_time"))
		return
	}
	start, _ := parseMaintenanceFormTime(f.StartAt)
	allowedUserIDs, err := resolveMaintenanceUsernames(ctx, f.AllowedUsers)
	if err != nil {
		maintenanceFlashRedirect(ctx, err.Error())
		return
	}

	w, err := branchmaintenance.StartWindow(ctx, ctx.Repo.Repository, ctx.Doer, branchmaintenance.WindowOptions{
		BranchName:     f.BranchName,
		Start:          start,
		End:            end,
		AllowedUserIDs: allowedUserIDs,
		Note:           f.Note,
	})
	if err != nil {
		maintenanceFlashRedirect(ctx, err.Error())
		return
	}

	ctx.Flash.Success(ctx.Tr("repo.settings.maintenance_windows.start_success", w.BranchName))
	ctx.Redirect(ctx.Repo.RepoLink + "/settings/branches/maintenance")
}

// MaintenanceWindowUpdatePost updates the mutable fields of an active window with a version condition.
func MaintenanceWindowUpdatePost(ctx *context.Context) {
	f := web.GetForm[*forms.MaintenanceWindowForm](ctx)
	end, err := parseMaintenanceFormTime(f.EndAt)
	if err != nil || end.IsZero() {
		maintenanceFlashRedirect(ctx, ctx.Locale.TrString("repo.settings.maintenance_windows.invalid_end_time"))
		return
	}
	allowedUserIDs, err := resolveMaintenanceUsernames(ctx, f.AllowedUsers)
	if err != nil {
		maintenanceFlashRedirect(ctx, err.Error())
		return
	}

	w, err := branchmaintenance.UpdateWindow(ctx, ctx.Repo.Repository, ctx.Doer, f.BranchName, branchmaintenance.UpdateWindowOptions{
		ExpectedVersion: f.Version,
		End:             end,
		AllowedUserIDs:  allowedUserIDs,
		Note:            f.Note,
	})
	if err != nil {
		maintenanceFlashRedirect(ctx, err.Error())
		return
	}

	ctx.Flash.Success(ctx.Tr("repo.settings.maintenance_windows.update_success", w.BranchName))
	ctx.Redirect(ctx.Repo.RepoLink + "/settings/branches/maintenance")
}

// MaintenanceWindowStopPost ends an active window early with a version condition.
func MaintenanceWindowStopPost(ctx *context.Context) {
	f := web.GetForm[*forms.MaintenanceWindowForm](ctx)
	w, err := branchmaintenance.StopWindow(ctx, ctx.Repo.Repository, ctx.Doer, f.BranchName, f.Version)
	if err != nil {
		maintenanceFlashRedirect(ctx, err.Error())
		return
	}

	ctx.Flash.Success(ctx.Tr("repo.settings.maintenance_windows.stop_success", w.BranchName))
	ctx.Redirect(ctx.Repo.RepoLink + "/settings/branches/maintenance")
}

func maintenanceFlashRedirect(ctx *context.Context, message string) {
	ctx.Flash.Error(message)
	ctx.Redirect(ctx.Repo.RepoLink + "/settings/branches/maintenance")
}

func parseMaintenanceFormTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	layouts := []string{
		"2006-01-02T15:04:05",
		maintenanceTimeLayout,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		time.RFC3339,
	}
	var lastErr error
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return t, nil
		} else {
			lastErr = err
		}
	}
	return time.Time{}, lastErr
}

func resolveMaintenanceUsernames(ctx *context.Context, raw string) ([]int64, error) {
	seen := make(map[int64]struct{})
	ids := make([]int64, 0)
	for name := range strings.SplitSeq(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		u, err := user_model.GetUserByName(ctx, name)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[u.ID]; ok {
			continue
		}
		seen[u.ID] = struct{}{}
		ids = append(ids, u.ID)
	}
	return ids, nil
}

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cron

import (
	"context"

	user_model "gitea.dev/models/user"
	release_service "gitea.dev/services/release"
)

func registerPublishScheduledReleasesTask() {
	RegisterTaskFatal("publish_scheduled_releases", &BaseConfig{
		Enabled:    true,
		RunAtStart: true, // publish schedules whose time passed while the instance was down
		Schedule:   "@every 1m",
	}, func(ctx context.Context, _ *user_model.User, _ *BaseConfig) error {
		return release_service.PublishDueScheduledReleases(ctx)
	})
}

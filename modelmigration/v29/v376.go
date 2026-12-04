// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v29

import (
	"context"

	"gitea.dev/modelmigration/base"

	"xorm.io/xorm"
)

// AddGPGKeyLoginSourceID records which authentication source manages a GPG key.
// Rows with the default value 0 are keys uploaded manually by the user.
func AddGPGKeyLoginSourceID(_ context.Context, x base.EngineMigration) error {
	type GPGKey struct {
		LoginSourceID int64 `xorm:"NOT NULL DEFAULT 0"`
	}
	_, err := x.SyncWithOptions(xorm.SyncOptions{
		IgnoreDropIndices: true,
		IgnoreConstrains:  true,
	}, new(GPGKey))
	return err
}

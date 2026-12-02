// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package nuget

import (
	"context"
	"errors"
	"fmt"

	db_model "gitea.dev/models/db"
	packages_model "gitea.dev/models/packages"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	notify_service "gitea.dev/services/notify"
	packages_service "gitea.dev/services/packages"
)

// ErrPackageVersionNotStaged is returned when a promotion targets a version that is not staged
var ErrPackageVersionNotStaged = errors.New("package version is not staged")

func promotionLockKey(ownerID int64, name, version string) string {
	return fmt.Sprintf("nuget-stage-promote-%d-%s-%s", ownerID, name, version)
}

// PromoteStagedPackageVersion turns a staged (internal) package version into a public one.
// A failed update leaves the staged version untouched and returns ErrPackageVersionNotStaged.
func PromoteStagedPackageVersion(ctx context.Context, doer *user_model.User, ownerID int64, name, version string) (*packages_model.PackageDescriptor, error) {
	var pd *packages_model.PackageDescriptor

	err := globallock.LockAndDo(ctx, promotionLockKey(ownerID, name, version), func(ctx context.Context) error {
		return db_model.WithTx(ctx, func(ctx context.Context) error {
			pv, err := packages_model.GetInternalVersionByNameAndVersion(ctx, ownerID, packages_model.TypeNuGet, name, version)
			if err != nil {
				if errors.Is(err, packages_model.ErrPackageNotExist) {
					// already promoted versions are public, they can no longer be staged
					if _, err := packages_model.GetVersionByNameAndVersion(ctx, ownerID, packages_model.TypeNuGet, name, version); err == nil {
						return ErrPackageVersionNotStaged
					}
				}
				return fmt.Errorf("PromoteStagedPackageVersion: %w", err)
			}

			affected, err := db_model.GetEngine(ctx).
				Where("id = ? AND is_internal = ?", pv.ID, true).
				Cols("is_internal").
				Update(&packages_model.PackageVersion{IsInternal: false})
			if err != nil {
				return fmt.Errorf("PromoteStagedPackageVersion: %w", err)
			}
			if affected == 0 {
				return ErrPackageVersionNotStaged
			}

			pv.IsInternal = false
			pd, err = packages_model.GetPackageDescriptor(ctx, pv)
			if err != nil {
				return fmt.Errorf("PromoteStagedPackageVersion: %w", err)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	notify_service.PackageCreate(ctx, doer, pd)
	log.Trace("Promoted staged NuGet package: %s %s", name, version)
	return pd, nil
}

// RemoveStagedPackageVersion deletes a staged (internal) package version and its files
func RemoveStagedPackageVersion(ctx context.Context, doer *user_model.User, ownerID int64, name, version string) error {
	pv, err := packages_model.GetInternalVersionByNameAndVersion(ctx, ownerID, packages_model.TypeNuGet, name, version)
	if err != nil {
		return err
	}
	return packages_service.RemovePackageVersion(ctx, doer, pv)
}

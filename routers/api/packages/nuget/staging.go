// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package nuget

import (
	"errors"
	"net/http"
	"strings"

	auth_model "gitea.dev/models/auth"
	packages_model "gitea.dev/models/packages"
	"gitea.dev/models/perm"
	user_model "gitea.dev/models/user"
	packages_module "gitea.dev/modules/packages"
	nuget_module "gitea.dev/modules/packages/nuget"
	"gitea.dev/routers/api/packages/helper"
	"gitea.dev/services/context"
	packages_service "gitea.dev/services/packages"
	nuget_service "gitea.dev/services/packages/nuget"
)

// ReqStagingAccess allows tokens holding the package staging scope, or full package write.
// A staging-only token is rejected by the normal publish routes because they require write:package.
func ReqStagingAccess(ctx *context.Context) {
	if scope, ok := user_model.GetDoerTokenScope(ctx.Doer); ok {
		hasScope, err := scope.HasAnyScope(auth_model.AccessTokenScopeWritePackageStage, auth_model.AccessTokenScopeWritePackage)
		if err != nil {
			ctx.HTTPError(http.StatusInternalServerError, "HasAnyScope", err.Error())
			return
		}
		if !hasScope {
			ctx.Resp.Header().Set("WWW-Authenticate", `Basic realm="Gitea Package API"`)
			ctx.HTTPError(http.StatusUnauthorized, "reqStagingAccess", "user should have package staging permission")
			return
		}
	}

	if ctx.Package.AccessMode < perm.AccessModeWrite {
		ctx.Resp.Header().Set("WWW-Authenticate", `Basic realm="Gitea Package API"`)
		ctx.HTTPError(http.StatusUnauthorized, "reqStagingAccess", "user should have write permission")
	}
}

// StagedPackage describes a staged package version
type StagedPackage struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// StagedPackageResponse is the metadata of a single staged package version.
// All URLs point at the staging endpoints, the public feed never serves staged versions.
type StagedPackageResponse struct {
	StagedLeafURL     string                    `json:"@id"`
	ID                string                    `json:"id"`
	Version           string                    `json:"version"`
	IsPrerelease      bool                      `json:"isPrerelease"`
	Authors           string                    `json:"authors"`
	Description       string                    `json:"description"`
	PackageContentURL string                    `json:"packageContent"`
	DependencyGroups  []*PackageDependencyGroup `json:"dependencyGroups"`
}

// StageUploadPackage stores an uploaded package as a private, not yet promoted version
func StageUploadPackage(ctx *context.Context) {
	np, buf, closables := processUploadedFile(ctx, nuget_module.DependencyPackage)
	defer func() {
		for _, c := range closables {
			c.Close()
		}
	}()
	if np == nil {
		return
	}

	pv, _, err := packages_service.CreatePackageAndAddFile(
		ctx,
		&packages_service.PackageCreationInfo{
			PackageInfo: packages_service.PackageInfo{
				Owner:       ctx.Package.Owner,
				PackageType: packages_model.TypeNuGet,
				Name:        np.ID,
				Version:     np.Version,
			},
			SemverCompatible: true,
			IsInternal:       true,
			Creator:          ctx.Doer,
			Metadata:         np.Metadata,
		},
		&packages_service.PackageFileCreationInfo{
			PackageFileInfo: packages_service.PackageFileInfo{
				Filename: strings.ToLower(np.ID + "." + np.Version + ".nupkg"),
			},
			Creator: ctx.Doer,
			Data:    buf,
			IsLead:  true,
		},
	)
	if err != nil {
		switch err {
		case packages_model.ErrDuplicatePackageVersion:
			apiError(ctx, http.StatusConflict, err)
		case packages_service.ErrQuotaTotalCount, packages_service.ErrQuotaTypeSize, packages_service.ErrQuotaTotalSize:
			apiError(ctx, http.StatusForbidden, err)
		default:
			apiError(ctx, http.StatusInternalServerError, err)
		}
		return
	}

	nuspecBuf, err := packages_module.CreateHashedBufferFromReaderWithSize(np.NuspecContent, np.NuspecContent.Len())
	if err != nil {
		apiError(ctx, http.StatusInternalServerError, err)
		return
	}
	defer nuspecBuf.Close()

	if _, err = packages_service.AddFileToPackageVersionInternal(
		ctx,
		pv,
		&packages_service.PackageFileCreationInfo{
			PackageFileInfo: packages_service.PackageFileInfo{
				Filename: strings.ToLower(np.ID + ".nuspec"),
			},
			Data: nuspecBuf,
		},
	); err != nil {
		switch err {
		case packages_service.ErrQuotaTotalCount, packages_service.ErrQuotaTypeSize, packages_service.ErrQuotaTotalSize:
			apiError(ctx, http.StatusForbidden, err)
		default:
			apiError(ctx, http.StatusInternalServerError, err)
		}
		return
	}

	ctx.JSON(http.StatusCreated, &StagedPackage{ID: np.ID, Version: np.Version})
}

// GetStagedPackage returns the metadata of a single staged package version
func GetStagedPackage(ctx *context.Context) {
	pv, err := packages_model.GetInternalVersionByNameAndVersion(
		ctx,
		ctx.Package.Owner.ID,
		packages_model.TypeNuGet,
		ctx.PathParam("id"),
		ctx.PathParam("version"),
	)
	if err != nil {
		if errors.Is(err, packages_model.ErrPackageNotExist) {
			apiError(ctx, http.StatusNotFound, err)
			return
		}
		apiError(ctx, http.StatusInternalServerError, err)
		return
	}

	pd, err := packages_model.GetPackageDescriptor(ctx, pv)
	if err != nil {
		apiError(ctx, http.StatusInternalServerError, err)
		return
	}

	metadata := packages_model.DescriptorMetadata[*nuget_module.Metadata](pd)
	root := buildNuGetRegistryURL(ctx) + "/staging"
	resp := &StagedPackageResponse{
		StagedLeafURL:     root + "/" + pd.Package.Name + "/" + pd.Version.Version,
		ID:                pd.Package.Name,
		Version:           pd.Version.Version,
		IsPrerelease:      pd.Version.IsPrerelease(),
		Authors:           metadata.Authors,
		Description:       metadata.Description,
		PackageContentURL: root + "/" + pd.Package.Name + "/" + pd.Version.Version + "/" + strings.ToLower(pd.Package.Name+"."+pd.Version.Version+".nupkg"),
		DependencyGroups:  createDependencyGroups(metadata),
	}
	ctx.JSON(http.StatusOK, resp)
}

// DownloadStagedPackageFile serves a file belonging to a staged package version
func DownloadStagedPackageFile(ctx *context.Context) {
	packageName := ctx.PathParam("id")
	packageVersion := ctx.PathParam("version")
	filename := ctx.PathParam("filename")

	pv, err := packages_model.GetInternalVersionByNameAndVersion(
		ctx,
		ctx.Package.Owner.ID,
		packages_model.TypeNuGet,
		packageName,
		packageVersion,
	)
	if err != nil {
		apiError(ctx, helper.PackageErrorStatus(err), err)
		return
	}

	s, u, pf, err := packages_service.OpenFileForDownloadByPackageVersion(
		ctx,
		pv,
		&packages_service.PackageFileInfo{
			Filename: filename,
		},
		ctx.Req.Method,
	)
	if err != nil {
		apiError(ctx, helper.PackageErrorStatus(err), err)
		return
	}

	helper.ServePackageFile(ctx, s, u, pf)
}

// DeleteStagedPackage deletes a single staged package version
func DeleteStagedPackage(ctx *context.Context) {
	err := nuget_service.RemoveStagedPackageVersion(
		ctx,
		ctx.Doer,
		ctx.Package.Owner.ID,
		ctx.PathParam("id"),
		ctx.PathParam("version"),
	)
	if err != nil {
		if errors.Is(err, packages_model.ErrPackageNotExist) {
			apiError(ctx, http.StatusNotFound, err)
			return
		}
		apiError(ctx, http.StatusInternalServerError, err)
		return
	}

	ctx.Status(http.StatusNoContent)
}

// PromoteStagedPackage makes a single staged package version publicly available
func PromoteStagedPackage(ctx *context.Context) {
	packageName := ctx.PathParam("id")
	packageVersion := ctx.PathParam("version")

	_, err := nuget_service.PromoteStagedPackageVersion(
		ctx,
		ctx.Doer,
		ctx.Package.Owner.ID,
		packageName,
		packageVersion,
	)
	if err != nil {
		switch {
		case errors.Is(err, packages_model.ErrPackageNotExist):
			apiError(ctx, http.StatusNotFound, err)
		case errors.Is(err, nuget_service.ErrPackageVersionNotStaged):
			apiError(ctx, http.StatusConflict, err)
		default:
			apiError(ctx, http.StatusInternalServerError, err)
		}
		return
	}

	ctx.Status(http.StatusNoContent)
}

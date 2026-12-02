// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/packages"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	nuget_router "gitea.dev/routers/api/packages/nuget"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

func TestPackageNuGetStaging(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	// Two distinct tokens: a staging-only token cannot use the normal publish endpoint,
	// and a regular package write token cannot use the staging-only scope.
	stagingToken := getUserToken(t, user.Name, auth_model.AccessTokenScopeWritePackageStage)
	writeToken := getUserToken(t, user.Name, auth_model.AccessTokenScopeWritePackage)
	readToken := getUserToken(t, user.Name, auth_model.AccessTokenScopeReadPackage)

	const (
		packageName        = "staged.package"
		packageVersion     = "2.1.0"
		packageDescription = "Staged Gitea Test Package"
	)

	createStagedPackage := func(id, version string) *bytes.Buffer {
		return test.WriteZipArchive(map[string]string{
			"package.nuspec": `<?xml version="1.0" encoding="utf-8"?>
			<package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd">
				<metadata>
					<authors>KN4CK3R</authors>
					<description>` + packageDescription + `</description>
					<id>` + id + `</id>
					<version>` + version + `</version>
				</metadata>
			</package>`,
		})
	}

	content := createStagedPackage(packageName, packageVersion).Bytes()
	url := fmt.Sprintf("/api/packages/%s/nuget", user.Name)
	stagingURL := url + "/staging"

	t.Run("ServiceIndexDeclaresStaging", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequest(t, "GET", url+"/index.json")
		resp := MakeRequest(t, req, http.StatusOK)

		result := DecodeJSON(t, resp, &nuget_router.ServiceIndexResponseV3{})
		types := map[string]string{}
		for _, r := range result.Resources {
			types[r.Type] = r.ID
		}
		root := setting.AppURL + url[1:]
		assert.Equal(t, root+"/staging", types["PackageStaging/1.0.0"])
		assert.Equal(t, root+"/staging", types["PackageStagingPromotion/1.0.0"])
	})

	t.Run("StagingTokenRejectedOnNormalPublish", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequestWithBody(t, "PUT", url, bytes.NewReader(content)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusUnauthorized)

		// nothing was published
		pvs, err := packages.GetVersionsByPackageType(t.Context(), user.ID, packages.TypeNuGet)
		assert.NoError(t, err)
		assert.Empty(t, pvs)
	})

	t.Run("ReadTokenRejectedOnStaging", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequestWithBody(t, "PUT", stagingURL, bytes.NewReader(content)).
			AddTokenAuth(readToken)
		MakeRequest(t, req, http.StatusUnauthorized)
	})

	t.Run("WriteTokenAlsoAllowedOnStaging", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		// full package write is a superset of the staging permission
		req := NewRequest(t, "GET", fmt.Sprintf("%s/%s/%s", stagingURL, "nothing", "1.0.0")).
			AddTokenAuth(writeToken)
		MakeRequest(t, req, http.StatusNotFound) // authorized, but nothing is staged under that name
	})

	t.Run("StageWithStagingToken", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequestWithBody(t, "PUT", stagingURL, bytes.NewReader(content)).
			AddTokenAuth(stagingToken)
		resp := MakeRequest(t, req, http.StatusCreated)

		staged := DecodeJSON(t, resp, &nuget_router.StagedPackage{})
		assert.Equal(t, packageName, staged.ID)
		assert.Equal(t, packageVersion, staged.Version)

		// stored as an internal version
		pv, err := packages.GetInternalVersionByNameAndVersion(t.Context(), user.ID, packages.TypeNuGet, packageName, packageVersion)
		assert.NoError(t, err)
		assert.True(t, pv.IsInternal)
	})

	t.Run("StagedVersionInvisibleBeforePromotion", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		// search (v3)
		req := NewRequest(t, "GET", url+"/query?q=staged").
			AddBasicAuth(user.Name)
		resp := MakeRequest(t, req, http.StatusOK)
		search := DecodeJSON(t, resp, &nuget_router.SearchResultResponse{})
		assert.EqualValues(t, 0, search.TotalHits)
		assert.Empty(t, search.Data)

		// registration index
		req = NewRequest(t, "GET", fmt.Sprintf("%s/registration/%s/index.json", url, packageName)).
			AddBasicAuth(user.Name)
		MakeRequest(t, req, http.StatusNotFound)

		// registration leaf
		req = NewRequest(t, "GET", fmt.Sprintf("%s/registration/%s/%s.json", url, packageName, packageVersion)).
			AddBasicAuth(user.Name)
		MakeRequest(t, req, http.StatusNotFound)

		// package base address versions
		req = NewRequest(t, "GET", fmt.Sprintf("%s/package/%s/index.json", url, packageName)).
			AddBasicAuth(user.Name)
		MakeRequest(t, req, http.StatusNotFound)

		// content download
		req = NewRequest(t, "GET", fmt.Sprintf("%s/package/%s/%s/%s.%s.nupkg", url, packageName, packageVersion, packageName, packageVersion)).
			AddBasicAuth(user.Name)
		MakeRequest(t, req, http.StatusNotFound)

		// v2 search as well
		req = NewRequest(t, "GET", url+"/Search()?searchTerm='staged'").
			AddBasicAuth(user.Name)
		resp = MakeRequest(t, req, http.StatusOK)
		assert.Contains(t, resp.Body.String(), "<m:count>0</m:count>")
	})

	t.Run("ReadStagedMetadataAndContent", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequest(t, "GET", fmt.Sprintf("%s/%s/%s", stagingURL, packageName, packageVersion)).
			AddTokenAuth(stagingToken)
		resp := MakeRequest(t, req, http.StatusOK)

		meta := DecodeJSON(t, resp, &nuget_router.StagedPackageResponse{})
		assert.Equal(t, packageName, meta.ID)
		assert.Equal(t, packageVersion, meta.Version)
		assert.Equal(t, packageDescription, meta.Description)
		assert.Contains(t, meta.PackageContentURL, stagingURL+"/")

		req = NewRequest(t, "GET", fmt.Sprintf("%s/%s/%s/%s.%s.nupkg", stagingURL, packageName, packageVersion, packageName, packageVersion)).
			AddTokenAuth(stagingToken)
		resp = MakeRequest(t, req, http.StatusOK)
		assert.Equal(t, content, resp.Body.Bytes())
	})

	t.Run("FailedPromotionsKeepStagedVersion", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		// promoting a package version that was never staged fails without touching storage
		req := NewRequest(t, "POST", fmt.Sprintf("%s/%s/%s/promote", stagingURL, "unknown.package", "9.9.9")).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusNotFound)

		// the pending staged version is still present and still private
		pv, err := packages.GetInternalVersionByNameAndVersion(t.Context(), user.ID, packages.TypeNuGet, packageName, packageVersion)
		assert.NoError(t, err)
		assert.True(t, pv.IsInternal, "staged version must remain staged after a failed promotion")
	})

	t.Run("PromoteAndRePromote", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequest(t, "POST", fmt.Sprintf("%s/%s/%s/promote", stagingURL, packageName, packageVersion)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusNoContent)

		// now public
		pv, err := packages.GetVersionByNameAndVersion(t.Context(), user.ID, packages.TypeNuGet, packageName, packageVersion)
		assert.NoError(t, err)
		assert.False(t, pv.IsInternal)

		// a second promotion conflicts: the version is no longer staged, the public version stays intact
		req = NewRequest(t, "POST", fmt.Sprintf("%s/%s/%s/promote", stagingURL, packageName, packageVersion)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusConflict)

		pv, err = packages.GetVersionByNameAndVersion(t.Context(), user.ID, packages.TypeNuGet, packageName, packageVersion)
		assert.NoError(t, err)
		assert.False(t, pv.IsInternal, "a failed re-promotion must not alter the public version")

		// searchable
		req = NewRequest(t, "GET", url+"/query?q=staged").
			AddBasicAuth(user.Name)
		resp := MakeRequest(t, req, http.StatusOK)
		search := DecodeJSON(t, resp, &nuget_router.SearchResultResponse{})
		assert.EqualValues(t, 1, search.TotalHits)
		assert.Len(t, search.Data, 1)
		assert.Equal(t, packageName, search.Data[0].ID)

		// registration and content now public
		req = NewRequest(t, "GET", fmt.Sprintf("%s/registration/%s/index.json", url, packageName)).
			AddBasicAuth(user.Name)
		MakeRequest(t, req, http.StatusOK)

		req = NewRequest(t, "GET", fmt.Sprintf("%s/package/%s/index.json", url, packageName)).
			AddBasicAuth(user.Name)
		resp = MakeRequest(t, req, http.StatusOK)
		versions := DecodeJSON(t, resp, &nuget_router.PackageVersionsResponse{})
		assert.Equal(t, []string{packageVersion}, versions.Versions)

		req = NewRequest(t, "GET", fmt.Sprintf("%s/package/%s/%s/%s.%s.nupkg", url, packageName, packageVersion, packageName, packageVersion)).
			AddBasicAuth(user.Name)
		resp = MakeRequest(t, req, http.StatusOK)
		assert.Equal(t, content, resp.Body.Bytes())

		// the staging endpoints no longer serve the promoted version
		req = NewRequest(t, "GET", fmt.Sprintf("%s/%s/%s", stagingURL, packageName, packageVersion)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusNotFound)
	})

	t.Run("DeleteStagedVersion", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		const deleteVersion = "3.0.0"
		delContent := createStagedPackage(packageName+".deletable", deleteVersion).Bytes()

		req := NewRequestWithBody(t, "PUT", stagingURL, bytes.NewReader(delContent)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusCreated)

		req = NewRequest(t, "DELETE", fmt.Sprintf("%s/%s/%s", stagingURL, packageName+".deletable", deleteVersion)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusNoContent)

		_, err := packages.GetInternalVersionByNameAndVersion(t.Context(), user.ID, packages.TypeNuGet, packageName+".deletable", deleteVersion)
		assert.ErrorIs(t, err, packages.ErrPackageNotExist)

		// deleting again is a not-found
		req = NewRequest(t, "DELETE", fmt.Sprintf("%s/%s/%s", stagingURL, packageName+".deletable", deleteVersion)).
			AddTokenAuth(stagingToken)
		MakeRequest(t, req, http.StatusNotFound)
	})

	t.Run("DirectPushStillWorks", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		const directVersion = "4.0.0"
		directContent := createStagedPackage(packageName+".direct", directVersion).Bytes()

		req := NewRequestWithBody(t, "PUT", url, bytes.NewReader(directContent)).
			AddTokenAuth(writeToken)
		MakeRequest(t, req, http.StatusCreated)

		pv, err := packages.GetVersionByNameAndVersion(t.Context(), user.ID, packages.TypeNuGet, packageName+".direct", directVersion)
		assert.NoError(t, err)
		assert.False(t, pv.IsInternal, "direct pushes stay public")

		req = NewRequest(t, "DELETE", fmt.Sprintf("%s/%s/%s", url, packageName+".direct", directVersion)).
			AddTokenAuth(writeToken)
		MakeRequest(t, req, http.StatusNoContent)
	})
}

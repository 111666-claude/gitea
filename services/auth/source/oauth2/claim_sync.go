// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"context"
	"fmt"

	user_model "gitea.dev/models/user"
	auth_module "gitea.dev/modules/auth"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/services/audit"
	source_service "gitea.dev/services/auth/source"
	user_service "gitea.dev/services/user"

	"golang.org/x/oauth2"
)

// SyncClaimsFromRefresh applies the authorization mappings of a verified OIDC ID token obtained
// during a token refresh. It is the entry point of the ClaimSyncEnabled option.
// A missing/unverifiable token or a mapping error is logged and leaves the user's current
// permissions untouched: such conditions are never evidence of revocation and never grant access.
func (source *Source) SyncClaimsFromRefresh(ctx context.Context, extUser *user_model.ExternalLoginUser, user *user_model.User, token *oauth2.Token) {
	if source == nil || source.AuthSource == nil || extUser == nil || token == nil {
		return
	}
	sourceName := source.AuthSource.Name

	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		// The ID token is optional in the refresh response (OpenID Connect Core 1.0, Refreshing Access Tokens).
		log.Warn("OAuth2 claim sync[%s]: refresh of external user %s returned no ID token; keeping existing permissions", sourceName, extUser.ExternalID)
		return
	}

	claims, err := verifyRefreshedIDToken(ctx, source, idToken)
	if err != nil {
		log.Error("OAuth2 claim sync[%s]: ignoring refreshed claims for external user %s: %v", sourceName, extUser.ExternalID, err)
		return
	}

	// Bind the token to the account the refresh token belongs to; the external id is the claim
	// configured as ExternalIDClaim (defaults to "sub"), the same one used at interactive login.
	identityClaim := source.ExternalIDClaim
	if identityClaim == "" {
		identityClaim = "sub"
	}
	if subject := claimString(claims, identityClaim); subject != "" && subject != extUser.ExternalID {
		log.Error("OAuth2 claim sync[%s]: refreshed ID token identity %q does not match linked external user %q; keeping existing permissions", sourceName, subject, extUser.ExternalID)
		return
	}

	if user == nil {
		user, err = user_model.GetUserByID(ctx, extUser.UserID)
		if err != nil {
			log.Error("OAuth2 claim sync[%s]: cannot load linked user %d for external user %s: %v", sourceName, extUser.UserID, extUser.ExternalID, err)
			return
		}
	}

	if err := source.ApplyVerifiedClaims(ctx, user, claims); err != nil {
		log.Error("OAuth2 claim sync[%s]: failed to apply refreshed claims for user %s: %v", sourceName, user.Name, err)
	}
}

// ApplyVerifiedClaims maps verified OIDC claims to the user's admin/restricted flags and
// organization team memberships using the same configuration as interactive sign-in.
// When the configured group claim is absent the call is a no-op, because a missing claim must
// not be interpreted as the user belonging to no groups.
func (source *Source) ApplyVerifiedClaims(ctx context.Context, user *user_model.User, claims map[string]any) error {
	if source.GroupClaimName == "" {
		return nil
	}

	groups, present := GetGroupClaimSet(source, claims)
	if !present {
		log.Warn("OAuth2 claim sync[%s]: verified claims for user %s contain no %q claim; keeping existing permissions", source.AuthSource.Name, user.Name, source.GroupClaimName)
		return nil
	}

	opts := &user_service.UpdateOptions{}
	if source.AdminGroup != "" {
		// FromSync marks the change as externally synchronized so the last-admin guard does not
		// block a group-driven demotion while still protecting the final admin from a hard error.
		opts.IsAdmin = user_service.UpdateOptionFieldFromSync(groups.Contains(source.AdminGroup))
	}
	if source.RestrictedGroup != "" {
		opts.IsRestricted = optional.Some(groups.Contains(source.RestrictedGroup))
	}
	if opts.IsAdmin.Has() || opts.IsRestricted.Has() {
		if err := user_service.UpdateUser(audit.WithDoer(ctx, user_model.NewAuthSourceUser()), user, opts); err != nil {
			return fmt.Errorf("update admin/restricted flags from claims: %w", err)
		}
	}

	if source.GroupTeamMap != "" || source.GroupTeamMapRemoval {
		groupTeamMapping, err := auth_module.UnmarshalGroupTeamMapping(source.GroupTeamMap)
		if err != nil {
			return fmt.Errorf("unmarshal group team mapping: %w", err)
		}
		if err := source_service.SyncGroupsToTeams(ctx, user, groups, groupTeamMapping, source.GroupTeamMapRemoval); err != nil {
			return fmt.Errorf("sync groups to teams from claims: %w", err)
		}
	}
	return nil
}

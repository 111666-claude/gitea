// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2

import (
	"fmt"
	"strings"

	"gitea.dev/modules/container"
)

// ClaimValueToStringSet converts an OAuth2/OIDC claim value holding one or more group names
// (a string, a []string or a []any) into a set of group names. A plain string is split on commas.
func ClaimValueToStringSet(claimValue any) container.Set[string] {
	var groups []string

	switch rawGroup := claimValue.(type) {
	case nil:
		return container.Set[string]{}
	case []string:
		groups = rawGroup
	case []any:
		for _, group := range rawGroup {
			groups = append(groups, fmt.Sprintf("%s", group))
		}
	default:
		groups = strings.Split(fmt.Sprintf("%s", rawGroup), ",")
	}
	return container.SetOf(groups...)
}

// GetGroupClaimSet returns the groups carried by the source's GroupClaimName and whether the claim
// was present in the claims map. A present but empty claim is an authoritative empty group set;
// a missing claim must not be treated as an empty group list by callers that sync permissions.
func GetGroupClaimSet(source *Source, rawData map[string]any) (groups container.Set[string], present bool) {
	claimValue, has := rawData[source.GroupClaimName]
	if !has {
		return nil, false
	}
	return ClaimValueToStringSet(claimValue), true
}

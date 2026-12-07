// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"strings"
	"time"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// ParseCollaboratorExpiry parses an optional collaborator grant end time.
// An empty string means "no expiry" (returns 0). Date-only values end at 23:59:59
// in the UI location; date-time values are interpreted in the UI location.
func ParseCollaboratorExpiry(input string) (timeutil.TimeStamp, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return 0, nil
	}

	formats := []string{
		"2006-01-02T15:04",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02 15:04:05",
		time.RFC3339,
		"2006-01-02",
	}
	for _, format := range formats {
		t, err := time.ParseInLocation(format, input, setting.DefaultUILocation)
		if err != nil {
			continue
		}
		if format == "2006-01-02" {
			t = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, setting.DefaultUILocation)
		}
		return timeutil.TimeStamp(t.Unix()), nil
	}
	return 0, util.NewInvalidArgumentErrorf("invalid expiration time: %s", input)
}

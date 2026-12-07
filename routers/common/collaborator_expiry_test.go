// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"testing"
	"time"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCollaboratorExpiry(t *testing.T) {
	loc := setting.DefaultUILocation

	t.Run("empty means no expiry", func(t *testing.T) {
		ts, err := ParseCollaboratorExpiry("  ")
		require.NoError(t, err)
		assert.Equal(t, timeutil.TimeStamp(0), ts)
	})

	for _, testCase := range []struct {
		name  string
		input string
		want  time.Time
	}{
		{"datetime-local minute", "2031-02-03T10:15", time.Date(2031, 2, 3, 10, 15, 0, 0, loc)},
		{"datetime-local seconds", "2031-02-03T10:15:30", time.Date(2031, 2, 3, 10, 15, 30, 0, loc)},
		{"space separated", "2031-02-03 10:15:30", time.Date(2031, 2, 3, 10, 15, 30, 0, loc)},
		{"date only ends of day", "2031-02-03", time.Date(2031, 2, 3, 23, 59, 59, 0, loc)},
		{"rfc3339 utc", "2031-02-03T10:15:00Z", time.Date(2031, 2, 3, 10, 15, 0, 0, time.UTC)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			ts, err := ParseCollaboratorExpiry(testCase.input)
			require.NoError(t, err)
			assert.Equal(t, testCase.want.Unix(), int64(ts))
		})
	}

	_, err := ParseCollaboratorExpiry("not-a-time")
	assert.Error(t, err)
}

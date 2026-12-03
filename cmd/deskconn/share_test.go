package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestShareRuleFlags(t *testing.T) {
	flags := func(recipients []string, downloads int, from, until, expires string) *shareRuleFlags {
		return &shareRuleFlags{recipients: &recipients, downloads: &downloads, from: &from, until: &until, expires: &expires}
	}

	options, err := flags([]string{"a@x.com, b@x.com", "c@x.com"}, 3, "2026-12-02T10:00:00Z", "", "2d").options()
	require.NoError(t, err)
	require.Equal(t, []string{"a@x.com", "b@x.com", "c@x.com"}, options.Recipients)
	require.Equal(t, 3, options.MaxDownloads)
	require.Equal(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), options.NotAfter.UTC())

	for _, bad := range []*shareRuleFlags{
		flags(nil, -1, "", "", ""),
		flags(nil, 0, "tomorrow", "", ""),
		flags(nil, 0, "", "2026-12-02T10:00:00Z", "7d"),
		flags(nil, 0, "", "", "0d"),
		flags(nil, 0, "", "", "-2h"),
	} {
		_, err := bad.options()
		require.Error(t, err)
	}

	duration, err := parseShareDuration("90m")
	require.NoError(t, err)
	require.Equal(t, 90*time.Minute, duration)
}

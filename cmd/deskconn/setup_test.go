package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The checklist starts with what's enabled ticked, apps before features.
func TestChecklistStartsTicked(t *testing.T) {
	apps := []feature{{ID: "ports", Kind: featureKind, Enabled: true}, {ID: "logs", Kind: "app"},
		{ID: "notify", Kind: "app", Enabled: true}}
	ticked := func(m *checklist) string {
		var ids []string
		for _, item := range m.items {
			if item.Enabled {
				ids = append(ids, item.ID)
			}
		}
		return strings.Join(ids, " ")
	}

	m := newChecklist(features{Apps: apps})
	require.Equal(t, "notify ports", ticked(m))
	require.Equal(t, []string{"logs", "notify", "ports"}, []string{m.items[0].ID, m.items[1].ID, m.items[2].ID})
}

// Ticking an item ticks what it needs; unticking one unticks what needs it.
func TestChecklistFollowsRequirements(t *testing.T) {
	m := &checklist{items: []feature{
		{ID: "files"},
		{ID: "terminal"},
		{ID: "text-editor", Requires: []string{"files"}},
		{ID: "ssh-agent", Requires: []string{"terminal"}},
	}}
	enabled := func() string {
		var ids []string
		for _, item := range m.items {
			if item.Enabled {
				ids = append(ids, item.ID)
			}
		}
		return strings.Join(ids, " ")
	}

	m.set(2, true)
	require.Equal(t, "files text-editor", enabled())
	m.set(3, true)
	require.Equal(t, "files terminal text-editor ssh-agent", enabled())
	m.set(0, false)
	require.Equal(t, "terminal ssh-agent", enabled())
}

package userd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/userd"
)

func TestPageProcesses(t *testing.T) {
	infos := []userd.ProcessInfo{
		{PID: 4, Name: "zsh", User: standaloneBob, Status: "S", CPUPercent: 1, MemRSS: 10},
		{PID: 1, Name: "firefox", User: standaloneBob, Status: "R", CPUPercent: 60, MemRSS: 20},
		{PID: 3, Name: "Xorg", User: "root", Status: "S", CPUPercent: 1, MemRSS: 30},
		{PID: 2, Name: "cat", User: "root", Status: "S", Cmdline: "cat /ZSH", CPUPercent: 0, MemRSS: 5},
	}
	for name, test := range map[string]struct {
		args    common.ProcessListArgs
		pids    []int32
		matched int
	}{
		"all by cpu":        {common.ProcessListArgs{}, []int32{1, 3, 4, 2}, 4},
		"first page":        {common.ProcessListArgs{Limit: 2}, []int32{1, 3}, 4},
		"second page":       {common.ProcessListArgs{Offset: 2, Limit: 2}, []int32{4, 2}, 4},
		"partial last page": {common.ProcessListArgs{Offset: 3, Limit: 2}, []int32{2}, 4},
		"past the end":      {common.ProcessListArgs{Offset: 9, Limit: 2}, []int32{}, 4},
		"negative offset":   {common.ProcessListArgs{Offset: -5, Limit: 1}, []int32{1}, 4},
		"by memory":         {common.ProcessListArgs{Sort: common.ProcessSortMem}, []int32{3, 1, 4, 2}, 4},
		"by name":           {common.ProcessListArgs{Sort: common.ProcessSortName}, []int32{2, 1, 3, 4}, 4},
		"by pid reversed": {common.ProcessListArgs{Sort: common.ProcessSortPID, Reverse: true},
			[]int32{4, 3, 2, 1}, 4},
		"search name and command": {common.ProcessListArgs{Search: "zsh", Limit: 1}, []int32{4}, 2},
		"search user":             {common.ProcessListArgs{Search: "ROOT"}, []int32{3, 2}, 2},
		"search pid":              {common.ProcessListArgs{Search: "3"}, []int32{3}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			page := userd.PageProcesses(infos, test.args)
			pids := []int32{}
			for _, info := range page.Processes {
				pids = append(pids, info.PID)
			}
			require.Equal(t, test.pids, pids)
			require.Equal(t, test.matched, page.Matched)
			require.Equal(t, 4, page.Total)
			require.Equal(t, 1, page.Running)
		})
	}
}

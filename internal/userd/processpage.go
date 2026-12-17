package userd

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/xconnio/deskconn/internal/common"
)

// ProcessPage is what ProcedureProcessList returns: a page of the processes.
type ProcessPage struct {
	Processes []ProcessInfo `json:"processes"`
	Matched   int           `json:"matched"` // the processes matching the search, on any page
	Total     int           `json:"total"`   // all the machine's processes
	Running   int           `json:"running"` // those of Total that are running
	// Followed is the row, out of Matched, of the process asked to follow, or -1.
	Followed int `json:"followed"`
}

// PageProcesses is the page of infos args asks for.
func PageProcesses(infos []ProcessInfo, args common.ProcessListArgs) ProcessPage {
	page := ProcessPage{Total: len(infos)}
	search := strings.ToLower(args.Search)
	matched := make([]ProcessInfo, 0, len(infos))
	for _, info := range infos {
		if info.Status == "R" {
			page.Running++
		}
		if args.HideKernel && isKernelThread(info) {
			continue
		}
		if search == "" || strings.Contains(strings.ToLower(info.Name), search) ||
			strings.Contains(strings.ToLower(info.User), search) ||
			strings.Contains(strings.ToLower(info.Cmdline), search) || strconv.Itoa(int(info.PID)) == search {
			matched = append(matched, info)
		}
	}
	page.Matched = len(matched)

	slices.SortFunc(matched, func(a, b ProcessInfo) int {
		c := compareProcesses(a, b, args.Sort)
		if args.Reverse {
			c = -c
		}
		// By PID within equals, so that pages don't overlap.
		return cmp.Or(c, cmp.Compare(a.PID, b.PID))
	})

	page.Followed = slices.IndexFunc(matched, func(info ProcessInfo) bool {
		return args.Follow != 0 && info.PID == args.Follow
	})

	start := max(0, min(args.Offset, len(matched)))
	end := len(matched)
	if args.Limit > 0 {
		end = start + min(args.Limit, end-start)
	}
	page.Processes = matched[start:end]
	return page
}

// isKernelThread tells Linux's kernel threads: kthreadd (2) and its children, which have no
// command line. In a container, 2 can be any process, but that has one.
func isKernelThread(info ProcessInfo) bool {
	const kthreadd = 2
	return (info.PID == kthreadd || info.PPID == kthreadd) && info.Cmdline == ""
}

func compareProcesses(a, b ProcessInfo, sortBy string) int {
	switch sortBy {
	case common.ProcessSortMem:
		return cmp.Compare(b.MemRSS, a.MemRSS)
	case common.ProcessSortPID:
		return cmp.Compare(a.PID, b.PID)
	case common.ProcessSortName:
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	default:
		return cmp.Compare(b.CPUPercent, a.CPUPercent)
	}
}

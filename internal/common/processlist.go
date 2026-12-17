package common

// What ProcedureProcessList sorts by.
const (
	ProcessSortCPU  = "cpu"
	ProcessSortMem  = "mem"
	ProcessSortPID  = "pid"
	ProcessSortName = "name"
)

// ProcessListArgs is ProcedureProcessList's argument: the page of the machine's processes
// to return, out of those matching Search, sorted by Sort.
type ProcessListArgs struct {
	Offset int `json:"offset"`
	// Limit is the most processes to return, or 0 for all of them.
	Limit int `json:"limit"`
	// Search is matched against names, users and command lines, ignoring case, and PIDs.
	Search string `json:"search"`
	// Sort is a ProcessSort constant, by default ProcessSortCPU. CPU and memory go from the
	// largest, PIDs and names from the smallest, unless Reverse is set.
	Sort    string `json:"sort"`
	Reverse bool   `json:"reverse"`
	// HideKernel leaves Linux's kernel threads out.
	HideKernel bool `json:"hide_kernel"`
	// Follow is the PID of a process to return the row of, whichever page it's on, or 0.
	Follow int32 `json:"follow"`
}

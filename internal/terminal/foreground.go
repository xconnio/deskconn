//go:build linux || darwin

package terminal

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

// namesSubcommand is whether tool's first argument, if it's a plain word, names what it does, so
// it tells sessions apart and is no secret. No other program's arguments are shown.
func namesSubcommand(tool string) bool {
	switch tool {
	case "apt", "brew", "bun", "cargo", "docker", "dotnet", "flutter", "gh", "git", "go", "helm", "kubectl",
		"npm", "pnpm", "podman", "systemctl", "terraform", "uv", "yarn":
		return true
	}
	return false
}

var subcommandPattern = regexp.MustCompile(`^[a-z][a-z-]{0,19}$`)

// groupCommand describes the program process group pgid runs, or is empty if that can't be told.
// That's the group's leader, or what's left of a pipeline whose first program has exited.
func groupCommand(pgid int) string {
	if command := processCommand(pgid); command != "" {
		return command
	}
	pids, _ := process.Pids()
	for _, pid := range pids {
		if group, err := unix.Getpgid(int(pid)); err == nil && group == pgid {
			return processCommand(int(pid))
		}
	}
	return ""
}

func processCommand(pid int) string {
	p := process.Process{Pid: int32(pid)} // #nosec G115 -- a PID
	name, err := p.Name()
	if err != nil {
		return ""
	}
	args, _ := p.CmdlineSlice()
	return describeCommand(name, args)
}

// describeCommand is what's shown of a process named name with the command line args: its name,
// and its subcommand if it's a tool known for them.
func describeCommand(name string, args []string) string {
	// Node names its main thread, and so the process, after what the thread is.
	if strings.HasSuffix(name, "MainThread") && len(args) > 0 {
		name = filepath.Base(firstWord(args[0]))
	}
	// A program may set its name to a title with its arguments in it, as npm does.
	name = strings.TrimSuffix(firstWord(name), ":")
	if namesSubcommand(name) && len(args) > 1 && filepath.Base(args[0]) == name &&
		subcommandPattern.MatchString(args[1]) {
		return name + " " + args[1]
	}
	return name
}

func firstWord(s string) string {
	if fields := strings.Fields(s); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// workDir is the directory process pid is in, or empty if that can't be told.
func workDir(pid int) string {
	p := process.Process{Pid: int32(pid)} // #nosec G115 -- a PID
	dir, err := p.Cwd()
	if err != nil {
		return ""
	}
	// How Linux marks a directory that has been removed.
	return strings.TrimSuffix(dir, " (deleted)")
}

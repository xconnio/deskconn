package main

import (
	"text/template"

	"github.com/alecthomas/kingpin/v2"
)

// Keep overviews short; expanded help and man pages use Kingpin's full templates.
func configureHelp(app *kingpin.Application) {
	app.UsageFuncs(template.FuncMap{
		"CommandRows":     commandHelpRows,
		"GroupExamples":   groupHelpExamples,
		"CommandExamples": commandHelpExamples,
		"CommandFlags":    commandHelpFlags,
		"GlobalFlags": func(flags []*kingpin.FlagModel, global []*kingpin.FlagModel) []*kingpin.FlagModel {
			return filterHelpFlags(flags, global, true)
		},
	}).UsageTemplate(`{{if .Context.SelectedCommand -}}
{{$command := .Context.SelectedCommand -}}
{{if $command.Commands -}}
{{$flags := CommandFlags .Context.Flags .App.Flags -}}
Usage: {{.App.Name}} {{$command.FullCommand}} {{if $flags}}[<flags>]
       {{.App.Name}} {{$command.FullCommand}} {{end}}<command>

{{$command.Help}}

{{with $flags -}}
Flags:
{{. | FlagsToTwoColumns | FormatTwoColumns}}
{{end -}}
Commands:
{{CommandRows $command.Commands | FormatTwoColumns}}
{{with GroupExamples $command.Name -}}
Examples:
{{range .}}  {{.}}
{{end}}
{{end -}}
Run 'desk {{$command.FullCommand}} <command> --help' for details.
Run 'desk --help-long' for all commands and flags.
{{else -}}
Usage: {{FormatCommandUsage .App $command}}

{{$command.Help}}

{{with .Context.Args -}}
Args:
{{. | ArgsToTwoColumns | FormatTwoColumns}}
{{end -}}
{{with CommandFlags .Context.Flags .App.Flags -}}
Flags:
{{. | FlagsToTwoColumns | FormatTwoColumns}}
{{end -}}
{{with CommandExamples $command.FullCommand -}}
Examples:
{{range .}}  {{.}}
{{end}}
{{end -}}
{{with GlobalFlags .Context.Flags .App.Flags -}}
Global flags:
{{. | FlagsToTwoColumns | FormatTwoColumns}}
{{end -}}
{{end -}}
{{else -}}
Usage: {{.App.Name}} [flags] <command>

{{.App.Help}}

Commands:
{{CommandRows .App.Commands "top" "ls" "shell" "file" "port" "vpn" "share" "agent" "notify" | FormatTwoColumns}}
Management:
{{CommandRows .App.Commands "machine" "app" "auth" "keygen" "self" "serve" | FormatTwoColumns}}
Flags:
  --help            Show help

Run 'desk <command> --help' for details.
Run 'desk --help-long' for all commands and flags.

Examples:
  desk ls
  desk shell office
  desk file cp ./notes.txt office:/tmp/notes.txt
{{end -}}
`)
}

// commandHelpExamples are the examples in the help of command, one without subcommands.
func commandHelpExamples(command string) []string {
	switch command {
	case "shell":
		return []string{
			"desk shell office                  # a new session; Ctrl+] then d detaches",
			"desk shell office --list",
			"desk shell office --resume ID",
			"desk shell office -- uname -a",
			"desk shell -A office",
		}
	case "share":
		return []string{
			"desk share report.pdf",
			"desk share office:/tmp/build.zip --expires 2h",
			"desk share --secret",
			"desk share --secret hunter2",
			"desk share --secret DB_USER=app DB_PASS=hunter2 --hide DB_PASS",
			"desk share --secret -- -starts-with-dash",
			"desk share --secret --hide-all < .env         # stays out of the shell history",
			"desk share --list",
			"desk share --list --all",
			"desk share --revoke <id>",
		}
	case "notify":
		return []string{
			`desk notify laptop "Build finished"`,
			`desk notify laptop --title Claude "Task done"`,
			`desk notify laptop --title "Build done"`,
			`desk notify laptop -- "-5 tests failed"   # -- before a message starting with -`,
		}
	}
	return nil
}

func commandHelpRows(commands []*kingpin.CmdModel, names ...string) [][2]string {
	if len(names) == 0 {
		for _, command := range commands {
			names = append(names, command.Name)
		}
	}
	rows := make([][2]string, 0, len(names))
	for _, name := range names {
		for _, command := range commands {
			if command.Name == name && !command.Hidden {
				rows = append(rows, [2]string{command.Name, command.Help})
				break
			}
		}
	}
	return rows
}

func commandHelpFlags(flags, global []*kingpin.FlagModel) []*kingpin.FlagModel {
	return filterHelpFlags(flags, global, false)
}

func filterHelpFlags(flags, global []*kingpin.FlagModel, wantGlobal bool) []*kingpin.FlagModel {
	globalNames := make(map[string]bool, len(global))
	for _, flag := range global {
		globalNames[flag.Name] = true
	}
	var result []*kingpin.FlagModel
	for _, flag := range flags {
		if !flag.Hidden && globalNames[flag.Name] == wantGlobal {
			result = append(result, flag)
		}
	}
	return result
}

func groupHelpExamples(group string) []string {
	switch group {
	case "file":
		return []string{
			"desk file ls office:/tmp",
			"desk file cp ./notes.txt office:/tmp/notes.txt",
			"desk file edit office:/etc/hosts",
		}
	case "machine":
		return []string{
			"desk machine ls",
			"desk machine info office",
			"desk machine add lab --url quic://lab.example.com:18081 --cert-hash <fingerprint> --private-key <key>",
			"desk machine remove lab",
			"desk machine user add lab bob --public-key <key>",
			"desk machine user add office alice@example.com --role admin",
			"desk machine invitation list",
		}
	case "user":
		return []string{
			"desk machine user list office",
			"desk machine user add lab bob --public-key <key>    # standalone: a username",
			"desk machine user add office alice@example.com      # managed: an invitation",
			"desk machine user role office alice@example.com admin",
			"desk machine user remove office alice@example.com",
		}
	case "invitation":
		return []string{"desk machine invitation list", "desk machine invitation accept <id>",
			"desk machine invitation decline <id>"}
	case "auth":
		return []string{"desk auth login", "desk auth whoami", "desk auth logout"}
	case "app":
		return []string{"desk app ls office", "desk app register office ./remote-control",
			"desk app disable office remote-control"}
	case "port":
		return []string{"desk port forward office 8080:80", "desk port reverse office 9000:3000"}
	case "vpn":
		return []string{"desk vpn connect office", "desk vpn connect office --route 203.0.113.10 --route example.com",
			"desk vpn disconnect", "desk vpn serve", "desk vpn stop"}
	case "agent":
		return []string{"desk agent ls", "desk agent ls office", "desk agent resume <session-id>",
			"desk agent resume <session-id> --machine office", "desk agent remove <session-id>",
			"desk agent rm <session-id> --machine office --force"}
	case "self":
		return []string{"desk self version", "desk self update"}
	case "standalone":
		return []string{
			"desk serve standalone                       # you, with a password typed in",
			"desk serve standalone --public-key <key>    # you, with a key from desk keygen",
			"desk serve standalone init",
			"desk serve standalone --config deskconn.yaml",
		}
	case "serve":
		return []string{
			"desk serve managed",
			"desk serve standalone                       # you, with a password typed in",
			"desk serve standalone --public-key <key>    # you, with a key from desk keygen",
			"desk serve standalone init",
			"desk serve standalone --config deskconn.yaml",
		}
	default:
		return nil
	}
}

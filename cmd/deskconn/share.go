package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"golang.org/x/term"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/share"
)

type shareCommands struct {
	share  *kingpin.CmdClause
	args   *[]string
	secret *bool
	list   *bool
	all    *bool
	revoke *string
	rules  *shareRuleFlags

	hide    *[]string
	hideAll *bool
}

type shareRuleFlags struct {
	recipients *[]string
	downloads  *int
	from       *string
	until      *string
	expires    *string
}

func shareRules(cmd *kingpin.CmdClause) *shareRuleFlags {
	return &shareRuleFlags{
		recipients: cmd.Flag("for", "Only these users may download it, once signed in (emails, comma-separated). "+
			"Without it, anyone with the link may").Strings(),
		downloads: cmd.Flag("downloads",
			"How many times it may be downloaded (default unlimited; a secret, once)").Int(),
		from:    cmd.Flag("from", "Downloads may start from this time (RFC 3339)").String(),
		until:   cmd.Flag("until", "Downloads may start until this time (RFC 3339)").String(),
		expires: cmd.Flag("expires", "Downloads may start for this long, e.g. 2h or 7d (default 7d)").String(),
	}
}

func registerShareCommands(app *kingpin.Application) *shareCommands {
	cmd := app.Command("share", "Share files, folders and secrets through share.deskconn.com")
	return &shareCommands{
		share: cmd,
		args: cmd.Arg("path", "A path on this machine, or machine:path. With --secret, the secret, or "+
			"several, such as KEY=value pairs").Strings(),
		secret: cmd.Flag("secret", "Share the secrets given, or one read from standard input or typed in. "+
			"A password with = in it shows as a KEY=value pair").Bool(),
		list: cmd.Flag("list", "List your shares available now").Short('l').Bool(),
		all: cmd.Flag("all",
			"With --list, also list shares not available now: scheduled, expired, used up or revoked").Short('a').Bool(),
		revoke: cmd.Flag("revoke", "Revoke a share by ID, as --list lists it: its link stops working").
			PlaceHolder("ID").String(),
		rules: shareRules(cmd),
		hide: cmd.Flag("hide", "With --secret, keys whose values the share page hides until asked "+
			"(comma-separated)").PlaceHolder("KEY").Strings(),
		hideAll: cmd.Flag("hide-all", "With --secret, hide every value until asked").Bool(),
	}
}

func dispatchShareCommand(parsedCmd string, cmds *shareCommands, cfgDirectory string) bool {
	if parsedCmd != cmds.share.FullCommand() {
		return false
	}
	exitOnErr(runShare(cmds, cfgDirectory))
	return true
}

func runShare(cmds *shareCommands, cfgDirectory string) error {
	modes, path := 0, ""
	if len(*cmds.args) > 0 && !*cmds.secret {
		path = (*cmds.args)[0]
	}
	for _, given := range []bool{path != "", *cmds.secret, *cmds.list, *cmds.revoke != ""} {
		if given {
			modes++
		}
	}
	switch {
	case modes != 1:
		return &usageError{msg: "give one of a path, --secret, --list or --revoke"}
	case len(*cmds.args) > 1 && !*cmds.secret:
		return &usageError{msg: "give one path: several need a folder"}
	case (len(*cmds.hide) > 0 || *cmds.hideAll) && !*cmds.secret:
		return &usageError{msg: "--hide and --hide-all go with --secret"}
	case *cmds.all && !*cmds.list:
		return &usageError{msg: "--all goes with --list"}
	case (*cmds.list || *cmds.revoke != "") && cmds.rules.given():
		return &usageError{msg: "--for, --downloads, --from, --until and --expires go with a path or --secret"}
	case *cmds.list:
		return listShares(cfgDirectory, *cmds.all)
	case *cmds.revoke != "":
		if err := deskconn.RevokeShare(context.Background(), cfgDirectory, *cmds.revoke); err != nil {
			return wampError(err)
		}
		fmt.Printf("revoked %s\n", *cmds.revoke)
		return nil
	case *cmds.secret:
		secret, err := readShareSecret(*cmds.args)
		if err != nil {
			return err
		}
		// Its further lines may be more of the value or pairs of their own: which to hide isn't known.
		if len(*cmds.hide) > 0 && strings.Contains(strings.Join(*cmds.args, ""), "\n") {
			return &usageError{msg: "--hide can't tell the keys of a value of several lines: use --hide-all, or pipe it in"}
		}
		visible, err := visibleKeys(secret, *cmds.hide)
		if err != nil {
			return err
		}
		if *cmds.hideAll {
			visible = nil
		}
		return makeShare(cfgDirectory, "", "", secret, visible, cmds.rules)
	}
	machine := ""
	// C:\Users\me\f.txt is a path on this machine, not one on a machine called C.
	if m, p := deskconn.ParseMachinePath(path); deskconn.IsRemotePath(path) && p != "" {
		machine, path = m, p
	}
	return makeShare(cfgDirectory, machine, path, "", nil, cmds.rules)
}

func makeShare(cfgDirectory, machine, path, secret string, visible []string, rules *shareRuleFlags) error {
	options, err := rules.options()
	if err != nil {
		return err
	}
	options.Visible = visible
	shared, err := deskconn.Share(context.Background(), cfgDirectory, machine, path, secret, options)
	if err != nil {
		return wampError(err)
	}
	what := shared.Name
	switch {
	case shared.ContentType == common.ShareContentTypeSecret:
	case shared.Size < 0: // a folder too big to add up
		what = fmt.Sprintf("%s (%s)", shared.Name, shared.ContentType)
	default:
		what = fmt.Sprintf("%s (%s, %s)", shared.Name, shared.ContentType, formatBytes(uint64(shared.Size)))
	}
	who := "anyone with the link"
	if len(options.Recipients) > 0 {
		who = strings.Join(options.Recipients, ", ") + ", once signed in"
	}
	fmt.Fprintf(os.Stderr, "Shared %s with %s. This machine must be online for it to download.\n", what, who)
	fmt.Println(shared.Link)
	return nil
}

func (f *shareRuleFlags) given() bool {
	return len(*f.recipients) > 0 || *f.downloads != 0 || *f.from != "" || *f.until != "" || *f.expires != ""
}

func (f *shareRuleFlags) options() (share.Options, error) {
	var options share.Options
	for _, value := range *f.recipients {
		for _, email := range strings.Split(value, ",") {
			if email = strings.TrimSpace(email); email != "" {
				options.Recipients = append(options.Recipients, email)
			}
		}
	}
	if *f.downloads < 0 {
		return options, &usageError{msg: "--downloads must be positive"}
	}
	options.MaxDownloads = *f.downloads
	var err error
	if *f.from != "" {
		if options.NotBefore, err = time.Parse(time.RFC3339, *f.from); err != nil {
			return options, &usageError{msg: fmt.Sprintf("--from: %v", err)}
		}
	}
	switch {
	case *f.until != "" && *f.expires != "":
		return options, &usageError{msg: "give --until or --expires, not both"}
	case *f.until != "":
		if options.NotAfter, err = time.Parse(time.RFC3339, *f.until); err != nil {
			return options, &usageError{msg: fmt.Sprintf("--until: %v", err)}
		}
	case *f.expires != "":
		duration, err := parseShareDuration(*f.expires)
		if err != nil {
			return options, &usageError{msg: fmt.Sprintf("--expires: %v", err)}
		}
		start := options.NotBefore
		if start.IsZero() {
			start = time.Now()
		}
		options.NotAfter = start.Add(duration)
	}
	return options, nil
}

// parseShareDuration is time.ParseDuration, with days: 7d.
func parseShareDuration(value string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(value, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, errors.New("invalid number of days")
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	duration, err := time.ParseDuration(value)
	if err == nil && duration <= 0 {
		err = errors.New("must be positive")
	}
	return duration, err
}

// readShareSecret is the secrets given, one per line. With none, it reads the secret from standard
// input, or has it typed without echo.
func readShareSecret(given []string) (string, error) {
	var secret []byte
	var err error
	if len(given) > 0 {
		secret = []byte(strings.Join(given, "\n"))
	} else if term.IsTerminal(int(os.Stdin.Fd())) { // #nosec
		fmt.Fprint(os.Stderr, "Secret: ")
		secret, err = term.ReadPassword(int(os.Stdin.Fd())) // #nosec
		fmt.Fprint(os.Stderr, "\r\n")
	} else {
		secret, err = io.ReadAll(io.LimitReader(os.Stdin, share.MaxSecret+1))
	}
	if err != nil {
		return "", err
	}
	text := strings.TrimSuffix(strings.TrimSuffix(string(secret), "\n"), "\r")
	switch {
	case text == "" || slices.Contains(given, ""):
		return "", &usageError{msg: "the secret can't be empty"}
	case len(text) > share.MaxSecret:
		return "", &usageError{msg: fmt.Sprintf("the secret can't be over %d bytes", share.MaxSecret)}
	}
	return text, nil
}

// visibleKeys is the keys of secret's KEY=value lines but those --hide names, each of which must
// be one. The machine is told what to show, not what to hide: one too old to know hides it all.
func visibleKeys(secret string, hide []string) ([]string, error) {
	var keys, hidden []string
	for line := range strings.Lines(secret) {
		line = strings.TrimSpace(line)
		if key, value, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
			// The lines a quoted value goes on for would be taken for keys, and shown.
			if len(hide) > 0 && unclosedQuote(value) {
				return nil, &usageError{msg: fmt.Sprintf("--hide: the quote %s's value starts with isn't closed on its line: "+
					"use --hide-all", key)}
			}
			keys = append(keys, key)
		}
	}
	for _, value := range hide {
		for _, key := range strings.Split(value, ",") {
			if key = strings.TrimSpace(key); !slices.Contains(keys, key) {
				return nil, &usageError{msg: fmt.Sprintf("--hide: the secret has no %s=value", key)}
			}
			hidden = append(hidden, key)
		}
	}
	return slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(hidden, key) }), nil
}

// unclosedQuote reports whether value starts with a quote that doesn't end on its line.
func unclosedQuote(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || !strings.ContainsRune("\"'`", rune(value[0])) {
		return false
	}
	rest := value[1:]
	if value[0] == '"' {
		rest = strings.NewReplacer(`\\`, "", `\"`, "").Replace(rest)
	}
	return !strings.Contains(rest, value[:1])
}

func listShares(cfgDirectory string, all bool) error {
	items, err := deskconn.ListShares(context.Background(), cfgDirectory)
	if err != nil {
		return wampError(err)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tNAME\tMACHINE\tFOR\tDOWNLOADS\tSTATUS\tUNTIL")
	for _, item := range items {
		if !all && item.Status != "available" {
			continue
		}
		who := "anyone with the link"
		if len(item.Recipients) > 0 {
			who = strings.Join(item.Recipients, ",")
		}
		downloads := strconv.Itoa(item.Downloads)
		if item.MaxDownloads != nil {
			downloads += "/" + strconv.Itoa(*item.MaxDownloads)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", item.ID, item.Name, item.DesktopName, who, downloads,
			item.Status, item.NotAfter.Local().Format("2006-01-02 15:04"))
	}
	return w.Flush()
}

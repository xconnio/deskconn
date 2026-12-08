package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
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
	path   *string
	secret *bool
	list   *bool
	all    *bool
	revoke *string
	rules  *shareRuleFlags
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
		share:  cmd,
		path:   cmd.Arg("path", "A path on this machine, or machine:path").String(),
		secret: cmd.Flag("secret", "Share a secret, read from standard input or typed in").Bool(),
		list:   cmd.Flag("list", "List your shares available now").Short('l').Bool(),
		all: cmd.Flag("all",
			"With --list, also list shares not available now: scheduled, expired, used up or revoked").Short('a').Bool(),
		revoke: cmd.Flag("revoke", "Revoke a share by ID, as --list lists it: its link stops working").
			PlaceHolder("ID").String(),
		rules: shareRules(cmd),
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
	modes := 0
	for _, given := range []bool{*cmds.path != "", *cmds.secret, *cmds.list, *cmds.revoke != ""} {
		if given {
			modes++
		}
	}
	switch {
	case modes != 1:
		return &usageError{msg: "give one of a path, --secret, --list or --revoke"}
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
		secret, err := readShareSecret()
		if err != nil {
			return err
		}
		return makeShare(cfgDirectory, "", "", secret, cmds.rules)
	}
	machine, path := "", *cmds.path
	// C:\Users\me\f.txt is a path on this machine, not one on a machine called C.
	if m, p := deskconn.ParseMachinePath(path); deskconn.IsRemotePath(path) && p != "" {
		machine, path = m, p
	}
	return makeShare(cfgDirectory, machine, path, "", cmds.rules)
}

func makeShare(cfgDirectory, machine, path, secret string, rules *shareRuleFlags) error {
	options, err := rules.options()
	if err != nil {
		return err
	}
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

// readShareSecret reads the secret from standard input, or has it typed without echo.
func readShareSecret() (string, error) {
	var secret []byte
	var err error
	if term.IsTerminal(int(os.Stdin.Fd())) { // #nosec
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
	case text == "":
		return "", &usageError{msg: "the secret can't be empty"}
	case len(text) > share.MaxSecret:
		return "", &usageError{msg: fmt.Sprintf("the secret can't be over %d bytes", share.MaxSecret)}
	}
	return text, nil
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

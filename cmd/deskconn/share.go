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
	path   *kingpin.CmdClause
	secret *kingpin.CmdClause
	ls     *kingpin.CmdClause
	lsAll  *bool
	revoke *kingpin.CmdClause

	pathTarget  *string
	pathRules   *shareRuleFlags
	secretRules *shareRuleFlags
	revokeID    *string
}

type shareRuleFlags struct {
	recipients *[]string
	downloads  *int
	from       *string
	until      *string
	expires    *string
}

func shareRules(cmd *kingpin.CmdClause, downloadsHelp string) *shareRuleFlags {
	return &shareRuleFlags{
		recipients: cmd.Flag("for", "Only these users may download it, once signed in (emails, comma-separated). "+
			"Without it, anyone with the link may").Strings(),
		downloads: cmd.Flag("downloads", downloadsHelp).Int(),
		from:      cmd.Flag("from", "Downloads may start from this time (RFC 3339)").String(),
		until:     cmd.Flag("until", "Downloads may start until this time (RFC 3339)").String(),
		expires:   cmd.Flag("expires", "Downloads may start for this long, e.g. 2h or 7d (default 7d)").String(),
	}
}

func registerShareCommands(app *kingpin.Application) *shareCommands {
	shareCmd := app.Command("share", "Share files, folders and secrets through share.deskconn.com")
	cmds := &shareCommands{}

	cmds.path = shareCmd.Command("path", "Share a file or folder (the default: desk share <path>)").Default()
	cmds.pathTarget = cmds.path.Arg("path", "A path on this machine, or machine:path").Required().String()
	cmds.pathRules = shareRules(cmds.path, "How many times it may be downloaded (default unlimited)")

	cmds.secret = shareCmd.Command("secret", "Share a secret, read from standard input or typed in")
	cmds.secretRules = shareRules(cmds.secret, "How many times it may be revealed (default 1)")

	cmds.ls = shareCmd.Command("ls", "List your shares available now")
	cmds.lsAll = cmds.ls.Flag("all",
		"Also list shares not available now: scheduled, expired, used up or revoked").Short('a').Bool()

	cmds.revoke = shareCmd.Command("revoke", "Revoke a share: its link stops working")
	cmds.revokeID = cmds.revoke.Arg("id", "Share ID, as desk share ls lists it (after --, if it starts with -)").
		Required().String()
	return cmds
}

func dispatchShareCommand(parsedCmd string, cmds *shareCommands, cfgDirectory string) bool {
	switch parsedCmd {
	case cmds.path.FullCommand():
		machine, path := "", *cmds.pathTarget
		// C:\Users\me\f.txt is a path on this machine, not one on a machine called C.
		if m, p := deskconn.ParseMachinePath(path); deskconn.IsRemotePath(path) && p != "" {
			machine, path = m, p
		}
		exitOnErr(makeShare(cfgDirectory, machine, path, "", cmds.pathRules))
	case cmds.secret.FullCommand():
		secret, err := readShareSecret()
		exitOnErr(err)
		exitOnErr(makeShare(cfgDirectory, "", "", secret, cmds.secretRules))
	case cmds.ls.FullCommand():
		exitOnErr(listShares(cfgDirectory, *cmds.lsAll))
	case cmds.revoke.FullCommand():
		exitOnErr(deskconn.RevokeShare(context.Background(), cfgDirectory, *cmds.revokeID))
		fmt.Printf("revoked %s\n", *cmds.revokeID)
	default:
		return false
	}
	return true
}

func makeShare(cfgDirectory, machine, path, secret string, rules *shareRuleFlags) error {
	options, err := rules.options()
	if err != nil {
		return err
	}
	shared, err := deskconn.Share(context.Background(), cfgDirectory, machine, path, secret, options)
	if err != nil {
		return err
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
		return err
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

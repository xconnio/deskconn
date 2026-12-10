package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/kingpin/v2"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/xconn/bindings/go"
)

// featureKind is the kind of what's a feature rather than an app (see ProcedureFeaturesList).
const featureKind = "feature"

// setupDaemonWait is how long desk setup waits for the daemon, which the installer may have
// only just started.
const setupDaemonWait = 15 * time.Second

type setupCommand struct {
	cmd      *kingpin.CmdClause
	enable   *string
	all      *bool
	none     *bool
	ifNeeded *bool
}

func registerSetupCommand(app *kingpin.Application) *setupCommand {
	cmd := app.Command("setup", "Choose the apps and features this machine serves: everything is off until enabled")
	return &setupCommand{
		cmd: cmd,
		enable: cmd.Flag("enable", "Enable exactly these, by id (comma-separated), and disable the rest").
			PlaceHolder("IDS").String(),
		all:      cmd.Flag("all", "Enable everything").Bool(),
		none:     cmd.Flag("none", "Disable everything").Bool(),
		ifNeeded: cmd.Flag("if-needed", "Only ask if this machine hasn't been set up yet").Hidden().Bool(),
	}
}

func dispatchSetupCommand(parsedCmd string, c *setupCommand, cfgDirectory string) bool {
	if parsedCmd != c.cmd.FullCommand() {
		return false
	}
	exitOnErr(runSetup(cfgDirectory, c))
	return true
}

// feature is one entry of ProcedureFeaturesList's apps.
type feature struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Description string   `json:"description"`
	Enabled     bool     `json:"enabled"`
	Requires    []string `json:"requires"`
}

type features struct {
	Configured bool      `json:"configured"`
	Apps       []feature `json:"apps"`
}

func runSetup(cfgDirectory string, c *setupCommand) error {
	given := 0
	for _, set := range []bool{*c.enable != "", *c.all, *c.none} {
		if set {
			given++
		}
	}
	if given > 1 {
		return &usageError{msg: "give only one of --enable, --all and --none"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), setupDaemonWait)
	defer cancel()
	session, err := connectDaemonWaiting(ctx, cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = session.Leave() }()

	current, err := listFeatures(session)
	if err != nil {
		return err
	}
	if *c.ifNeeded && current.Configured {
		return nil
	}

	states := map[string]bool{}
	switch {
	case *c.all || *c.none:
		for _, f := range current.Apps {
			states[f.ID] = *c.all
		}
	case *c.enable != "":
		for _, f := range current.Apps {
			states[f.ID] = false
		}
		for _, id := range strings.Split(*c.enable, ",") {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if !slices.ContainsFunc(current.Apps, func(f feature) bool { return f.ID == id }) {
				return &usageError{msg: fmt.Sprintf("no app or feature %q here: it's one of %s", id, featureIDs(current))}
			}
			states[id] = true
		}
	default:
		if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) { // #nosec
			printFeatures(current)
			return &usageError{msg: "run desk setup in a terminal to choose, or pass --enable, --all or --none"}
		}
		chosen, ok, err := chooseFeatures(current)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Println("Nothing changed.")
			return nil
		}
		states = chosen
	}

	updated, err := setFeatures(session, states)
	if err != nil {
		return err
	}
	printEnabled(updated)
	return nil
}

// connectDaemonWaiting connects to the local daemon, waiting for it to start until ctx ends.
func connectDaemonWaiting(ctx context.Context, cfgDirectory string) (*xconn.Session, error) {
	for {
		session, err := connectivity.ConnectDaemon(ctx, cfgDirectory)
		if err == nil {
			return session, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func listFeatures(session *xconn.Session) (features, error) {
	return featuresCall(session.Call(common.ProcedureFeaturesList).Send())
}

func setFeatures(session *xconn.Session, states map[string]bool) (features, error) {
	data, err := json.Marshal(states)
	if err != nil {
		return features{}, err
	}
	return featuresCall(session.Call(common.ProcedureFeaturesSet).Arg(data).Send())
}

func featuresCall(resp *xconn.Result) (features, error) {
	var result features
	if resp.Err != nil {
		var application *xconn.Error
		if errors.As(resp.Err, &application) && application.URI == common.ErrNoSuchProcedure {
			return result, errors.New("the daemon running here is older than desk: restart it (or run desk self update)")
		}
		return result, wampError(resp.Err)
	}
	data, err := resp.ArgBytes(0)
	if err != nil {
		return result, err
	}
	return result, json.Unmarshal(data, &result)
}

func featureIDs(f features) string {
	ids := make([]string, 0, len(f.Apps))
	for _, a := range f.Apps {
		ids = append(ids, a.ID)
	}
	return strings.Join(ids, ", ")
}

func printFeatures(f features) {
	for _, a := range f.Apps {
		state := "off"
		if a.Enabled {
			state = "on"
		}
		fmt.Printf("  %-3s  %-18s %s\n", state, a.ID, a.Description)
	}
}

func printEnabled(f features) {
	var on []string
	for _, a := range f.Apps {
		if a.Enabled {
			on = append(on, a.ID)
		}
	}
	if len(on) == 0 {
		fmt.Println("Nothing is enabled: this machine serves no apps or features. Run desk setup to change that.")
		return
	}
	fmt.Printf("Enabled: %s.\nEverything else is off. Run desk setup again to change it.\n", strings.Join(on, ", "))
}

// setupNotConfigured reports whether this machine runs the daemon but no one chose what it
// serves yet, read from the daemon's capabilities.json without asking it.
func setupNotConfigured(cfgDirectory string) bool {
	if _, err := os.Stat(filepath.Join(cfgDirectory, "deskconn.sock")); err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(cfgDirectory, "capabilities.json"))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	var file struct {
		Configured bool `json:"configured"`
	}
	return json.Unmarshal(data, &file) != nil || !file.Configured
}

// hintSetup reminds, on a terminal, that this machine serves nothing until desk setup.
func hintSetup(cfgDirectory string) {
	if !term.IsTerminal(int(os.Stderr.Fd())) || !setupNotConfigured(cfgDirectory) { // #nosec
		return
	}
	fmt.Fprintln(os.Stderr, "note: this machine serves no apps or features yet: run desk setup to choose them")
}

// chooseFeatures shows f as a checklist and returns what was chosen, or ok false if it was
// cancelled.
func chooseFeatures(f features) (map[string]bool, bool, error) {
	m := newChecklist(f)
	result, err := tea.NewProgram(m).Run()
	if err != nil {
		return nil, false, err
	}
	m = result.(*checklist)
	if !m.done {
		return nil, false, nil
	}
	states := map[string]bool{}
	for _, item := range m.items {
		states[item.ID] = item.Enabled
	}
	return states, true, nil
}

// newChecklist lists f's apps, then its features, each in the daemon's order. On a machine
// that wasn't set up yet everything starts ticked; otherwise what's enabled is.
func newChecklist(f features) *checklist {
	items := slices.Clone(f.Apps)
	slices.SortStableFunc(items, func(a, b feature) int {
		return boolOrder(a.Kind == featureKind) - boolOrder(b.Kind == featureKind)
	})
	if !f.Configured {
		for i := range items {
			items[i].Enabled = true
		}
	}
	return &checklist{items: items}
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

// checklist is desk setup's list: apps, then features, each with a box to tick.
type checklist struct {
	items  []feature
	cursor int
	done   bool
}

func (m *checklist) Init() tea.Cmd { return nil }

func (m *checklist) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	switch key.String() {
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.items)-1 {
			m.cursor++
		}
	case " ", "x":
		m.set(m.cursor, !m.items[m.cursor].Enabled)
	case "a":
		for i := range m.items {
			m.items[i].Enabled = true
		}
	case "n":
		for i := range m.items {
			m.items[i].Enabled = false
		}
	case "enter":
		m.done = true
		return m, tea.Quit
	case "q", "esc", "ctrl+c":
		return m, tea.Quit
	}
	return m, nil
}

// set ticks or unticks item i: ticking also ticks what it requires, unticking unticks what
// requires it.
func (m *checklist) set(i int, enabled bool) {
	m.items[i].Enabled = enabled
	for changed := true; changed; {
		changed = false
		for j := range m.items {
			for _, required := range m.items[j].Requires {
				k := slices.IndexFunc(m.items, func(f feature) bool { return f.ID == required })
				if k < 0 {
					continue
				}
				if enabled && m.items[j].Enabled && !m.items[k].Enabled {
					m.items[k].Enabled, changed = true, true
				}
				if !enabled && !m.items[k].Enabled && m.items[j].Enabled {
					m.items[j].Enabled, changed = false, true
				}
			}
		}
	}
}

func (m *checklist) View() string {
	if m.done {
		return ""
	}
	faint := lipgloss.NewStyle().Faint(true)
	bold := lipgloss.NewStyle().Bold(true)
	var b strings.Builder
	b.WriteString(bold.Render("Choose what this machine serves. Anything unticked stays off.") + "\n")
	kind := ""
	for i, item := range m.items {
		if item.Kind != kind {
			kind = item.Kind
			heading := "Apps"
			if kind == featureKind {
				heading = "Features"
			}
			b.WriteString("\n" + bold.Render(heading) + "\n")
		}
		cursor, box := "  ", "[ ]"
		if i == m.cursor {
			cursor = "> "
		}
		if item.Enabled {
			box = "[x]"
		}
		line := fmt.Sprintf("%s%s %-22s", cursor, box, item.Name)
		description := item.Description
		if len(item.Requires) > 0 {
			description = strings.TrimSpace(description + " (needs " + strings.Join(item.Requires, ", ") + ")")
		}
		b.WriteString(line + faint.Render(description) + "\n")
	}
	b.WriteString("\n" + faint.Render("↑/↓ move · space toggle · a all · n none · enter save · q cancel") + "\n")
	return b.String()
}

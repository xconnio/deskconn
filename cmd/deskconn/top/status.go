package top

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
)

const (
	// topStatusInterval is how often the connected machines listed are checked.
	topStatusInterval = 5 * time.Second
	// topOfflineInterval is how often the others are, which takes connecting to them.
	topOfflineInterval = 30 * time.Second
)

// topStatus is whether a machine answered when last checked.
type topStatus struct {
	checking bool // a check is under way
	checked  bool
	at       time.Time // when it was checked
	rtt      time.Duration
	err      error
}

type (
	topStatusMsg struct {
		realm string
		rtt   time.Duration
		err   error
	}
	topStatusTickMsg struct{}
)

func topStatusTick() tea.Cmd {
	return tea.Tick(topStatusInterval, func(time.Time) tea.Msg { return topStatusTickMsg{} })
}

// checkMachines pings every machine, which also has the daemon connect to it, so that
// opening it doesn't have to. Unless all is set, those not connected are only checked now
// and then.
func (m *Model) checkMachines(all bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, entry := range (&topMachinesView{}).entries(m) {
		realm := entry.target().realm
		status := m.status[realm]
		_, connected := m.connected[realm]
		if status.checking || !all && !connected && time.Since(status.at) < topOfflineInterval {
			continue
		}
		up := status.up()
		status.checking = true
		m.status[realm] = status
		cmds = append(cmds, func() tea.Msg {
			// The first ping may have to connect: the second is the round trip.
			if !up {
				if err := m.remote.Ping(realm); err != nil {
					return topStatusMsg{realm: realm, err: err}
				}
			}
			start := time.Now()
			err := m.remote.Ping(realm)
			return topStatusMsg{realm: realm, rtt: time.Since(start), err: err}
		})
	}
	return tea.Batch(cmds...)
}

// setStatus takes the outcome of a check, updating the connections if it made one.
func (m *Model) setStatus(msg topStatusMsg) tea.Cmd {
	if errors.Is(msg.err, connectivity.ErrDaemonUnavailable) {
		delete(m.status, msg.realm) // says nothing about the machine
		return nil
	}
	connected := m.status[msg.realm].up()
	m.status[msg.realm] = topStatus{checked: true, at: time.Now(), rtt: msg.rtt, err: msg.err}
	if connected == (msg.err == nil) {
		return nil
	}
	return m.fetchConnected()
}

func (s topStatus) up() bool { return s.checked && s.err == nil }

// cell is the status as the machine list shows it.
func (s topStatus) cell() string {
	switch {
	case s.up():
		return fmt.Sprintf("● %dms", max(1, s.rtt.Milliseconds()))
	case s.checked && strings.Contains(s.err.Error(), deskconn.ErrAuthenticationFailed):
		return "✗ login refused"
	case s.checked && strings.Contains(s.err.Error(), "offline"):
		return "○ offline"
	case s.checked:
		return "○ unreachable"
	case s.checking:
		return "… checking"
	default:
		return ""
	}
}

func (m *Model) statusStyle(s topStatus) lipgloss.Style {
	switch {
	case s.up():
		return m.styles.good
	case s.checked:
		return m.styles.dim
	default:
		return m.styles.text
	}
}

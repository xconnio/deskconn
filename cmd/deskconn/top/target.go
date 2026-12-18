package top

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/xconn/bindings/go"
)

// topTarget is a machine desk top acts on: a managed one of the account's, or a standalone one.
type topTarget struct {
	name       string
	realm      string
	standalone string // the standalone machine's name, or "" for a managed machine
}

func machineTarget(machine common.Machine) topTarget {
	return topTarget{name: machine.Name, realm: machine.Realm}
}

func standaloneTarget(machine common.StandaloneMachine) topTarget {
	return topTarget{name: machine.Name, realm: common.StandaloneMachineRealm(machine.Name), standalone: machine.Name}
}

// fetchConnected asks the local daemon which machines it holds connections to. Without a
// daemon, the list just shows no connections.
func (m *Model) fetchConnected() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		session, err := connectivity.ConnectDaemon(ctx, m.cfgDirectory)
		if err != nil {
			return topConnectedMsg{}
		}
		defer func() { _ = session.Leave() }()
		resp := session.Call(common.ProcedureConnectedMachines).SendContext(ctx)
		if resp.Err != nil || len(resp.Args) == 0 {
			return topConnectedMsg{daemonUp: true}
		}
		connected, _ := resp.Args[0].(map[string]any)
		direct := map[string]bool{}
		if realms, err := resp.ArgList(1); err == nil {
			for _, realm := range realms {
				direct[realm.StringOr("")] = true
			}
		}
		return topConnectedMsg{connected: connected, direct: direct, daemonUp: true}
	}
}

// ping times a call to target's machine.
func (m *Model) ping(target topTarget) tea.Cmd {
	return tea.Batch(m.setFlash("Pinging "+target.name+"…", false), func() tea.Msg {
		start := time.Now()
		err := m.remote.Ping(target.realm)
		return topPingMsg{target: target, rtt: time.Since(start), err: err}
	})
}

// shell opens a shell on target in the terminal, which desk top hands over until it ends.
func (m *Model) shell(target topTarget) tea.Cmd {
	shell := &topShell{target: target, cfgDirectory: m.cfgDirectory}
	return tea.Exec(shell, func(err error) tea.Msg { return topShellDoneMsg{target: target, err: err} })
}

// topShell runs a shell on a machine, as desk shell does, in the terminal tea.Exec hands it.
type topShell struct {
	target       topTarget
	cfgDirectory string
	stdout       io.Writer
}

func (s *topShell) SetStdin(io.Reader)    {}
func (s *topShell) SetStdout(w io.Writer) { s.stdout = w }
func (s *topShell) SetStderr(io.Writer)   {}

func (s *topShell) Run() error {
	// A clear screen, the shell's own output starting at the top.
	_, _ = fmt.Fprintf(s.stdout, "\x1b[2J\x1b[HConnecting to %s…\r\n", s.target.name)
	err := deskconn.RunShell(context.Background(), "", s.target.realm, s.cfgDirectory)
	// An interactive shell exits with its last command's status, which isn't the shell failing.
	var exited *deskconn.ExitError
	if errors.As(err, &exited) {
		return nil
	}
	return err
}

// Remote is what desk top does on machines, each named by its realm.
type Remote interface {
	// Call calls one of the machine's encrypted procedures with args, as JSON, decoding what
	// it returns into result.
	Call(realm, procedure string, args, result any) error
	Ping(realm string) error
	// Logs streams the machine's logs of source (a service or file, or "" for the system
	// journal), following them, to out until ctx is done.
	Logs(ctx context.Context, realm, source string, out io.Writer) error
	// Forward forwards connections to port listen to port to until ctx is done: from this
	// machine to the remote one, or, if reverse, from the remote one to this one.
	Forward(ctx context.Context, realm string, reverse bool, listen, to string) error
	// Close closes the connection to the local daemon that Call and Ping keep.
	Close()
}

// topSessions are the real Remote. Calls go through the local daemon, on its connection to the
// machine: direct once XConn has a direct path, and with the keys already exchanged.
type topSessions struct {
	cfgDirectory string

	mu     sync.Mutex
	daemon *xconn.Session  // to the local daemon, or nil if not connected yet
	ready  map[string]bool // the realms whose machines the daemon has been asked to connect to
	// proxying lets one call at a time through the daemon to each realm's machine: on a
	// connection it hasn't used yet, calls at once each exchange keys, and all but the
	// last are refused for theirs.
	proxying map[string]*sync.Mutex
}

func newTopSessions(cfgDirectory string) *topSessions {
	return &topSessions{cfgDirectory: cfgDirectory, ready: map[string]bool{}, proxying: map[string]*sync.Mutex{}}
}

const (
	// topConnectTimeout bounds a call through the daemon, which may have to connect to the
	// machine first.
	topConnectTimeout = 15 * time.Second
	// topCallTimeout bounds a call to a machine the daemon is connected to, waiting for the
	// calls before it included, so that a lost connection shows soon.
	topCallTimeout = 5 * time.Second
	// topDaemonTimeout bounds connecting to the local daemon.
	topDaemonTimeout = 2 * time.Second
)

// viaDaemon returns the local daemon's session, which calls to machines go through.
func (s *topSessions) viaDaemon() (*xconn.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.daemon != nil && s.daemon.Connected() {
		return s.daemon, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), topDaemonTimeout)
	defer cancel()
	daemon, err := connectivity.ConnectDaemon(ctx, s.cfgDirectory)
	if err != nil {
		s.daemon = nil
		return nil, err
	}
	s.daemon = daemon
	return daemon, nil
}

// proxy calls procedure on realm's machine through the daemon, having it connect to the
// machine first if it hasn't yet: calls at once would each have it connect, the last
// connection replacing the others under the calls on them.
func (s *topSessions) proxy(daemon *xconn.Session, realm, procedure string, args ...any) (*xconn.Result, error) {
	s.mu.Lock()
	proxying := s.proxying[realm]
	if proxying == nil {
		proxying = &sync.Mutex{}
		s.proxying[realm] = proxying
	}
	ready := s.ready[realm]
	s.mu.Unlock()

	timeout := topCallTimeout
	if !ready {
		timeout = topConnectTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	proxying.Lock()
	defer proxying.Unlock()
	if !ready {
		if err := daemon.Call(common.ProcedureConnect).Args(realm).SendContext(ctx).Err; err != nil {
			return nil, err
		}
	}
	resp := daemon.Call(procedure).Args(args...).SendContext(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()
	// After a failure, have it connect again first, in case it lost the connection.
	s.ready[realm] = resp.Err == nil
	if resp.Err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("no answer in %s", timeout)
	}
	return resp, resp.Err
}

func (s *topSessions) Call(realm, procedure string, args, result any) error {
	payload := []byte{}
	if args != nil {
		var err error
		if payload, err = json.Marshal(args); err != nil {
			return err
		}
	}
	daemon, err := s.viaDaemon()
	if err != nil {
		return err
	}
	resp, err := s.proxy(daemon, realm, common.ProcedureProxyFileOp, realm, procedure, payload)
	if err != nil {
		return err
	}
	data, err := resp.ArgBytes(0)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, result)
}

func (s *topSessions) Ping(realm string) error {
	daemon, err := s.viaDaemon()
	if err != nil {
		return err
	}
	_, err = s.proxy(daemon, realm, common.ProcedureProxyPing, realm)
	return err
}

func (s *topSessions) Logs(ctx context.Context, realm, source string, out io.Writer) error {
	return deskconn.RunLogs(ctx, "", realm, s.cfgDirectory, source, true, topLogTail, "", out)
}

func (s *topSessions) Forward(ctx context.Context, realm string, reverse bool, listen, to string) error {
	if reverse {
		return deskconn.RunPortReverse(ctx, "", realm, s.cfgDirectory, listen, to)
	}
	return deskconn.RunPortForward(ctx, "", realm, s.cfgDirectory, to, listen)
}

func (s *topSessions) Close() {
	s.mu.Lock()
	daemon := s.daemon
	s.daemon = nil
	s.mu.Unlock()
	if daemon != nil {
		_ = daemon.Leave()
	}
}

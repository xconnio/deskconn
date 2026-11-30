package userd

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"time"

	pty "github.com/aymanbagabas/go-pty"

	"github.com/xconnio/deskconn/internal/common"
)

// newShellStreamID generates a random ID for a new shell connection. No
// rekeying is needed on migration -- the ID just stays the same across the
// transport swap.
func newShellStreamID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type quicShellTransport struct {
	stream  net.Conn
	sendKey []byte
}

func (t *quicShellTransport) writeOutput(plaintext []byte) error {
	envelope, err := common.BuildShellEnvelope(common.ShellMsgData, plaintext, t.sendKey)
	if err != nil {
		return err
	}
	return common.WriteFrame(t.stream, envelope)
}

func (t *quicShellTransport) writeExit(code int) error {
	msg := common.ShellControlMsg{Op: common.ShellOpExit, ExitCode: &code}
	envelope, err := common.BuildShellEnvelope(common.ShellMsgControl, common.MustJSON(msg), t.sendKey)
	if err != nil {
		return err
	}
	return common.WriteFrame(t.stream, envelope)
}

func (t *quicShellTransport) close() error { return t.stream.Close() }

// beginShellSession handles a connection's first control message: claims an
// existing PTY via a valid migration token (ShellOpMigrate), or
// creates a new one (ShellOpSize) running ctrl.Command (or an
// interactive bash shell if empty -- this same protocol serves both `shell`
// and `exec`), issuing a fresh migration token for it.
// Returns a non-nil error if the request was invalid or the command failed
// to start (e.g. exec given a nonexistent command) -- the caller should
// report it to the client and then close the connection. On success, the
// caller must call startReader only after it has sent the ack: for a fresh
// session this is what starts the PTY's output reader, and calling it any
// earlier would let output race ahead of (and be mistaken by the client
// for) the ack itself. Migrating a session returns a no-op startReader,
// since its output reader is already running from before. Shared by both
// transports.
func (p *interactiveShellSession) beginShellSession(owner string, ctrl common.ShellControlMsg,
	transport shellTransport) (shellID, migrationToken string, ptmx pty.Pty, startReader func(), err error) {
	if ctrl.Op == common.ShellOpMigrate {
		ps, existingPtmx, ok := p.claimMigration(owner, ctrl.OldID, ctrl.Token)
		if !ok {
			return "", "", nil, nil, fmt.Errorf("invalid or expired migration token")
		}
		ps.mu.Lock()
		ps.transport = transport
		ps.mu.Unlock()
		return ctrl.OldID, "", existingPtmx, func() {}, nil
	}

	interactive := ctrl.Command == ""
	command := ctrl.Command
	if command == "" {
		command = defaultShell()
	}
	dir := ctrl.Dir
	if dir == "" && ctrl.PrevShell != "" {
		dir, _ = p.resolveStartDir(ctrl.PrevShell)
	}
	shellID = newShellStreamID()
	newPt, startReader, err := p.startPtySession(transport, shellID, p.agentSockForAuthID(owner), dir,
		command, ctrl.Cols, ctrl.Rows, interactive, ctrl.Args...)
	if err != nil {
		return "", "", nil, nil, err
	}
	return shellID, p.issueMigrationToken(shellID, owner), newPt, startReader, nil
}

// claimMigration uses up shellID's migration token if token matches it, hasn't expired and
// owner is the caller that opened the shell, returning the shell to move. Checking and
// removing the token is one step, so a token moves a shell once even when requests race.
func (p *interactiveShellSession) claimMigration(owner, shellID, token string) (*ptySession, pty.Pty, bool) {
	p.Lock()
	defer p.Unlock()
	expected, tokenOK := p.migrationTokens[shellID]
	ps, psOK := p.sessions[shellID]
	existingPtmx, ptmxOK := p.ptmx[shellID]
	valid := tokenOK && psOK && ptmxOK && time.Since(expected.issuedAt) <= migrationTokenTTL &&
		subtle.ConstantTimeCompare([]byte(token), []byte(expected.value)) == 1 &&
		subtle.ConstantTimeCompare([]byte(owner), []byte(expected.owner)) == 1
	if !valid {
		return nil, nil, false
	}
	delete(p.migrationTokens, shellID)
	return ps, existingPtmx, true
}

// beginShellSession starts a shell session for owner, the authenticated caller, unless the
// terminal app is disabled.
func (d *Deskconn) beginShellSession(owner string, ctrl common.ShellControlMsg, transport shellTransport) (
	shellID, token string, ptmx pty.Pty, startReader func(), err error) {
	if err := d.capabilities.check(terminalAppID); err != nil {
		return "", "", nil, nil, err
	}
	return d.shellSession.beginShellSession(owner, ctrl, transport)
}

// handleQUICShellStream serves one shell over an RPC byte stream: key
// exchange, beginShellSession on the first control message, then a read
// loop dispatching every further control/data envelope until it closes.
func (d *Deskconn) handleQUICShellStream(stream net.Conn, caller string) {
	defer stream.Close()

	_ = stream.SetReadDeadline(time.Now().Add(common.ShellIdleTimeout))
	sendKey, receiveKey, err := streamServerKeyExchange(stream)
	if err != nil {
		return
	}

	frame, err := common.ReadFrame(stream)
	if err != nil {
		return
	}
	kind, plaintext, err := common.DecryptEnvelope(frame, receiveKey)
	if err != nil || kind != common.ShellMsgControl {
		return
	}
	var ctrl common.ShellControlMsg
	if err := json.Unmarshal(plaintext, &ctrl); err != nil {
		return
	}

	transport := &quicShellTransport{stream: stream, sendKey: sendKey}
	shellID, token, ptmx, startReader, err := d.beginShellSession(caller, ctrl, transport)
	ackMsg := common.ShellControlMsg{ShellID: shellID, Token: token}
	if err != nil {
		ackMsg = common.ShellControlMsg{Error: err.Error()}
	}
	if ack, buildErr := common.BuildShellEnvelope(common.ShellMsgControl,
		common.MustJSON(ackMsg), sendKey); buildErr == nil {
		_ = common.WriteFrame(stream, ack)
	}
	if err != nil {
		return
	}
	startReader()

	for {
		_ = stream.SetReadDeadline(time.Now().Add(common.ShellIdleTimeout))
		frame, err := common.ReadFrame(stream)
		if err != nil {
			d.shellSession.endShellInput(shellID, transport)
			return
		}
		kind, plaintext, err := common.DecryptEnvelope(frame, receiveKey)
		if err != nil {
			continue
		}
		switch kind {
		case common.ShellMsgControl:
			var next common.ShellControlMsg
			if json.Unmarshal(plaintext, &next) == nil && next.Op == common.ShellOpSize {
				_ = ptmx.Resize(int(next.Cols), int(next.Rows))
			}
		case common.ShellMsgData:
			_, _ = ptmx.Write(plaintext)
		}
	}
}

// endShellInput cleans up the PTY if this transport still owns it (a real
// disconnect); if the session already migrated to another transport, it's
// a no-op.
func (p *interactiveShellSession) endShellInput(shellID string, transport shellTransport) {
	p.Lock()
	ps, ok := p.sessions[shellID]
	p.Unlock()
	if !ok {
		return
	}
	ps.mu.Lock()
	stillOwns := ps.transport == transport
	ps.mu.Unlock()
	if stillOwns {
		p.cleanupShellID(shellID)
	}
}

//go:build linux || darwin

package userd_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/userd"
)

const otherOwner = "other-authid"

// followedAccess is the record of revoked access, in cfg, that d follows.
func followedAccess(t *testing.T, d *userd.Deskconn, cfg string) *connectivity.Access {
	t.Helper()
	access, err := connectivity.OpenAccess(filepath.Join(cfg, "revoked-access.json"))
	require.NoError(t, err)
	d.FollowAccess(access)
	return access
}

// detachedTerminal creates a session for caller and detaches from it.
func detachedTerminal(t *testing.T, d *userd.Deskconn, caller string) string {
	t.Helper()
	ts, reply, err := openTerminal(t, d, caller, createTerminal())
	require.NoError(t, err)
	s := watchTerminal(ts)
	askPID(t, ts, s, "detached")
	ts.Close()
	return reply.Session
}

// sessionsOnDisk counts the sessions with a record in cfg, whoever's they are.
func sessionsOnDisk(t *testing.T, cfg string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(cfg, "terminals"))
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	count := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			count++
		}
	}
	return count
}

func requireDenied(t *testing.T, d *userd.Deskconn, caller string, req common.TerminalControlMsg) {
	t.Helper()
	_, _, err := openTerminal(t, d, caller, req)
	require.True(t, deskconn.IsTerminalError(err, common.TerminalErrDenied), "%v refused: %v", req.Op, err)
}

// Revoking a user's access ends their sessions, attached and detached, and refuses them from
// then on; other users' sessions are left alone.
func TestRevokedUserLosesTerminalSessions(t *testing.T) {
	d, cfg := terminalDaemon(t)
	access := followedAccess(t, d, cfg)
	detached := detachedTerminal(t, d, terminalOwner)
	ts, attached, err := openTerminal(t, d, terminalOwner, createTerminal())
	require.NoError(t, err)
	s := watchTerminal(ts)
	askPID(t, ts, s, "attached")
	others := detachedTerminal(t, d, otherOwner)
	require.Equal(t, 3, sessionsOnDisk(t, cfg))

	require.NoError(t, access.Revoke(terminalOwner))
	select {
	case <-s.ended:
	case <-time.After(terminalWait):
		t.Fatal("the attached session doesn't end")
	}
	s.mu.Lock()
	require.Equal(t, common.TerminalErrDenied, s.exitCode, "the attachment is told why it ended")
	s.mu.Unlock()
	require.Eventually(t, func() bool { return sessionsOnDisk(t, cfg) == 1 }, terminalWait, 50*time.Millisecond,
		"both of their sessions end")

	requireDenied(t, d, terminalOwner, common.TerminalControlMsg{Op: common.TerminalOpList})
	requireDenied(t, d, terminalOwner, createTerminal())
	requireDenied(t, d, terminalOwner, common.TerminalControlMsg{Op: common.TerminalOpAttach,
		Session: detached, Takeover: true})
	requireDenied(t, d, terminalOwner, common.TerminalControlMsg{Op: common.TerminalOpTerminate,
		Session: attached.Session})
	sessions := listTerminals(t, d, otherOwner)
	require.Len(t, sessions, 1)
	require.Equal(t, others, sessions[0].ID)

	// Their access back, they start afresh: what they had is gone.
	require.NoError(t, access.Granted(terminalOwner))
	require.Empty(t, listTerminals(t, d, terminalOwner))
}

// A revocation recorded while the daemon was down ends the user's sessions once it's back.
func TestRevocationAppliesAfterRestart(t *testing.T) {
	d, cfg := terminalDaemon(t)
	detachedTerminal(t, d, terminalOwner)
	detachedTerminal(t, d, otherOwner)
	access, err := connectivity.OpenAccess(filepath.Join(cfg, "revoked-access.json"))
	require.NoError(t, err)
	require.NoError(t, access.Revoke(terminalOwner))

	restarted := userd.NewDeskconn(false, cfg)
	followedAccess(t, restarted, cfg)
	require.Eventually(t, func() bool { return sessionsOnDisk(t, cfg) == 1 }, terminalWait, 50*time.Millisecond)
	requireDenied(t, restarted, terminalOwner, createTerminal())
	require.Len(t, listTerminals(t, restarted, otherOwner), 1)
}

// A user missing from the cloud's complete list of who has access, on reconnecting, lost it
// while the machine wasn't told: their sessions end and they're refused.
func TestUnlistedUserLosesTerminalSessions(t *testing.T) {
	d, cfg := terminalDaemon(t)
	access := followedAccess(t, d, cfg)
	detachedTerminal(t, d, terminalOwner)
	detachedTerminal(t, d, otherOwner)

	require.NoError(t, access.Listed(map[string]bool{otherOwner: true}, nil))
	require.Eventually(t, func() bool { return sessionsOnDisk(t, cfg) == 1 }, terminalWait, 50*time.Millisecond)
	require.Eventually(t, func() bool { return !access.Allowed(terminalOwner) }, terminalWait,
		20*time.Millisecond, "recorded as revoked")
	requireDenied(t, d, terminalOwner, createTerminal())
	require.Len(t, listTerminals(t, d, otherOwner), 1)
}

// Sessions being created as their user's access is revoked don't survive it.
func TestRevocationRacesCreation(t *testing.T) {
	d, cfg := terminalDaemon(t)
	access := followedAccess(t, d, cfg)
	// Each creates sessions until refused.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				ts, _, err := openTerminal(t, d, terminalOwner, createTerminal())
				if err != nil {
					return
				}
				ts.Close()
			}
		})
	}
	require.Eventually(t, func() bool { return sessionsOnDisk(t, cfg) >= 2 }, terminalWait, time.Millisecond)
	require.NoError(t, access.Revoke(terminalOwner))
	wg.Wait()
	require.Eventually(t, func() bool { return sessionsOnDisk(t, cfg) == 0 }, terminalWait, 50*time.Millisecond)
	requireDenied(t, d, terminalOwner, createTerminal())
}

// Removing a standalone user ends their sessions and refuses them.
func TestRemovedStandaloneUserLosesTerminalSessions(t *testing.T) {
	d, cfg := terminalDaemon(t)
	users, err := userd.OpenStandaloneUsers(filepath.Join(t.TempDir(), "users.db"),
		[]userd.StandaloneUser{{Username: "admin", Password: "secret", Role: common.RoleAdmin}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = users.Close() })
	require.NoError(t, users.Add(userd.StandaloneUser{Username: "bob", Password: "secret"}))
	d.ServeStandaloneUsers(users)
	detachedTerminal(t, d, "bob")
	detachedTerminal(t, d, "admin")

	require.NoError(t, users.Remove("bob"))
	d.StandaloneUserRemoved("bob")
	require.Equal(t, 1, sessionsOnDisk(t, cfg))
	requireDenied(t, d, "bob", createTerminal())
	require.Len(t, listTerminals(t, d, "admin"), 1)
}

// An attached CLI whose user's access is revoked stops, telling so, rather than reconnecting
// to a machine that won't have it.
func TestCLIStopsWhenAccessRevoked(t *testing.T) {
	d, cfg := terminalDaemon(t)
	access := followedAccess(t, d, cfg)
	c := runCLITerminal(t, d, common.TerminalControlMsg{Op: common.TerminalOpCreate})
	c.pid(t, "shell")
	c.mu.Lock()
	c.offline = true // reconnecting would wait for the machine
	c.mu.Unlock()

	require.NoError(t, access.Revoke(terminalOwner))
	c.wait(t)
	require.True(t, deskconn.IsTerminalError(c.err, common.TerminalErrDenied), "ended with %v", c.err)
	require.NotContains(t, c.output.String(), "reconnecting")
}

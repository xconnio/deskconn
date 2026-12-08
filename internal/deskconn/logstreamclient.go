package deskconn

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
)

// RunLogs is the client entry point for `desk machine logs`. It validates since
// up front, opens one RPC-associated duplex stream, sends the one-time log
// request, then writes every received chunk straight to out until the
// machine finishes or ctx is canceled. mode is "routed" for a connection of its
// own, or "" for userd's persistent connection.
func RunLogs(ctx context.Context, mode, realm, cfgDirectory, source string,
	follow bool, tailN int64, since string, out io.Writer) error {
	if since != "" {
		if _, err := time.ParseDuration(since); err != nil {
			return fmt.Errorf("invalid since value %q: %w", since, err)
		}
	}

	if mode == ModeRouted {
		quicSess, err := connectivity.ConnectMachineRealmQUIC(ctx, realm, cfgDirectory)
		if err != nil {
			return err
		}
		defer func() { _ = quicSess.Connection().Close() }()
		return runLogsOnStream(ctx, quicSess, source, follow, tailN, since, out)
	}
	daemon, err := DialDaemonStreams(ctx, realm, cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = daemon.Close() }()
	return runLogsOnStream(ctx, daemon, source, follow, tailN, since, out)
}

// runLogsOnStream runs the log request on an RPC stream returned by sess.
func runLogsOnStream(ctx context.Context, sess common.StreamSession, source string,
	follow bool, tailN int64, since string, out io.Writer) error {
	stream, err := common.OpenRPCStream(ctx, sess, common.ProcedureLogsStream, false)
	if err != nil {
		return err
	}
	defer stream.Close()

	sendKey, receiveKey, err := StreamClientKeyExchange(stream)
	if err != nil {
		return err
	}

	env, err := common.BuildPortEnvelope(common.LogMsgControl,
		common.MustJSON(common.LogControlMsg{Source: source, Follow: follow, TailN: tailN, Since: since}), sendKey)
	if err != nil {
		return err
	}
	if err := common.WriteFrame(stream, env); err != nil {
		return err
	}

	done := make(chan struct{})
	var doneOnce sync.Once
	closeAll := func() { doneOnce.Do(func() { close(done); _ = stream.Close() }) }
	defer closeAll()
	common.SafeGo(func() {
		select {
		case <-ctx.Done():
			closeAll()
		case <-done:
		}
	})

	common.SafeGo(func() {
		ticker := time.NewTicker(common.ShellPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				env, err := common.BuildPortEnvelope(common.LogMsgPing, nil, sendKey)
				if err != nil {
					continue
				}
				if err := common.WriteFrame(stream, env); err != nil {
					closeAll()
					return
				}
			}
		}
	})

	for {
		_ = stream.SetReadDeadline(time.Now().Add(common.ShellIdleTimeout))
		frame, err := common.ReadFrame(stream)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		kind, plaintext, err := common.DecryptEnvelope(frame, receiveKey)
		if err != nil {
			continue
		}
		if kind == common.LogMsgData {
			_, _ = out.Write(plaintext)
		}
	}
}

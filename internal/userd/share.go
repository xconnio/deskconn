package userd

import (
	"context"
	"errors"
	"net"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/share"
	"github.com/xconnio/xconn/bindings/go"
)

// Shares: the daemon's procedures for them, served by the share package.

// ShareGuests lets this machine's share downloaders connect to it directly (connectivity.ShareGuests).
func (d *Deskconn) ShareGuests() *share.Store { return d.shares }

// OnCloudSession follows the share service for as long as the cloud session is up.
func (d *Deskconn) OnCloudSession(ctx context.Context, cloud *xconn.Session, machineID string,
	credentials *connectivity.Credentials) {
	d.shares.Follow(ctx, cloud, machineID, credentials.PrivateKey)
}

// handleShareAdd serves a share, for the machine's owners and admins. Encrypted: a public
// share's content key and a secret share's secret never reach the router.
func (d *Deskconn) handleShareAdd(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	if !isManager(inv) {
		return xconn.NewResultError(common.ErrNotAuthorized, "only the machine's owners and admins may share it")
	}
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	var add common.ShareAdd
	if errResult := decryptArgs(enc, inv, &add); errResult != nil {
		return errResult
	}
	// Before the path is looked at: with Files off, whether it exists isn't told either.
	if add.ContentType != common.ShareContentTypeSecret {
		if err := d.capabilities.check(filesAppID); err != nil {
			return xconn.NewResultError(common.ErrNotAuthorized, withoutPath(err).Error())
		}
	}
	record, err := share.NewRecord(add, resolvePath)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}
	record.AddedBy = inv.CallerAuthID()
	if err := d.shares.Put(record); errors.Is(err, share.ErrExists) {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	} else if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return encryptResult(enc, common.ShareAdded{ContentType: record.ContentType, Name: record.Name, Size: record.Size})
}

// handleShareRemove stops serving a share, for who added it. The share's ID comes as is (the web
// app), or encrypted as file operations are: the local daemon's proxy, which the CLI calls
// through, makes only those.
func (d *Deskconn) handleShareRemove(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	if !isManager(inv) {
		return xconn.NewResultError(common.ErrNotAuthorized, "only the machine's owners and admins may share it")
	}
	var enc *encryptionKeys
	id, err := inv.ArgString(0)
	if err != nil {
		var errResult *xconn.Result
		if enc, errResult = d.callerKeys(inv); errResult != nil {
			return errResult
		}
		if errResult := decryptArgs(enc, inv, &id); errResult != nil {
			return errResult
		}
	}
	if !d.shares.RemoveAddedBy(id, inv.CallerAuthID()) {
		return xconn.NewResultError(common.ErrNotAuthorized, "only who added a share may remove it")
	}
	if enc != nil {
		return encryptResult(enc, true)
	}
	return xconn.NewResult()
}

// handleShareOpen starts one share.open stream (see common.ProcedureShareOpen).
func (d *Deskconn) handleShareOpen(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	endpoint, worker := net.Pipe()
	tracked, ok := d.streamConns.add(worker)
	if !ok {
		_ = endpoint.Close()
		_ = worker.Close()
		return xconn.NewResultError(common.ErrOperationFailed, "service stopping")
	}
	stop := context.AfterFunc(ctx, func() { _ = tracked.Close() })
	session, authid := inv.Caller(), inv.CallerAuthID()
	go func() { //nolint:contextcheck // The stream owns this worker after the RPC reply.
		defer stop()
		defer tracked.Close()
		d.shares.Serve(tracked, session, authid, d.shareHost())
	}()
	return xconn.NewResult(nil, xconn.DuplexStream(endpoint))
}

func (d *Deskconn) shareHost() share.Host {
	return share.Host{
		FilesEnabled: func() error { return d.capabilities.check(filesAppID) },
		Thumbnail:    d.thumbnails.get,
	}
}

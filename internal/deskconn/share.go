package deskconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/share"
)

// Share shares path on machine ("" for this one), or secret when path is "". The machine is
// told first, so the share service never lists a share the machine can't serve.
func Share(ctx context.Context, cfgDirectory, machine, path, secret string, options share.Options) (*share.Shared,
	error) {
	// The machine lookup is the CLI's own, shared with commands that have no context.
	realm, machineID, err := shareMachine(cfgDirectory, machine) //nolint:contextcheck
	if err != nil {
		return nil, err
	}
	if machine == "" && path != "" {
		if path, err = filepath.Abs(path); err != nil {
			return nil, err
		}
	}
	request, err := share.NewRequest(path, secret, options, time.Now())
	if err != nil {
		return nil, err
	}

	// Logged in to the cloud before the machine has the share: if that fails, there's nothing to undo.
	cloud, err := ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cloud.Leave() }()
	session, err := ConnectMachineSession(ctx, cfgDirectory, realm, DefaultMode(cfgDirectory, realm, ""))
	if err != nil {
		return nil, err
	}
	defer session.Close()
	payload, err := json.Marshal(request.Add) //nolint:gosec // the secret is for the machine, which serves it
	if err != nil {
		return nil, err
	}
	reply, err := callFileOp(session, realm, common.ProcedureShareAdd, payload)
	if err != nil {
		return nil, err
	}
	var added common.ShareAdded
	if err := json.Unmarshal(reply, &added); err != nil {
		return nil, err
	}

	result := cloud.Call(common.ProcedureShareCreate).Args(request.CreateArgs(machineID, added)...).
		Kwargs(request.CreateKwargs(added)).SendContext(ctx)
	if result.Err != nil {
		// The machine drops one the service doesn't have when it next syncs.
		if share.Refused(result.Err) {
			id, _ := json.Marshal(request.Add.ID)
			_, _ = callFileOp(session, realm, common.ProcedureShareRemove, id)
		}
		return nil, result.Err
	}
	return request.Shared(added, result.Args), nil
}

// shareMachine is the realm and ID of machine, or of this machine for "".
func shareMachine(cfgDirectory, machine string) (realm, machineID string, err error) {
	if machine == "" {
		credentials, ok := thisMachineCredentials(cfgDirectory)
		if !ok {
			return "", "", errors.New("this machine isn't attached; share from one that is, as machine:path")
		}
		return credentials.Realm, credentials.AuthID, nil
	}
	if realm, err = MachineRealm(machine, cfgDirectory); err != nil {
		return "", "", err
	}
	machines, err := common.MachinesFromCfg(cfgDirectory)
	if err != nil {
		return "", "", err
	}
	for _, m := range machines {
		if m.Realm == realm {
			return realm, m.Authid, nil
		}
	}
	return "", "", fmt.Errorf("%s isn't one of the account's machines: only those can share", machine)
}

// ListShares lists the signed-in user's shares.
func ListShares(ctx context.Context, cfgDirectory string) ([]share.Item, error) {
	cloud, err := ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cloud.Leave() }()
	result := cloud.Call(common.ProcedureShareList).SendContext(ctx)
	if result.Err != nil {
		return nil, result.Err
	}
	return share.DecodeItems(result.Args)
}

// RevokeShare revokes one of the signed-in user's shares; its machine stops serving it.
func RevokeShare(ctx context.Context, cfgDirectory, id string) error {
	cloud, err := ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = cloud.Leave() }()
	return cloud.Call(common.ProcedureShareRevoke).Args(id).SendContext(ctx).Err
}

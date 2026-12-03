package deskconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/xconn/bindings/go"
)

// ShareOptions are a share's rules. Without Recipients the share is public: anyone with its link.
type ShareOptions struct {
	Recipients   []string
	MaxDownloads int
	NotBefore    time.Time
	NotAfter     time.Time
}

// Shared is a share just made, and the link to pass on.
type Shared struct {
	ID          string
	ContentType string
	Name        string
	Size        int64
	Link        string
}

// SharedItem is a share as the share service lists it.
type SharedItem struct {
	ID           string     `json:"id"`
	ContentType  string     `json:"content_type"`
	Name         string     `json:"name"`
	Size         *int64     `json:"size"`
	DesktopName  string     `json:"desktop_name"`
	Recipients   []string   `json:"recipients"`
	Link         *string    `json:"link"`
	NotBefore    *time.Time `json:"not_before"`
	NotAfter     time.Time  `json:"not_after"`
	MaxDownloads *int       `json:"max_downloads"`
	Downloads    int        `json:"downloads"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Share shares path on machine ("" for this one), or secret when path is "". The machine is
// told first, so the share service never lists a share the machine can't serve.
func Share(ctx context.Context, cfgDirectory, machine, path, secret string, options ShareOptions) (*Shared, error) {
	realm, machineID, err := shareMachine(cfgDirectory, machine)
	if err != nil {
		return nil, err
	}
	if machine == "" && path != "" {
		if path, err = filepath.Abs(path); err != nil {
			return nil, err
		}
	}

	rawID, err := common.NewShareID()
	if err != nil {
		return nil, err
	}
	add := common.ShareAdd{ID: common.ShareID(rawID), Path: path, Secret: secret}
	if secret != "" {
		add.ContentType = common.ShareContentTypeSecret
	}
	var linkSecret []byte
	if len(options.Recipients) == 0 {
		if linkSecret, err = common.NewShareSecret(); err != nil {
			return nil, err
		}
		keys, err := common.DeriveShareKeys(linkSecret)
		if err != nil {
			return nil, err
		}
		add.AuthTokenHash, add.ContentKey = keys.AuthTokenHash, keys.ContentKey
	}

	machineSession, err := connectivity.ConnectMachineRealmQUIC(ctx, realm, cfgDirectory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = machineSession.Close() }()
	payload, err := json.Marshal(add)
	if err != nil {
		return nil, err
	}
	reply, err := CallFileOp(machineSession.Session, common.ProcedureShareAdd, payload)
	if err != nil {
		return nil, err
	}
	var added common.ShareAdded
	if err := json.Unmarshal(reply, &added); err != nil {
		return nil, err
	}

	siteURL, err := createShare(ctx, cfgDirectory, add, added, machineID, options)
	if err != nil {
		// Only when the share service refused it: after a timeout it may have it, and the share
		// would then be listed but never served. The machine drops one the service doesn't have
		// when it next syncs.
		if shareRefused(err) {
			_ = machineSession.Call(common.ProcedureShareRemove).Args(add.ID).SendContext(ctx)
		}
		return nil, err
	}

	shared := &Shared{ID: add.ID, ContentType: added.ContentType, Name: added.Name, Size: added.Size}
	if linkSecret != nil {
		shared.Link = common.PublicShareLink(siteURL, rawID, linkSecret)
	} else {
		shared.Link = common.NamedShareLink(siteURL, add.ID)
	}
	return shared, nil
}

// shareRefused reports whether err is the share service's answer, not a call that got none.
func shareRefused(err error) bool {
	var wampErr *xconn.Error
	return errors.As(err, &wampErr) && wampErr.URI != "wamp.error.canceled" && wampErr.URI != "wamp.error.timeout"
}

// createShare records the share with the share service, and returns the share site's address it
// gives: links go there, whichever deployment this is (production, staging, a test).
func createShare(ctx context.Context, cfgDirectory string, add common.ShareAdd, added common.ShareAdded,
	machineID string, options ShareOptions) (string, error) {
	cloud, err := ConnectCloudRealm(cfgDirectory)
	if err != nil {
		return "", err
	}
	defer func() { _ = cloud.Leave() }()

	result := cloud.Call(common.ProcedureShareCreate).Args(add.ID, machineID, added.ContentType, added.Name).
		Kwargs(shareCreateKwargs(add, added, options)).SendContext(ctx)
	if result.Err != nil {
		return "", result.Err
	}
	return shareSiteURL(result.Args), nil
}

// shareSiteURL is the share_url in share.create's answer, or share.deskconn.com.
func shareSiteURL(args []any) string {
	var created struct {
		ShareURL string `json:"share_url"`
	}
	if len(args) > 0 && xconn.NewValue(args[0]).Decode(&created) == nil && created.ShareURL != "" {
		return strings.TrimRight(created.ShareURL, "/")
	}
	return common.ShareURL
}

// shareCreateKwargs are share.create's keyword arguments: the share's rules, and who may open it.
func shareCreateKwargs(add common.ShareAdd, added common.ShareAdded, options ShareOptions) map[string]any {
	kwargs := map[string]any{"size": added.Size}
	if len(options.Recipients) > 0 {
		kwargs["recipients"] = options.Recipients
	} else {
		kwargs["auth_token_hash"] = add.AuthTokenHash
	}
	if options.MaxDownloads > 0 {
		kwargs["max_downloads"] = options.MaxDownloads
	}
	if !options.NotBefore.IsZero() {
		kwargs["not_before"] = options.NotBefore.Format(time.RFC3339)
	}
	if !options.NotAfter.IsZero() {
		kwargs["not_after"] = options.NotAfter.Format(time.RFC3339)
	}
	return kwargs
}

// shareMachine is the realm and ID of machine, or of this machine for "".
func shareMachine(cfgDirectory, machine string) (realm, machineID string, err error) {
	if machine == "" {
		data, err := os.ReadFile(filepath.Join(cfgDirectory, common.CredentialsFile))
		if err != nil {
			return "", "", errors.New("this machine isn't attached; share from one that is, as machine:path")
		}
		var credentials connectivity.Credentials
		if err := json.Unmarshal(data, &credentials); err != nil || credentials.Realm == "" {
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
func ListShares(ctx context.Context, cfgDirectory string) ([]SharedItem, error) {
	cloud, err := ConnectCloudRealm(cfgDirectory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cloud.Leave() }()
	result := cloud.Call(common.ProcedureShareList).SendContext(ctx)
	if result.Err != nil {
		return nil, result.Err
	}
	return decodeSharedItems(result.Args)
}

// decodeSharedItems reads share.list's answer: one share per argument.
func decodeSharedItems(args []any) ([]SharedItem, error) {
	items := make([]SharedItem, 0, len(args))
	for _, arg := range args {
		var item SharedItem
		if err := xconn.NewValue(arg).Decode(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// RevokeShare revokes one of the signed-in user's shares; its machine stops serving it.
func RevokeShare(ctx context.Context, cfgDirectory, id string) error {
	cloud, err := ConnectCloudRealm(cfgDirectory)
	if err != nil {
		return err
	}
	defer func() { _ = cloud.Leave() }()
	return cloud.Call(common.ProcedureShareRevoke).Args(id).SendContext(ctx).Err
}

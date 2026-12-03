package deskconn

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	xconnd "github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/notify"
	"github.com/xconnio/xconn/bindings/go"
)

// Cloud is what the CLI and daemon leave to the cloud's account backend: how users sign in
// and out, which machines they have, and how a machine joins and leaves them. Joining the
// cloud and the machines with the login's CryptoSign key, keeping the credentials and caching
// the machines work the same with any backend. Every field is required.
// What a key Login asks the user to approve is for, so the approval page can say which.
const (
	loginPurpose  = "login"
	attachPurpose = "attach"
)

type Cloud struct {
	// Login asks the user to approve publicKey, from a machine named hostname, as one of
	// their keys, for purpose (loginPurpose or attachPurpose): it hands prompt the URL to
	// approve it at and the code to check there, and returns, once approved, who the user is
	// and when the key expires: zero for never.
	Login func(ctx context.Context, publicKey, hostname, purpose string,
		prompt func(url, userCode string)) (authid string, expiresAt time.Time, err error)
	// Name returns the display name of the user signed in on session.
	Name func(session *xconn.Session) (string, error)
	// Logout revokes publicKey, on a session signed in with it.
	Logout func(session *xconn.Session, publicKey string) error
	// Machines lists the machines of the user signed in on session.
	Machines func(session *xconn.Session) ([]common.Machine, error)
	// Attach adds this machine, machineID, to the machines of the user signed in on session
	// as name, with publicKey as its daemon's key, and returns the realm it is served in.
	Attach func(session *xconn.Session, machineID, publicKey, name string) (string, error)
	// Detach removes machine machineID, on a session signed in as one of its users.
	Detach func(session *xconn.Session, machineID string) error
	// Notify shows title and body on machine machineID, on a session signed in as one of its
	// users, and returns its name.
	Notify func(session *xconn.Session, machineID, title, body string) (string, error)

	// How the machine's daemon follows who may connect to it, on the cloud realm (see
	// xconn.CloudConfig): ProcedureListKeys lists the keys, and the topics, which take the
	// machine ID, are published when one is added or removed and when it is detached.
	ProcedureListKeys     string
	TopicKeyAddedFormat   string
	TopicKeyRemovedFormat string
	// TopicAccessRevokedFormat, also taking the machine ID, is published when a user's access
	// to the machine is revoked.
	TopicAccessRevokedFormat string
	// TopicAccessRoleFormat, also taking the machine ID, is published when a user's role on
	// the machine changes.
	TopicAccessRoleFormat string
	TopicDetachFormat     string

	// A machine shows its user's notifications (Notify) from ProcedureNotifyFormat, taking its
	// machine ID, when NotifyCallerRole calls it.
	ProcedureNotifyFormat string
	NotifyCallerRole      string
}

var cloud *Cloud //nolint:gochecknoglobals // set once at startup, see SetCloud

// SetCloud makes c the cloud this process signs in to and attaches machines to.
func SetCloud(c *Cloud) { cloud = c }

func currentCloud() (*Cloud, error) {
	if cloud == nil {
		return nil, errors.New("no cloud backend configured")
	}
	return cloud, nil
}

// DaemonCloudConfig is how xconn serves this machine through the cloud. Notifications sent to it
// are shown with onNotify.
func DaemonCloudConfig(cfgDirectory string,
	onNotify func(context.Context, notify.Notification) error) (*xconnd.CloudConfig, error) {
	c, err := currentCloud()
	if err != nil {
		return nil, err
	}
	credentialsFile, err := common.CredentialsFilePath()
	if err != nil {
		return nil, err
	}
	return &xconnd.CloudConfig{
		Address:                  common.CloudQUICAddress(),
		TLSConfig:                common.CloudQUICTLSConfig(),
		Realm:                    common.CloudRealm,
		ProcedureListKeys:        c.ProcedureListKeys,
		TopicKeyAddedFormat:      c.TopicKeyAddedFormat,
		TopicKeyRemovedFormat:    c.TopicKeyRemovedFormat,
		TopicAccessRevokedFormat: c.TopicAccessRevokedFormat,
		TopicAccessRoleFormat:    c.TopicAccessRoleFormat,
		TopicDetachFormat:        c.TopicDetachFormat,
		CredentialsFile:          credentialsFile,
		PrincipalsFile:           filepath.Join(cfgDirectory, "principals.json"),
		ICEServers:               xconnd.ICEServers(),
		ProcedureNotifyFormat:    c.ProcedureNotifyFormat,
		NotifyCallerRole:         c.NotifyCallerRole,
		OnNotify:                 onNotify,
	}, nil
}

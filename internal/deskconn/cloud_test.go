package deskconn_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/deskconn"
	"github.com/xconnio/deskconn/internal/notify"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
)

const (
	cloudUser     = "alice"
	cloudUserRole = "user"
)

// fakeCloud is a backend of its own, no account service: it keeps the keys users log in
// with, and the router it runs next to admits whoever holds one.
type fakeCloud struct {
	sync.Mutex
	keys     map[string]string // public key -> authid
	machines []common.Machine
	deny     bool // the user denies logins in the browser
	notified []notification
	// notifyErr is what notifying fails with, when set
	notifyErr error
}

// notification is one sent with Notify.
type notification struct {
	user, machineID, title, body string
}

func (*fakeCloud) Methods() []auth.Method {
	return []auth.Method{auth.MethodCryptoSign}
}

func (f *fakeCloud) Authenticate(request auth.Request) (auth.Response, error) {
	cryptosign, ok := request.(*auth.RequestCryptoSign)
	if !ok {
		return nil, errors.New("only cryptosign")
	}
	f.Lock()
	defer f.Unlock()
	if f.keys[cryptosign.PublicKey()] != request.AuthID() {
		return nil, errors.New("unknown key")
	}
	return auth.NewResponse(request.AuthID(), cloudUserRole, 0)
}

func (f *fakeCloud) setDeny(deny bool) {
	f.Lock()
	defer f.Unlock()
	f.deny = deny
}

func (f *fakeCloud) cloud() *deskconn.Cloud {
	return &deskconn.Cloud{
		Login: func(_ context.Context, publicKey, _, _ string,
			prompt func(url, userCode string)) (string, time.Time, error) {
			prompt("https://web.example/cli/authorize", "ABCD-EFGH")
			f.Lock()
			defer f.Unlock()
			if f.deny {
				return "", time.Time{}, errors.New("login was denied in the browser")
			}
			f.keys[publicKey] = cloudUser
			return cloudUser, time.Time{}, nil
		},
		Name: func(session *xconn.Session) (string, error) {
			return "Alice " + session.Details().AuthID(), nil
		},
		Logout: func(_ *xconn.Session, publicKey string) error {
			f.Lock()
			defer f.Unlock()
			delete(f.keys, publicKey)
			return nil
		},
		Machines: func(*xconn.Session) ([]common.Machine, error) {
			f.Lock()
			defer f.Unlock()
			return append([]common.Machine(nil), f.machines...), nil
		},
		Attach: func(_ *xconn.Session, machineID, _, name string) (string, error) {
			f.Lock()
			defer f.Unlock()
			f.machines = append(f.machines, common.Machine{Authid: machineID, Name: name, Realm: "realm-" + name})
			return "realm-" + name, nil
		},
		Detach: func(_ *xconn.Session, machineID string) error {
			f.Lock()
			defer f.Unlock()
			for i, machine := range f.machines {
				if machine.Authid == machineID {
					f.machines = append(f.machines[:i], f.machines[i+1:]...)
					return nil
				}
			}
			return errors.New("no such machine")
		},
		Notify: func(session *xconn.Session, machineID, title, body string) (string, error) {
			f.Lock()
			defer f.Unlock()
			if f.notifyErr != nil {
				return "", f.notifyErr
			}
			f.notified = append(f.notified,
				notification{session.Details().AuthID(), machineID, title, body})
			for _, machine := range f.machines {
				if machine.Authid == machineID {
					return machine.Name, nil
				}
			}
			return "", errors.New("no such machine")
		},
	}
}

// startCloud serves a test router authenticating with f over QUIC, and points this
// process's cloud at it, with a home of its own.
func startCloud(t *testing.T, f *fakeCloud) {
	t.Helper()
	router, err := xconn.NewRouter(nil)
	require.NoError(t, err)
	t.Cleanup(router.Close)
	require.NoError(t, router.AddRealm(common.CloudRealm, &xconn.RealmConfig{
		AutoDiscloseCaller: true, Roles: []xconn.RealmRole{{Name: cloudUserRole}},
	}))
	server := xconn.NewServer(router, f, nil)
	t.Cleanup(func() { _ = server.Close() })
	listener, err := server.ListenQUIC(t.Context(), "127.0.0.1:0", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	setTestHome(t)
	t.Setenv("DESKCONN_CLOUD_QUIC_ADDRESS", listener.Address)
	deskconn.SetCloud(f.cloud())
	t.Cleanup(func() { deskconn.SetCloud(nil) })
}

// setTestHome keeps a test out of the real ~/.deskconn: os.UserHomeDir goes by USERPROFILE on Windows.
func setTestHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestCloudWithoutAccountService(t *testing.T) {
	f := &fakeCloud{keys: map[string]string{}}
	startCloud(t, f)
	cfgDirectory, err := common.CfgDirectory()
	require.NoError(t, err)

	var userCode string
	prompt := func(_, code string) { userCode = code }

	f.setDeny(true)
	_, err = deskconn.Login(context.Background(), prompt)
	require.ErrorContains(t, err, "denied")
	f.setDeny(false)

	machines, err := deskconn.Login(context.Background(), prompt)
	require.NoError(t, err)
	require.Equal(t, "ABCD-EFGH", userCode)
	require.Empty(t, machines)
	authid, _, err := common.ReadCredentials(cfgDirectory)
	require.NoError(t, err)
	require.Equal(t, cloudUser, authid)
	pub, err := os.ReadFile(filepath.Join(cfgDirectory, "id_ed25519.pub"))
	require.NoError(t, err)
	require.Equal(t, "Alice "+cloudUser, strings.SplitN(strings.TrimSpace(string(pub)), " ", 3)[2])

	userCode = ""
	require.NoError(t, deskconn.Attach(context.Background(), "office", prompt))
	require.Equal(t, "ABCD-EFGH", userCode, "attach is approved in the browser")
	f.Lock()
	require.Len(t, f.keys, 1, "the key attach signed in with is revoked, the CLI's login is kept")
	f.Unlock()
	credentialsFile, err := common.CredentialsFilePath()
	require.NoError(t, err)
	data, err := os.ReadFile(credentialsFile)
	require.NoError(t, err)
	var credentials common.Credentials
	require.NoError(t, json.Unmarshal(data, &credentials))
	require.Equal(t, "realm-office", credentials.Realm)

	machines, err = deskconn.FetchMachinesFromCloud(cfgDirectory)
	require.NoError(t, err)
	require.Len(t, machines, 1)
	require.Equal(t, "office", machines[0].Name)

	session, err := deskconn.ConnectCloudRealm(cfgDirectory)
	require.NoError(t, err)
	require.NoError(t, deskconn.Detach(session, credentials.AuthID))
	_ = session.Leave()
	machines, err = deskconn.FetchMachinesFromCloud(cfgDirectory)
	require.NoError(t, err)
	require.Empty(t, machines)

	require.NoError(t, deskconn.Logout(cfgDirectory))
	_, _, err = common.ReadCredentials(cfgDirectory)
	require.Error(t, err)
	f.Lock()
	require.Empty(t, f.keys, "logging out revokes the key")
	f.Unlock()
}

func TestCloudDaemonConfig(t *testing.T) {
	deskconn.SetCloud(&deskconn.Cloud{
		ProcedureListKeys:     "my.keys.list",
		TopicKeyAddedFormat:   "my.%s.key.add",
		TopicKeyRemovedFormat: "my.%s.key.remove",
		TopicDetachFormat:     "my.%s.detach",
		ProcedureNotifyFormat: "my.%s.notify",
		NotifyCallerRole:      "my:service",
	})
	t.Cleanup(func() { deskconn.SetCloud(nil) })
	setTestHome(t)
	show := func(context.Context, notify.Notification) error { return nil }

	config, err := deskconn.DaemonCloudConfig(t.TempDir(), show)
	require.NoError(t, err)
	require.Equal(t, "my.keys.list", config.ProcedureListKeys)
	require.Equal(t, "my.%s.key.add", config.TopicKeyAddedFormat)
	require.Equal(t, "my.%s.key.remove", config.TopicKeyRemovedFormat)
	require.Equal(t, "my.%s.detach", config.TopicDetachFormat)
	require.Equal(t, "my.%s.notify", config.ProcedureNotifyFormat)
	require.Equal(t, "my:service", config.NotifyCallerRole)
	require.NotNil(t, config.OnNotify)
}

func TestCloudNotConfigured(t *testing.T) {
	_, err := deskconn.FetchMachinesFromCloud(t.TempDir())
	require.ErrorContains(t, err, "no cloud backend configured")
}

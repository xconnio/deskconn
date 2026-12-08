package deskconn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
	xconnwebrtc "github.com/xconnio/xconn/bindings/go/webrtc"
)

const ErrAuthenticationFailed = "wamp.error.authentication_failed"

// loginHostname names this machine on the approval page. It is only a label, so a missing
// one doesn't stop the login.
func loginHostname() string {
	hostname, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return hostname
}

// Account is who is signed in: their authid and display name and, from Login, their machines.
type Account struct {
	AuthID   string           `json:"authid"`
	Name     string           `json:"name"`
	Machines []common.Machine `json:"machines"`
}

// Login signs in to the cloud with a new key, once the user approves it in a browser at the
// URL handed to prompt, keeps the key in cfgDirectory and caches their machines. It returns
// the account, with its machines.
func Login(ctx context.Context, prompt func(url, userCode string)) (Account, error) {
	c, err := currentCloud()
	if err != nil {
		return Account{}, err
	}
	cfgDirectory, err := common.CfgDirectory()
	if err != nil {
		return Account{}, err
	}

	privPath := filepath.Join(cfgDirectory, "id_ed25519")
	pubPath := filepath.Join(cfgDirectory, "id_ed25519.pub")

	pub, priv, err := auth.GenerateCryptoSignKeyPair()
	if err != nil {
		return Account{}, fmt.Errorf("failed to generate keypair: %w", err)
	}

	username, expiresAt, err := c.Login(ctx, pub, loginHostname(), loginPurpose, prompt)
	if err != nil {
		return Account{}, fmt.Errorf("failed to login: %w", err)
	}

	cloudSession, err := ConnectCloudCryptosign(ctx, username, priv)
	if err != nil {
		return Account{}, err
	}
	defer func() { _ = cloudSession.Leave() }()

	name, err := c.Name(cloudSession)
	if err != nil {
		return Account{}, fmt.Errorf("failed to get account: %w", err)
	}

	privLine := priv + " " + username
	if !expiresAt.IsZero() {
		privLine += " " + expiresAt.Format(time.RFC3339Nano)
	}
	if err = os.WriteFile(privPath, []byte(privLine+"\n"), 0600); err != nil {
		return Account{}, fmt.Errorf("failed to write file: %w", err)
	}

	if err = os.WriteFile(pubPath, []byte(pub+" "+username+" "+name+"\n"), 0600); err != nil {
		return Account{}, fmt.Errorf("failed to write file: %w", err)
	}

	machines, err := c.Machines(cloudSession)
	if err != nil {
		return Account{}, fmt.Errorf("failed to fetch machines: %w", err)
	}

	if err := CacheMachines(cfgDirectory, machines); err != nil {
		return Account{}, err
	}

	return Account{AuthID: username, Name: name, Machines: machines}, nil
}

// SignedIn is the account signed in in cfgDirectory, without its machines. It fails with
// common.ErrKeyExpired if the login's key has expired, and otherwise if no one is signed in.
func SignedIn(cfgDirectory string) (Account, error) {
	if _, _, err := common.ReadCredentials(cfgDirectory); err != nil {
		return Account{}, err
	}
	data, err := os.ReadFile(filepath.Join(cfgDirectory, "id_ed25519.pub"))
	if err != nil {
		return Account{}, err
	}
	// The public key, the authid and the display name, which may have spaces.
	fields := strings.SplitN(strings.TrimSpace(string(data)), " ", 3)
	if len(fields) < 2 {
		return Account{}, fmt.Errorf("malformed public key file: %s", filepath.Join(cfgDirectory, "id_ed25519.pub"))
	}
	account := Account{AuthID: fields[1]}
	if len(fields) == 3 {
		account.Name = fields[2]
	}
	return account, nil
}

// Logout revokes the login's key on the cloud and removes it. With the key already
// rejected or expired, it only removes it.
func Logout(ctx context.Context, cfgDirectory string) error {
	c, err := currentCloud()
	if err != nil {
		return err
	}
	cloudSession, err := ConnectCloudRealmContext(ctx, cfgDirectory)
	if err != nil {
		if strings.Contains(err.Error(), ErrAuthenticationFailed) ||
			errors.Is(err, common.ErrKeyExpired) {
			return RemoveCredentialsFiles(cfgDirectory)
		}
		return err
	}
	defer func() { _ = cloudSession.Leave() }()

	pubKey, err := os.ReadFile(filepath.Join(cfgDirectory, "id_ed25519.pub"))
	if err != nil {
		return err
	}
	authid, privKey, err := common.ReadCredentials(cfgDirectory)
	if err != nil {
		return err
	}
	publicKey := strings.Split(string(pubKey), " ")[0]
	if err := revokeKey(ctx, c, cloudSession, authid, privKey, publicKey); err != nil {
		return err
	}

	return RemoveCredentialsFiles(cfgDirectory)
}

// revokeKey revokes publicKey on session, signed in with it as authid. The router ends the
// sessions of a key it deletes, session too, which can cut off its answer. Then the key is
// gone if session ended and signing in with the key again is refused: a refusal alone may
// be the router failing to look the key up.
func revokeKey(ctx context.Context, c *Cloud, session *xconn.Session,
	authid, privateKey, publicKey string) error {
	err := c.Logout(session, publicKey)
	if err == nil {
		return nil
	}
	select {
	case <-session.Done():
	case <-time.After(time.Second):
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	again, signInErr := ConnectCloudCryptosign(ctx, authid, privateKey)
	if signInErr == nil {
		_ = again.Leave()
		return err
	}
	if strings.Contains(signInErr.Error(), ErrAuthenticationFailed) {
		return nil
	}
	return err
}

func ConnectCloudRealm(cfgDirectory string) (*xconn.Session, error) {
	return ConnectCloudRealmContext(context.Background(), cfgDirectory)
}

// ConnectCloudRealmContext is ConnectCloudRealm, given up when ctx ends.
func ConnectCloudRealmContext(ctx context.Context, cfgDirectory string) (*xconn.Session, error) {
	authid, privKey, err := common.ReadCredentials(cfgDirectory)
	if err != nil {
		return nil, err
	}

	return ConnectCloudCryptosign(ctx, authid, privKey)
}

func ConnectCloudCryptosign(ctx context.Context, authid, privKey string) (*xconn.Session, error) {
	authenticator, err := auth.NewCryptoSignAuthenticator(authid, privKey, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create authenticator: %w", err)
	}
	return connectCloud(ctx, authenticator)
}

// ConnectCloudAnonymous joins the cloud without credentials, as authid.
func ConnectCloudAnonymous(ctx context.Context, authid string) (*xconn.Session, error) {
	return connectCloud(ctx, auth.NewAnonymousAuthenticator(authid, nil))
}

func connectCloud(ctx context.Context, authenticator auth.ClientAuthenticator) (*xconn.Session, error) {
	quicSess, err := xconn.ConnectQUIC(ctx, common.CloudQUICAddress(), common.Realm,
		&xconn.QUICDialerConfig{
			Authenticator: authenticator,
			TLSConfig:     common.CloudQUICTLSConfig(),
		})
	if err != nil {
		return nil, err
	}

	common.SafeGo(func() {
		<-quicSess.Done()
		_ = quicSess.Connection().Close()
	})
	return quicSess.Session, nil
}

func RemoveCredentialsFiles(cfgDirectory string) error {
	files := []string{
		filepath.Join(cfgDirectory, "id_ed25519"),
		filepath.Join(cfgDirectory, "id_ed25519.pub"),
	}

	for _, f := range files {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	// Drop the cloud machines but keep direct machines and other settings.
	cfgPath := filepath.Join(cfgDirectory, "config.yml")
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := CacheMachines(cfgDirectory, nil); err != nil {
		return os.Remove(cfgPath) // unreadable config: drop it, as before
	}
	return nil
}

// ConnectMachineRealmP2PSession connects directly to a machine via WebRTC P2P, using QUIC for
// signaling. The WebRTC session gives access to the shared PeerConnection: OpenChannel (for
// raw, non-WAMP data channels such as the IP tunnel) and Connection (e.g. to inspect the
// selected ICE candidate pair).
func ConnectMachineRealmP2PSession(
	ctx context.Context, realm, cfgDirectory string,
) (*xconnwebrtc.WebRTCSession, error) {
	authenticator, err := clientAuthenticator(realm, cfgDirectory)
	if err != nil {
		return nil, err
	}

	quicSess, err := connectivity.ConnectMachineRealmQUIC(ctx, realm, cfgDirectory)
	if err != nil {
		return nil, err
	}

	webrtcSess, err := connectivity.ConnectWebrtcSession(quicSess.Session, common.ServedRealm(realm), authenticator,
		func() {})
	quicSess.Connection().Close()
	if err != nil {
		return nil, err
	}

	return webrtcSess, nil
}

func ConnectWebrtc(session *xconn.Session, realm, authid, privateKey string,
	onDisconnect func()) (*xconn.Session, error) {
	authenticator, err := auth.NewCryptoSignAuthenticator(authid, privateKey, map[string]any{})
	if err != nil {
		return nil, err
	}
	webrtcSess, err := connectivity.ConnectWebrtcSession(session, realm, authenticator, onDisconnect)
	if err != nil {
		return nil, err
	}

	return webrtcSess.Session, nil
}

// FetchMachinesFromCloud lists the machines of the signed in user.
func FetchMachinesFromCloud(cfgDirectory string) ([]common.Machine, error) {
	c, err := currentCloud()
	if err != nil {
		return []common.Machine{}, err
	}
	cloudSession, err := ConnectCloudRealm(cfgDirectory)
	if err != nil {
		if strings.Contains(err.Error(), ErrAuthenticationFailed) {
			_ = RemoveCredentialsFiles(cfgDirectory)
			return []common.Machine{}, fmt.Errorf("invalid credentials, please login again")
		}
		return []common.Machine{}, err
	}
	defer func() { _ = cloudSession.Leave() }()

	return c.Machines(cloudSession)
}

// CacheMachines replaces the machines in config.yml, keeping its other sections.
func CacheMachines(cfgDirectory string, machines []common.Machine) error {
	config, err := readConfig(cfgDirectory)
	if err != nil {
		return err
	}
	config.Machines = machines
	return writeConfig(cfgDirectory, config)
}

// RefreshMachines fetches the account's machines from the cloud, keeping the aliases set on
// cached (the machines in config.yml) and telling machines of the same name apart by their
// ID. Callers cache the result (CacheMachines).
func RefreshMachines(cfgDirectory string, cached []common.Machine) ([]common.Machine, error) {
	machines, err := FetchMachinesFromCloud(cfgDirectory)
	if err != nil {
		return nil, err
	}

	cfgMap := make(map[string]common.Machine, len(cached))
	for _, d := range cached {
		cfgMap[d.Authid] = d
	}

	nameCount := make(map[string]int)
	for i, d := range machines {
		count := nameCount[d.Name]
		if count > 0 {
			newName := fmt.Sprintf("%s-%s", d.Name, d.Authid[:6])
			machines[i].Name = newName
		}
		if localMachine, ok := cfgMap[d.Authid]; ok {
			machines[i].Alias = localMachine.Alias
		}
		nameCount[machines[i].Name]++
	}

	return machines, nil
}

// CallFileOp performs one key-exchange-then-encrypted-call round trip
// against machineSession -- used both by direct CLI calls and, with its own
// key cache, userd's ProxyFileOpHandler.
func CallFileOp(machineSession *xconn.Session, procedure string, payload []byte) ([]byte, error) {
	enc, err := common.ClientKeyExchange(machineSession)
	if err != nil {
		return nil, err
	}

	return common.EncryptedCall(machineSession, procedure, payload, enc)
}

// checkCredentials fails for credentials realm's machine needs that are missing, or asks for
// a standalone machine's password, before a command sets up. This machine itself needs none:
// the daemon serves it in process (see ThisMachine).
func checkCredentials(realm, cfgDirectory string) error {
	if ThisMachine(cfgDirectory, realm) {
		return nil
	}
	_, err := clientAuthenticator(realm, cfgDirectory)
	return err
}

// clientAuthenticator returns the authenticator this machine uses on realm's machine: the
// one for a standalone machine's target, otherwise the cloud login's.
func clientAuthenticator(realm, cfgDirectory string) (auth.ClientAuthenticator, error) {
	if target, ok := common.StandaloneTargetFor(realm); ok {
		return target.Authenticator()
	}
	authid, privKey, err := common.ReadCredentials(cfgDirectory)
	if err != nil {
		return nil, err
	}
	return auth.NewCryptoSignAuthenticator(authid, privKey, map[string]any{})
}

// UpdateMachineAlias sets alias on machineKey, a managed machine's ID, name or alias, in config.yml.
func UpdateMachineAlias(cfgDirectory, machineKey, alias string) error {
	configFile := filepath.Join(cfgDirectory, "config.yml")

	data, err := os.ReadFile(configFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no config found. User not logged in")
		}
		return fmt.Errorf("failed to read config: %w", err)
	}

	var config common.Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("failed to parse config: %w", err)
	}

	for _, m := range config.Standalone {
		if m.Name == machineKey {
			return fmt.Errorf("%s is a standalone machine: aliases are for managed machines", machineKey)
		}
		if m.Name == alias {
			return fmt.Errorf("alias '%s' already names a standalone machine", alias)
		}
	}

	machines := config.Machines
	for _, d := range machines {
		if (d.Alias == alias && d.Alias != "") || d.Authid == alias || d.Name == alias {
			return fmt.Errorf("alias '%s' already in use", alias)
		}
	}

	updated := false
	for i, d := range machines {
		if d.Authid == machineKey || d.Name == machineKey || d.Alias == machineKey {
			machines[i].Alias = alias
			updated = true
			break
		}
	}

	if !updated {
		return fmt.Errorf("machine %s not found", machineKey)
	}

	out, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	return os.WriteFile(configFile, out, 0600)
}

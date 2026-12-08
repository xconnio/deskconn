package deskconn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
)

// ThisMachine reports whether realm is this machine's own: common.ThisMachineRealm, or its
// realm on the account as it's attached. A shell there needs no connection.
func ThisMachine(cfgDirectory, realm string) bool {
	if realm == common.ThisMachineRealm {
		return true
	}
	credentials, ok := thisMachineCredentials(cfgDirectory)
	return ok && credentials.Realm == realm
}

// ownRealm is the realm this machine is named by: its realm on the account if it's attached,
// so it's the same machine either way, otherwise common.ThisMachineRealm.
func ownRealm(cfgDirectory string) string {
	if credentials, ok := thisMachineCredentials(cfgDirectory); ok {
		return credentials.Realm
	}
	return common.ThisMachineRealm
}

// thisMachineRealm is this machine's realm (see ownRealm) if name refers to it: by its
// hostname or, attached, by its ID or the start of its ID. It needs neither a login
// nor the cached machines, so this machine can be named signed out, or not attached at all.
func thisMachineRealm(cfgDirectory, name string) (string, bool) {
	if name == "" {
		return "", false
	}
	if credentials, ok := thisMachineCredentials(cfgDirectory); ok && strings.HasPrefix(credentials.AuthID, name) {
		return credentials.Realm, true
	}
	if host, err := os.Hostname(); err == nil && strings.EqualFold(name, host) {
		return ownRealm(cfgDirectory), true
	}
	return "", false
}

// thisMachineCredentials are this machine's credentials, if it's attached to the account (ok).
func thisMachineCredentials(cfgDirectory string) (credentials connectivity.Credentials, ok bool) {
	data, err := os.ReadFile(filepath.Join(cfgDirectory, common.CredentialsFile))
	if err != nil {
		return credentials, false
	}
	return credentials, json.Unmarshal(data, &credentials) == nil && credentials.Realm != ""
}

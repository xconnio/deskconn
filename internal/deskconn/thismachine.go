package deskconn

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
)

// ThisMachine reports whether realm is this machine's own, as it's attached to the account: a
// shell there needs no connection.
func ThisMachine(cfgDirectory, realm string) bool {
	credentials, ok := thisMachineCredentials(cfgDirectory)
	return ok && credentials.Realm == realm
}

// thisMachineCredentials are this machine's credentials, if it's attached to the account (ok).
func thisMachineCredentials(cfgDirectory string) (credentials connectivity.Credentials, ok bool) {
	data, err := os.ReadFile(filepath.Join(cfgDirectory, common.CredentialsFile))
	if err != nil {
		return credentials, false
	}
	return credentials, json.Unmarshal(data, &credentials) == nil && credentials.Realm != ""
}

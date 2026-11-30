package deskconn

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/xconnio/deskconn/internal/common"
)

// ThisMachine reports whether realm is this machine's own, as it's attached to the account: a
// shell there needs no connection.
func ThisMachine(cfgDirectory, realm string) bool {
	data, err := os.ReadFile(filepath.Join(cfgDirectory, common.CredentialsFile))
	if err != nil {
		return false
	}
	var credentials struct {
		Realm string `json:"realm"`
	}
	return json.Unmarshal(data, &credentials) == nil && credentials.Realm != "" && credentials.Realm == realm
}

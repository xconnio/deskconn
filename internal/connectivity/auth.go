package connectivity

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go/auth"
)

type CryptosignPrincipal struct {
	AuthID         string   `json:"authid"`
	AuthorizedKeys []string `json:"authorized_keys"`
	AuthRole       string   `json:"authrole"`
	// KeyExpiresAt maps the keys that expire (login keys) to when, in Unix seconds.
	KeyExpiresAt map[string]int64 `json:"key_expires_at,omitempty"`
}

// Authenticator owns a synchronized snapshot of the cloud-authorized keys. An account may have
// more than one entry: its own keys with its role, and keys with a role of their own, such as
// the files site's (common.IsSiteRole).
type Authenticator struct {
	mu         sync.Mutex
	principals map[string][]CryptosignPrincipal
}

func NewAuthenticator(principals []*CryptosignPrincipal) *Authenticator {
	policy := &Authenticator{}
	policy.SetPrincipals(principals)
	return policy
}

func (a *Authenticator) Methods() []auth.Method { return []auth.Method{auth.MethodCryptoSign} }

func (a *Authenticator) Authenticate(request auth.Request) (auth.Response, error) {
	cryptosign, ok := request.(*auth.RequestCryptoSign)
	if !ok {
		return nil, fmt.Errorf("cryptosign authentication required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := a.principals[request.AuthID()]
	index := slices.IndexFunc(entries, func(entry CryptosignPrincipal) bool {
		return slices.Contains(entry.AuthorizedKeys, cryptosign.PublicKey())
	})
	if index < 0 {
		return nil, fmt.Errorf("unknown identity or public key")
	}
	principal := entries[index]
	if expiresAt, expires := principal.KeyExpiresAt[cryptosign.PublicKey()]; expires && time.Now().Unix() >= expiresAt {
		return nil, fmt.Errorf("public key expired")
	}
	return auth.NewResponse(principal.AuthID, principal.AuthRole, 0)
}

func (a *Authenticator) SetPrincipals(principals []*CryptosignPrincipal) {
	snapshot := make(map[string][]CryptosignPrincipal, len(principals))
	for _, principal := range principals {
		if principal == nil {
			continue
		}
		copy := *principal
		copy.AuthorizedKeys = slices.Clone(principal.AuthorizedKeys)
		copy.KeyExpiresAt = maps.Clone(principal.KeyExpiresAt)
		snapshot[copy.AuthID] = append(snapshot[copy.AuthID], copy)
	}
	a.mu.Lock()
	a.principals = snapshot
	a.mu.Unlock()
}

func ReadPrincipalsFromFile(path string) ([]*CryptosignPrincipal, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var principals []*CryptosignPrincipal
	err = json.Unmarshal(data, &principals)
	return principals, err
}

func WritePrincipalsToFile(path string, principals []*CryptosignPrincipal) error {
	return writePrivateJSON(path, principals)
}

// authIDs are the identities with an entry.
func (a *Authenticator) authIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Collect(maps.Keys(a.principals))
}

// role returns authID's role on the machine, if it has an entry: its account's, not one of its
// keys' own (common.IsSiteRole).
func (a *Authenticator) role(authID string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, principal := range a.principals[authID] {
		if !common.IsSiteRole(principal.AuthRole) {
			return principal.AuthRole, true
		}
	}
	return "", false
}

package connectivity

import api "github.com/xconnio/xconn/bindings/go"

var (
	ListenLoopbackApp  = listenLoopbackApp
	ConnectLoopbackApp = connectLoopbackApp
	RevokeAccess       = revokeAccess
)

func (a *Authenticator) AddKey(event *api.Event) error {
	_, err := a.addKey(event)
	return err
}
func (a *Authenticator) RemoveKeys(event *api.Event) error { return a.removeKeys(event) }

var RegisterNotify = registerNotify

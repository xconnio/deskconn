package userd

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/share"
	"github.com/xconnio/deskconn/internal/terminal"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/protocol"
)

const MetaTopicSessionLeave = "wamp.session.on_leave"

type Deskconn struct {
	shellSession         *interactiveShellSession
	terminals            *terminal.Manager
	shellIntegration     *shellIntegration
	keys                 *keyManager
	agentForwardSessions *agentForwardSessions
	files                *FileBrowser
	mountHandles         *mountHandles
	thumbnails           *thumbnailCache
	processes            *ProcessMonitor
	appRegistry          *AppRegistry
	desktop              bool
	vpn                  *vpnServer
	vpnChannels          vpnChannelPairs
	capabilities         *capabilities
	streamConns          streamConns
	settings             *settings
	// standaloneUsers are who may connect in standalone mode, or nil in user mode.
	standaloneUsers *StandaloneUsers
	// terminalAccess is who may use persistent terminals (see terminalaccess.go).
	terminalAccess terminalAccess
	// shares are the files, folders and secrets this machine shares (see internal/share).
	shares *share.Store
}

// ServeStandaloneUsers has Register serve the procedures that list, add and remove users,
// for standalone mode. A user removed loses their persistent terminal sessions.
func (d *Deskconn) ServeStandaloneUsers(users *StandaloneUsers) {
	d.standaloneUsers = users
	d.followTerminalAccess(users.Has)
}

// NewDeskconn returns the machine's APIs.
func NewDeskconn(desktopEnvironment bool, cfgDirectory string) *Deskconn {
	d := &Deskconn{
		shellSession:         newInteractiveShellSession(),
		terminals:            newTerminalManager(cfgDirectory),
		shellIntegration:     newShellIntegration(cfgDirectory),
		keys:                 newKeyManager(),
		agentForwardSessions: newAgentForwardSessions(),
		files:                NewFileBrowser(),
		mountHandles:         newMountHandles(),
		thumbnails:           newThumbnailCache(cfgDirectory),
		processes:            NewProcessMonitor(),
		appRegistry:          NewAppRegistry(),
		desktop:              desktopEnvironment,
		vpn:                  newVPNServer(),
		settings:             newSettings(cfgDirectory),
		shares:               share.NewStore(cfgDirectory),
	}
	d.shellSession.agentForward = d.agentForwardSessions
	d.capabilities = newCapabilities(d.apps(), cfgDirectory)
	common.SafeGo(d.thumbnails.sweepLoop)
	// The terminal sessions a previous daemon left running are found as they're asked for;
	// this only clears away those that ended with their worker, as on a reboot.
	common.SafeGo(func() { d.terminals.Reconcile(context.Background()) })
	return d
}

func (d *Deskconn) Register(session *xconn.Session) error {
	handlers := map[string]xconn.InvocationHandler{
		common.ProcedurePortForwardStream:  d.streamHandler(common.FSOpPortForward, false),
		common.ProcedurePortReverseStream:  d.streamHandler(common.FSOpPortReverse, false),
		common.ProcedureAgentForwardStream: d.streamHandler(common.FSOpAgentForward, false),
		common.ProcedureLogsStream:         d.streamHandler(common.FSOpLogs, false),
		common.ProcedureKeyExchange:        d.handleKeyExchange,
		common.ProcedureMachineInfo:        d.handleMachineInfo,
		common.ProcedureMachineIsDesktop:   d.handleMachineIsDesktop,
		common.ProcedureNotify:             d.handleNotify,
		common.ProcedureCapabilitiesList:   d.capabilities.handleList,
		common.ProcedureCapabilitiesSet:    d.capabilities.handleSet,
		common.ProcedureCapabilitiesWatch:  d.capabilities.handleWatch,
		common.ProcedureManifestRegister:   d.capabilities.handleManifestRegister,
		common.ProcedureManifestUnregister: d.capabilities.handleManifestUnregister,
		common.ProcedureManifestGet:        d.capabilities.handleManifestGet,
		common.ProcedureManifestFile:       d.capabilities.handleManifestFile,
		common.ProcedureAppRegister:        d.handleAppRegister,
		common.ProcedureSettingsList:       d.settings.handleList,
		common.ProcedureSettingsSave:       d.settings.handleSave,
		common.ProcedureShareOpen:          d.handleShareOpen,
		common.ProcedureShareAdd:           d.handleShareAdd,
		common.ProcedureShareRemove:        d.handleShareRemove,
		common.ProcedurePing: func(_ context.Context, _ *xconn.Invocation) *xconn.Result {
			return xconn.NewResult()
		},
	}
	if d.standaloneUsers != nil {
		handlers[common.ProcedureStandaloneUsersList] = d.handleStandaloneUsersList
		handlers[common.ProcedureStandaloneUsersAdd] = d.handleStandaloneUsersAdd
		handlers[common.ProcedureStandaloneUsersRemove] = d.handleStandaloneUsersRemove
	}

	// Screen, wallpaper, MPRIS, audio, screenshot and printer procedures are served by
	// remotecontrol-app.

	for uri, handler := range handlers {
		response := session.Register(uri, handler).Invoke(protocol.InvokeLast).Send()
		if response.Err != nil {
			return response.Err
		}

		log.Debugf("Registered procedure %s", uri)
	}

	// Each app's procedures, registered while that app is enabled (see Deskconn.apps).
	if err := d.capabilities.register(session); err != nil {
		return err
	}

	subResp := session.Subscribe(MetaTopicSessionLeave, d.handleSessionLeave).Send()
	if subResp.Err != nil {
		return subResp.Err
	}

	return nil
}

func (d *Deskconn) handleSessionLeave(event *xconn.Event) {
	sessionID, err := event.ArgUInt64(0)
	if err != nil {
		return
	}
	d.keys.delete(sessionID)
	d.mountHandles.closeSession(sessionID)
	d.handleAppUnregister(sessionID)
	d.shares.SessionLeft(sessionID)
}

func (d *Deskconn) handleKeyExchange(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	clientPublicKey, err := inv.ArgBytes(0)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}

	serverPublicKey, serverPrivateKey, err := common.CreateX25519KeyPair()
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	sharedSecret, err := common.PerformKeyExchange(serverPrivateKey, clientPublicKey)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	sendKey, err := common.DeriveKeyHKDF(sharedSecret, []byte("backendToFrontend"))
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	receiveKey, err := common.DeriveKeyHKDF(sharedSecret, []byte("frontendToBackend"))
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	d.keys.store(inv.Caller(), &encryptionKeys{sendKey: sendKey, receiveKey: receiveKey})

	return xconn.NewResult(serverPublicKey)
}

func (d *Deskconn) handleFileBrowse(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	enc, ok := d.keys.fetch(inv.Caller())
	if !ok {
		return xconn.NewResultError(common.ErrInvalidArgument, "no session keys found, call key exchange first")
	}

	encrypted, err := inv.ArgBytes(0)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}
	plaintext, err := common.DecryptPayload(encrypted, enc.receiveKey)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}

	var args struct {
		Path   string `json:"path"`
		Cursor string `json:"cursor"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(plaintext, &args); err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}

	result, err := d.files.Browse(args.Path, args.Cursor, args.Limit)
	if err != nil {
		if errors.Is(err, errFilePathEscapesHome) || errors.Is(err, os.ErrNotExist) {
			return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
		}
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	d.thumbnails.prefetch(inv.Caller(), result.Entries, args.Cursor == "")

	resultBytes, err := json.Marshal(result)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	encryptedResult, err := common.EncryptPayload(resultBytes, enc.sendKey)
	if err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}

	return xconn.NewResult(encryptedResult)
}

package userd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/protocol"
)

// app is one app or feature the machine serves. userd's own (see Deskconn.apps) come with
// their procedures: a procedure stays registered while any enabled app needs it. Apps
// served by other processes register themselves with ProcedureAppRegister, are listed
// while that process is connected, and follow TopicCapabilitiesChanged to stop serving
// while disabled. Every app and feature is enabled until it's disabled: by desk setup on the
// machine itself (see SetFeatures), or by an owner or admin.
type app struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind is appKind, an app the frontend shows in its launcher, or featureKind, something
	// the machine serves that clients use without an app of its own (port forwarding, say).
	Kind string `json:"kind,omitempty"`
	// Description says in a line what enabling it lets clients do, for desk setup.
	Description string `json:"description,omitempty"`
	// Icon is what clients show the app with: an https:// URL; a path ending in .png, one of
	// the app's PNG files, which clients fetch with ProcedureManifestFile; or anything else,
	// an icon name clients may know (see common.ManifestIcons). Only manifest apps have one:
	// addExternal drops other processes' icons, and clients use their own for the rest.
	Icon string `json:"icon,omitempty"`
	// KeyExchange is the procedure clients exchange keys with to call the app's
	// procedures, which are all end-to-end encrypted. Other processes' apps must serve
	// their own; userd's use ProcedureKeyExchange.
	KeyExchange string `json:"key_exchange,omitempty"`
	// Requires are the apps this one can't work without: disabling one of them disables
	// this app too, and this app can only be enabled while they all are.
	Requires   []string                           `json:"requires,omitempty"`
	Procedures map[string]xconn.InvocationHandler `json:"-"`
}

// An app's kinds (see app.Kind).
const (
	appKind     = "app"
	featureKind = "feature"
)

// These apps and features also gate what isn't a procedure: terminalAppID shells over
// WebRTC and QUIC, filesAppID file transfers, vpnFeatureID VPN datagram channels.
const (
	terminalAppID = "terminal"
	filesAppID    = "files"
	vpnFeatureID  = "vpn"
)

// apps is userd's own apps, in the order the frontend shows them, then its features.
func (d *Deskconn) apps() []*app {
	apps := []*app{
		{ID: filesAppID, Name: "Files", Procedures: map[string]xconn.InvocationHandler{
			common.ProcedureFileListStream:  d.streamHandler(common.FSOpList, false),
			common.ProcedureFileReadStream:  d.streamHandler(common.FSOpRead, false),
			common.ProcedureFileInitStream:  d.streamHandler(common.FSOpInit, true),
			common.ProcedureFileWriteStream: d.streamHandler(common.FSOpWrite, true),
			common.ProcedureFileBrowse:      d.handleFileBrowse,
			common.ProcedureFileRename:      d.handleFileRename,
			common.ProcedureFileDelete:      d.handleFileDelete,
			common.ProcedureFileCopy:        d.handleFileCopy,
			common.ProcedureFileSearch:      d.handleFileSearch,
			common.ProcedureFileThumbnails:  d.handleFileThumbnails,
			common.ProcedureFileCat:         d.handleFileCat,
			common.ProcedureMountFS:         d.handleMountFS,
		}, Description: "Browse, copy, edit and mount files (desk file)"},
		{ID: terminalAppID, Name: "Terminal", Procedures: map[string]xconn.InvocationHandler{
			common.ProcedureShellIsBusy:    d.handleShellIsBusy,
			common.ProcedureShellStream:    d.streamHandler(common.FSOpShell, false),
			common.ProcedureTerminalStream: d.streamHandler(common.FSOpTerminal, false),
		}, Description: "Open shells and terminals that outlive their connection (desk shell)"},
		{ID: "resource-monitor", Name: "Resource Monitor", Procedures: map[string]xconn.InvocationHandler{
			common.ProcedureProcessList:   d.handleProcessList,
			common.ProcedureProcessSignal: d.handleProcessSignal,
			common.ProcedureAppList:       d.handleAppList,
			common.ProcedureAppIcon:       d.handleAppIcon,
		}, Description: "See and signal processes, and list installed apps"},
		{ID: "text-editor", Name: "Text Editor", Requires: []string{filesAppID},
			Description: "Edit text files and see their git changes",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedureFileBrowse:  d.handleFileBrowse,
				common.ProcedureFileCat:     d.handleFileCat,
				common.ProcedureFileEdit:    d.handleFileEdit,
				common.ProcedureGitStatus:   d.handleGitStatus,
				common.ProcedureGitOriginal: d.handleGitOriginal,
			}},
		{ID: "code-review", Name: "Code Review", Requires: []string{filesAppID},
			Description: "Review uncommitted changes and commits in git repos",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedureFileBrowse:     d.handleFileBrowse,
				common.ProcedureFileCat:        d.handleFileCat,
				common.ProcedureGitStatus:      d.handleGitStatus,
				common.ProcedureGitLog:         d.handleGitLog,
				common.ProcedureGitBranch:      d.handleGitBranch,
				common.ProcedureGitCommitFiles: d.handleGitCommitFiles,
				common.ProcedureGitShow:        d.handleGitShow,
			}},
	}
	apps = append(apps, d.agentApps()...)
	return append(apps,
		&app{ID: "ports", Name: "Port Forwarding", Kind: featureKind,
			Description: "Forward ports to and from this machine (desk port)",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedurePortForwardStream: d.streamHandler(common.FSOpPortForward, false),
				common.ProcedurePortReverseStream: d.streamHandler(common.FSOpPortReverse, false),
			}},
		&app{ID: "ssh-agent", Name: "SSH Agent Forwarding", Kind: featureKind, Requires: []string{terminalAppID},
			Description: "Use the caller's SSH agent in shells here (desk shell --agent-forward)",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedureAgentForwardStream: d.streamHandler(common.FSOpAgentForward, false),
			}},
		&app{ID: "logs", Name: "Logs", Kind: featureKind,
			Description: "Stream this machine's deskconn logs (desk machine logs)",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedureLogsStream: d.streamHandler(common.FSOpLogs, false),
			}},
		&app{ID: "notify", Name: "Notifications", Kind: featureKind,
			Description: "Show notifications sent to this machine (desk notify)",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedureNotify: d.handleNotify,
			}},
		&app{ID: "share", Name: "Sharing", Kind: featureKind,
			Description: "Share files, folders and secrets by link (desk share)",
			Procedures: map[string]xconn.InvocationHandler{
				common.ProcedureShareOpen:   d.handleShareOpen,
				common.ProcedureShareAdd:    d.handleShareAdd,
				common.ProcedureShareRemove: d.handleShareRemove,
			}},
		&app{ID: vpnFeatureID, Name: "VPN Exit Node", Kind: featureKind,
			Description: "Let other machines route their traffic through this one (desk vpn serve)"},
	)
}

// capabilities tracks which apps are enabled (persisted to capabilities.json) and keeps the
// enabled own apps' procedures registered on session.
type capabilities struct {
	sync.Mutex
	own []*app
	// external are the apps other processes registered, by their session.
	external map[uint64][]*app
	// manifests are the manifest apps owners and admins registered, by id, stored in
	// manifestsPath.
	manifests     map[string]*manifestApp
	manifestsPath string
	// states are the apps' enabled states that were set, by id. Apps without one, such as
	// those that show up after desk setup, are enabled unless othersOff.
	states  map[string]bool
	path    string
	session *xconn.Session
	regs    map[string]xconn.RegisterResponse
	// changed is closed, and replaced, whenever the apps' list changes, waking watchers.
	changed chan struct{}

	// configured is whether anyone chose what to enable yet (desk setup, or an owner or
	// admin).
	configured bool
	// othersOff is whether apps without a state are disabled: desk setup left something off,
	// so what it didn't enable stays off.
	othersOff bool
}

// capabilitiesFile is capabilities.json.
type capabilitiesFile struct {
	Configured bool            `json:"configured"`
	Enabled    map[string]bool `json:"enabled"`
	OthersOff  bool            `json:"others_off,omitempty"`
}

func newCapabilities(own []*app, cfgDirectory string) *capabilities {
	c := &capabilities{
		own:      own,
		external: map[uint64][]*app{},
		states:   map[string]bool{},
		path:     filepath.Join(cfgDirectory, "capabilities.json"),
		regs:     map[string]xconn.RegisterResponse{},
		changed:  make(chan struct{}),

		manifestsPath: filepath.Join(cfgDirectory, manifestDirectory),
	}
	c.manifests = loadManifests(c.manifestsPath)

	data, err := os.ReadFile(c.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("capabilities: failed to read %s: %v", c.path, err)
		}
		return c
	}
	var file capabilitiesFile
	if err := json.Unmarshal(data, &file); err != nil {
		log.Printf("capabilities: failed to parse %s: %v", c.path, err)
		return c
	}
	c.configured, c.othersOff = file.Configured, file.OthersOff
	if file.Enabled != nil {
		c.states = file.Enabled
	}
	return c
}

// apps returns every app: userd's own, the external ones, then the manifest ones. c must be
// locked.
func (c *capabilities) apps() []*app {
	apps := slices.Clone(c.own)
	for _, sessionID := range slices.Sorted(maps.Keys(c.external)) {
		apps = append(apps, c.external[sessionID]...)
	}
	for _, id := range slices.Sorted(maps.Keys(c.manifests)) {
		apps = append(apps, c.manifests[id].app)
	}
	return apps
}

// isEnabled reports whether app id is enabled. c must be locked.
func (c *capabilities) isEnabled(id string) bool {
	enabled, ok := c.states[id]
	return enabled || !ok && !c.othersOff
}

// enabled reports whether app id is enabled. A nil capabilities enables everything.
func (c *capabilities) enabled(id string) bool {
	if c == nil {
		return true
	}
	c.Lock()
	defer c.Unlock()
	return c.isEnabled(id)
}

// check returns an error saying app id is disabled, for clients of its streams, or nil if
// it's enabled.
func (c *capabilities) check(id string) error {
	if c.enabled(id) {
		return nil
	}
	return errors.New(disabledMessage(id))
}

func disabledMessage(id string) string {
	return fmt.Sprintf("%s is disabled on this machine: enable it there with `desk setup`, or as its owner or "+
		"admin with `desk app enable`", id)
}

// register starts registering the enabled own apps' procedures on session.
func (c *capabilities) register(session *xconn.Session) error {
	c.Lock()
	defer c.Unlock()
	c.session = session
	return c.sync()
}

// sync registers every procedure an enabled own app needs and unregisters the rest. c
// must be locked.
func (c *capabilities) sync() error {
	want := map[string]xconn.InvocationHandler{}
	for _, a := range c.own {
		if c.isEnabled(a.ID) {
			maps.Copy(want, a.Procedures)
		}
	}

	for uri, reg := range c.regs {
		if _, ok := want[uri]; ok {
			continue
		}
		if err := reg.Unregister(); err != nil {
			return err
		}
		delete(c.regs, uri)
		log.Debugf("Unregistered procedure %s", uri)
	}

	for uri, handler := range want {
		if _, ok := c.regs[uri]; ok {
			continue
		}
		resp := c.session.Register(uri, handler).Invoke(protocol.InvokeLast).Send()
		if resp.Err != nil {
			return resp.Err
		}
		c.regs[uri] = resp
		log.Debugf("Registered procedure %s", uri)
	}
	return nil
}

// addExternal lists apps, registered by session sessionID.
func (c *capabilities) addExternal(sessionID uint64, apps []*app) error {
	c.Lock()
	defer c.Unlock()
	for _, a := range apps {
		if a.ID == "" || a.Name == "" {
			return errors.New("an app needs an id and a name")
		}
		if a.KeyExchange == "" {
			return fmt.Errorf("app %s has no key exchange: only end-to-end encrypted apps are supported", a.ID)
		}
		prefixes := append([]string{common.ProcedurePrefix}, common.AppPrefixes()...)
		if !slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(a.KeyExchange, prefix) }) {
			return fmt.Errorf("app %s's key exchange must be under one of %s for clients to reach it", a.ID,
				strings.Join(prefixes, ", "))
		}
		if slices.ContainsFunc(c.apps(), func(b *app) bool { return b.ID == a.ID }) {
			return fmt.Errorf("app %s is already registered", a.ID)
		}
		a.Icon = ""
	}
	c.external[sessionID] = apps
	c.notify()
	return nil
}

// removeExternal drops the apps sessionID registered, and reports whether it had any.
func (c *capabilities) removeExternal(sessionID uint64) bool {
	c.Lock()
	defer c.Unlock()
	if _, ok := c.external[sessionID]; !ok {
		return false
	}
	delete(c.external, sessionID)
	c.notify()
	return true
}

// list returns every app and whether it's enabled. c must be locked.
func (c *capabilities) list() []any {
	apps := c.apps()
	result := make([]any, 0, len(apps))
	for _, a := range apps {
		keyExchange := a.KeyExchange
		if keyExchange == "" {
			keyExchange = common.ProcedureKeyExchange
		}
		kind := a.Kind
		if kind == "" {
			kind = appKind
		}
		entry := map[string]any{
			"id": a.ID, "name": a.Name, "kind": kind, "enabled": c.isEnabled(a.ID), "key_exchange": keyExchange,
			"requires": append([]string{}, a.Requires...),
		}
		if a.Description != "" {
			entry["description"] = a.Description
		}
		if _, ok := c.manifests[a.ID]; ok {
			entry["manifest"] = true
		}
		if a.Icon != "" {
			entry["icon"] = a.Icon
		}
		result = append(result, entry)
	}
	return result
}

// handleCapabilitiesList returns the apps' list, encrypted (see ProcedureCapabilitiesList).
func (d *Deskconn) handleCapabilitiesList(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	c := d.capabilities
	c.Lock()
	defer c.Unlock()
	return encryptResult(enc, c.list())
}

// isManager reports whether inv's caller is one of the machine's owners or admins. xconn's
// bridge opens each remote caller's session with the caller's role, and nothing local calls
// the admin procedures, so local sessions (anonymous or trusted) aren't managers.
func isManager(inv *xconn.Invocation) bool {
	switch inv.CallerAuthRole() {
	case common.RoleOwner, common.RoleAdmin:
		return true
	default:
		return false
	}
}

// watchDuration is how long a watch lasts before the client has to call again, so a
// watch whose caller vanished without its call being cancelled still ends.
const watchDuration = 10 * time.Minute

// notify wakes the watchers. c must be locked.
func (c *capabilities) notify() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// handleCapabilitiesWatch sends the apps' list, encrypted, as a progressive result right away
// and again whenever it changes, so remote clients follow it live: TopicCapabilitiesChanged
// only reaches the local realm. All are encrypted with the keys the caller had when it called,
// whatever exchanges follow. The caller must ask for progressive results. The call ends after
// watchDuration.
func (d *Deskconn) handleCapabilitiesWatch(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	if inv.SendProgress == nil {
		return xconn.NewResultError(common.ErrInvalidArgument, "call with receive_progress")
	}
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	c := d.capabilities
	timeout := time.NewTimer(watchDuration)
	defer timeout.Stop()
	for {
		c.Lock()
		apps, changed := c.list(), c.changed
		c.Unlock()
		data, err := json.Marshal(apps)
		if err != nil {
			return xconn.NewResultError(common.ErrOperationFailed, err.Error())
		}
		encrypted, err := common.EncryptPayload(data, enc.sendKey)
		if err != nil {
			return xconn.NewResultError(common.ErrOperationFailed, err.Error())
		}
		if err := inv.SendProgress([]any{encrypted}, nil); err != nil {
			return xconn.NewResultError(common.ErrOperationFailed, err.Error())
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return xconn.NewResult()
		case <-timeout.C:
			return xconn.NewResult()
		}
	}
}

// handleCapabilitiesSet enables or disables one app, as common.CapabilitiesSetArgs says, and
// returns the apps' list, encrypted. Only the machine's owner and admins may call it (see
// ProcedureCapabilitiesSet).
func (d *Deskconn) handleCapabilitiesSet(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	if !isManager(inv) {
		return xconn.NewResultError(common.ErrNotAuthorized, "only the machine's owner and admins may enable apps")
	}
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	var args common.CapabilitiesSetArgs
	if errResult := decryptArgs(enc, inv, &args); errResult != nil {
		return errResult
	}
	id, enabled := args.ID, args.Enabled

	c := d.capabilities
	c.Lock()
	defer c.Unlock()
	apps := c.apps()
	i := slices.IndexFunc(apps, func(a *app) bool { return a.ID == id })
	if i < 0 {
		return xconn.NewResultError(common.ErrInvalidArgument, "app not found: "+id)
	}
	if enabled == c.isEnabled(id) {
		return encryptResult(enc, c.list())
	}

	if enabled {
		for _, required := range apps[i].Requires {
			if !c.isEnabled(required) {
				return xconn.NewResultError(common.ErrInvalidArgument,
					fmt.Sprintf("%s requires %s, enable %s first", id, required, required))
			}
		}
		c.states[id] = true
	} else {
		// Dependents go off too, and stay off until they're enabled again themselves.
		c.states[id] = false
		for _, a := range apps {
			if slices.Contains(a.Requires, id) {
				c.states[a.ID] = false
			}
		}
	}
	if err := c.apply(); err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return encryptResult(enc, c.list())
}

// setMany sets the enabled states of the apps states names, all or none of them, and marks
// the machine configured. Any app it doesn't name keeps its state. If that leaves anything
// off, apps that show up later start off too: what desk setup didn't enable stays off. c must
// be locked.
func (c *capabilities) setMany(states map[string]bool) error {
	apps := c.apps()
	byID := map[string]*app{}
	next := maps.Clone(c.states)
	for _, a := range apps {
		byID[a.ID] = a
		next[a.ID] = c.isEnabled(a.ID)
	}
	for id, enabled := range states {
		if byID[id] == nil {
			return fmt.Errorf("no app or feature %q on this machine", id)
		}
		next[id] = enabled
	}
	for _, a := range apps {
		if !next[a.ID] {
			continue
		}
		for _, required := range a.Requires {
			if !next[required] {
				return fmt.Errorf("%s requires %s, enable it too", a.ID, required)
			}
		}
	}
	c.states = next
	c.othersOff = slices.ContainsFunc(apps, func(a *app) bool { return !next[a.ID] })
	return c.apply()
}

// apply marks the machine configured, registers and unregisters procedures as the states say,
// saves them and announces the change. c must be locked.
func (c *capabilities) apply() error {
	c.configured = true
	if c.session != nil {
		if err := c.sync(); err != nil {
			return err
		}
	}
	if err := c.save(); err != nil {
		return err
	}
	c.publish()
	return nil
}

// save writes the apps' enabled states to capabilities.json. c must be locked.
func (c *capabilities) save() error {
	data, err := json.MarshalIndent(capabilitiesFile{Configured: c.configured, Enabled: c.states,
		OthersOff: c.othersOff}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.path, append(data, '\n'), 0600)
}

// publish announces the apps' list, for external apps to follow along to stop or resume
// serving. c must be locked.
func (c *capabilities) publish() {
	c.notify()
	if c.session == nil {
		return
	}
	if resp := c.session.Publish(common.TopicCapabilitiesChanged).Args(c.list()).Send(); resp.Err != nil {
		log.Printf("capabilities: failed to publish change: %v", resp.Err)
	}
}

// Features is what SetFeatures sets: every app and feature, whether each is enabled, and
// whether anyone chose what to enable yet.
type Features struct {
	Configured bool  `json:"configured"`
	Apps       []any `json:"apps"`
}

// Features returns every app and feature, as capabilities.list does, and whether the machine
// was set up.
func (d *Deskconn) Features() Features {
	c := d.capabilities
	c.Lock()
	defer c.Unlock()
	return Features{Configured: c.configured, Apps: c.list()}
}

// SetFeatures enables and disables the apps and features states names, all or none of them
// (an enabled one's requirements must be enabled too), and marks the machine set up. It's for
// the machine's own user, through desk setup: the caller isn't checked.
func (d *Deskconn) SetFeatures(states map[string]bool) error {
	c := d.capabilities
	c.Lock()
	defer c.Unlock()
	return c.setMany(states)
}

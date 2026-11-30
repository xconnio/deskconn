package connectivity

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"sync"
)

// Access is who has lost access to this machine: the users whose access was revoked, until
// they get it back. What outlives a connection, such as a persistent terminal session, is
// checked against it. It's kept in a file, so a restarted daemon still knows.
//
// The cloud tells a connected machine of a revocation as it's made. A machine that isn't
// connected learns of it on reconnecting, from the cloud's list of who has access, and only
// then: nothing is enforced at once while it can't be told.
type Access struct {
	mu       sync.Mutex
	path     string
	revoked  map[string]bool
	watchers []func(listed func(authID string) bool)
	running  sync.WaitGroup // watchers called and not done
}

// OpenAccess opens the access kept in path, a missing file being no revocations.
func OpenAccess(path string) (*Access, error) {
	a := &Access{path: path, revoked: map[string]bool{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	var revoked []string
	if err := json.Unmarshal(data, &revoked); err != nil {
		return nil, err
	}
	for _, authID := range revoked {
		a.revoked[authID] = true
	}
	return a, nil
}

// Allowed reports whether authID has access, as far as this machine knows.
func (a *Access) Allowed(authID string) bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.revoked[authID]
}

// OnChange has fn called, in a goroutine of its own, after access is revoked: with listed,
// whether a user is on the cloud's complete list of who has access, when that's what
// changed it, or else nil.
func (a *Access) OnChange(fn func(listed func(authID string) bool)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.watchers = append(a.watchers, fn)
}

// Revoke records that authIDs lost access.
func (a *Access) Revoke(authIDs ...string) error {
	return a.update(authIDs, nil, nil)
}

// Granted records that authIDs have access, as a key of theirs was added.
func (a *Access) Granted(authIDs ...string) error {
	return a.update(nil, authIDs, nil)
}

// Listed records the cloud's complete list of who has access: listed users have it, and the
// users known before (previous) who aren't listed lost it.
func (a *Access) Listed(listed map[string]bool, previous []string) error {
	return a.update(unlisted(listed, previous), slices.Collect(maps.Keys(listed)),
		func(authID string) bool { return listed[authID] })
}

// unlisted is who of previous isn't listed.
func unlisted(listed map[string]bool, previous []string) []string {
	var missing []string
	for _, authID := range previous {
		if !listed[authID] {
			missing = append(missing, authID)
		}
	}
	return missing
}

func (a *Access) update(revoked, granted []string, listed func(string) bool) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	changed := false
	for _, authID := range granted {
		if a.revoked[authID] {
			delete(a.revoked, authID)
			changed = true
		}
	}
	for _, authID := range revoked {
		if !a.revoked[authID] {
			a.revoked[authID] = true
			changed = true
		}
	}
	var err error
	if changed {
		err = writePrivateJSON(a.path, append([]string{}, slices.Sorted(maps.Keys(a.revoked))...))
	}
	watchers := slices.Clone(a.watchers)
	a.mu.Unlock()
	if len(revoked) > 0 || listed != nil {
		for _, fn := range watchers {
			a.running.Go(func() { fn(listed) })
		}
	}
	return err
}

// Settled returns once what OnChange's functions were called for so far is done, and what
// they changed in turn.
func (a *Access) Settled() {
	if a != nil {
		a.running.Wait()
	}
}
